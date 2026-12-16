-- collab-editor schema. Idempotent and additive: applied at a server start or by
-- "server migrate" when the database records an older version, or this version
-- with another hash (#178, #204). A server with an older file never applies it.
-- Raise the number below by one with every change to this file.
-- schema-version: 6

CREATE TABLE IF NOT EXISTS users (
    id            bigserial   PRIMARY KEY,
    username      text        NOT NULL UNIQUE,
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS documents (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id     bigint      NOT NULL REFERENCES users (id),
    title        text        NOT NULL,
    snapshot     bytea,
    snapshot_seq bigint      NOT NULL DEFAULT 0,
    last_seq     bigint      NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS documents_owner_id_idx ON documents (owner_id);

CREATE TABLE IF NOT EXISTS doc_updates (
    doc_id uuid   NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    seq    bigint NOT NULL,
    data   bytea  NOT NULL,
    PRIMARY KEY (doc_id, seq)
);

CREATE TABLE IF NOT EXISTS doc_members (
    doc_id  uuid   NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role    text   NOT NULL CHECK (role IN ('editor', 'viewer')),
    PRIMARY KEY (doc_id, user_id)
);
CREATE INDEX IF NOT EXISTS doc_members_user_id_idx ON doc_members (user_id);

CREATE TABLE IF NOT EXISTS doc_versions (
    id         bigserial   PRIMARY KEY,
    doc_id     uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    name       text        NOT NULL,
    state      bytea       NOT NULL,
    author_id  bigint      NOT NULL REFERENCES users (id),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS doc_versions_doc_id_idx ON doc_versions (doc_id, created_at DESC);

-- Google Docs-style access (#18).
-- General access: NULL = restricted (members only); 'viewer' or 'editor' =
-- any signed-in user who has the link gets that role. Link roles are derived
-- per request, never stored per visitor.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS link_role text CHECK (link_role IN ('viewer', 'editor'));
-- Who added a member and when (added_by NULL: unknown, or that user is gone).
ALTER TABLE doc_members ADD COLUMN IF NOT EXISTS added_by bigint REFERENCES users (id) ON DELETE SET NULL;
ALTER TABLE doc_members ADD COLUMN IF NOT EXISTS added_at timestamptz NOT NULL DEFAULT now();

-- Pending requests for access from non-members.
CREATE TABLE IF NOT EXISTS access_requests (
    doc_id     uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    user_id    bigint      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (doc_id, user_id)
);

-- Trash (#19): DELETE sets trashed_at; trashed documents are invisible except
-- to their owner's trash, and are purged after 30 days.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS trashed_at timestamptz;
CREATE INDEX IF NOT EXISTS documents_trashed_at_idx ON documents (trashed_at) WHERE trashed_at IS NOT NULL;

-- Bytes of each document's update log (#92): the storage limit reads this
-- counter instead of summing every log row of the owner on each live write.
-- Statement triggers keep it equal to sum(octet_length(data)) of the
-- document's doc_updates rows for every insert, update and delete, cascades
-- and copies included. The column is backfilled once, while it is still NULL.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS log_bytes bigint;

CREATE OR REPLACE FUNCTION doc_updates_log_bytes_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE documents d SET log_bytes = d.log_bytes + n.bytes
    FROM (SELECT doc_id, sum(octet_length(data)) AS bytes FROM log_new GROUP BY doc_id) n
    WHERE d.id = n.doc_id;
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION doc_updates_log_bytes_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE documents d SET log_bytes = d.log_bytes - o.bytes
    FROM (SELECT doc_id, sum(octet_length(data)) AS bytes FROM log_old GROUP BY doc_id) o
    WHERE d.id = o.doc_id;
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION doc_updates_log_bytes_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE documents d SET log_bytes = d.log_bytes - o.bytes
    FROM (SELECT doc_id, sum(octet_length(data)) AS bytes FROM log_old GROUP BY doc_id) o
    WHERE d.id = o.doc_id;
    UPDATE documents d SET log_bytes = d.log_bytes + n.bytes
    FROM (SELECT doc_id, sum(octet_length(data)) AS bytes FROM log_new GROUP BY doc_id) n
    WHERE d.id = n.doc_id;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS doc_updates_log_bytes_insert ON doc_updates;
CREATE TRIGGER doc_updates_log_bytes_insert AFTER INSERT ON doc_updates
    REFERENCING NEW TABLE AS log_new FOR EACH STATEMENT EXECUTE FUNCTION doc_updates_log_bytes_insert();
DROP TRIGGER IF EXISTS doc_updates_log_bytes_delete ON doc_updates;
CREATE TRIGGER doc_updates_log_bytes_delete AFTER DELETE ON doc_updates
    REFERENCING OLD TABLE AS log_old FOR EACH STATEMENT EXECUTE FUNCTION doc_updates_log_bytes_delete();
DROP TRIGGER IF EXISTS doc_updates_log_bytes_update ON doc_updates;
CREATE TRIGGER doc_updates_log_bytes_update AFTER UPDATE ON doc_updates
    REFERENCING OLD TABLE AS log_old NEW TABLE AS log_new FOR EACH STATEMENT EXECUTE FUNCTION doc_updates_log_bytes_update();

UPDATE documents d SET log_bytes = (SELECT COALESCE(sum(octet_length(data)), 0) FROM doc_updates WHERE doc_id = d.id)
WHERE d.log_bytes IS NULL;
ALTER TABLE documents ALTER COLUMN log_bytes SET DEFAULT 0;
ALTER TABLE documents ALTER COLUMN log_bytes SET NOT NULL;

-- Per-owner usage counters (#180): every live write checks the owner's
-- storage limit, under the owner's lock, by reading one row instead of
-- summing all of the owner's documents and versions.
--
-- documents.version_bytes is the bytes of the document's saved versions,
-- kept like log_bytes by statement triggers on doc_versions.
-- user_usage holds, per user, the documents they own and the bytes stored
-- for them (snapshot + log_bytes + version_bytes of each, the trash
-- included), kept by a row trigger on documents for every insert, delete,
-- transfer and size change. It is a table of its own, not columns of users,
-- because users rows are the owners' locks (lockUsage): a transfer or a
-- delete that changes an owner's counter while holding a document row must
-- never wait for a writer that holds the owner's lock and waits for that
-- document. Locks are always taken in this order: users (ascending id),
-- documents, user_usage (ascending id).
-- Both counters are backfilled once, while missing, then kept exact.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS version_bytes bigint;

CREATE OR REPLACE FUNCTION doc_versions_bytes_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE documents d SET version_bytes = d.version_bytes + n.bytes
    FROM (SELECT doc_id, sum(octet_length(state)) AS bytes FROM ver_new GROUP BY doc_id) n
    WHERE d.id = n.doc_id;
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION doc_versions_bytes_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE documents d SET version_bytes = d.version_bytes - o.bytes
    FROM (SELECT doc_id, sum(octet_length(state)) AS bytes FROM ver_old GROUP BY doc_id) o
    WHERE d.id = o.doc_id;
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION doc_versions_bytes_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- A rename changes no size and must not touch the document's row.
    UPDATE documents d SET version_bytes = d.version_bytes + c.bytes
    FROM (SELECT doc_id, sum(bytes) AS bytes FROM (
            SELECT doc_id, -octet_length(state) AS bytes FROM ver_old
            UNION ALL SELECT doc_id, octet_length(state) FROM ver_new) x
          GROUP BY doc_id HAVING sum(bytes) <> 0) c
    WHERE d.id = c.doc_id;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS doc_versions_bytes_insert ON doc_versions;
CREATE TRIGGER doc_versions_bytes_insert AFTER INSERT ON doc_versions
    REFERENCING NEW TABLE AS ver_new FOR EACH STATEMENT EXECUTE FUNCTION doc_versions_bytes_insert();
DROP TRIGGER IF EXISTS doc_versions_bytes_delete ON doc_versions;
CREATE TRIGGER doc_versions_bytes_delete AFTER DELETE ON doc_versions
    REFERENCING OLD TABLE AS ver_old FOR EACH STATEMENT EXECUTE FUNCTION doc_versions_bytes_delete();
DROP TRIGGER IF EXISTS doc_versions_bytes_update ON doc_versions;
CREATE TRIGGER doc_versions_bytes_update AFTER UPDATE ON doc_versions
    REFERENCING OLD TABLE AS ver_old NEW TABLE AS ver_new FOR EACH STATEMENT EXECUTE FUNCTION doc_versions_bytes_update();

UPDATE documents d SET version_bytes = (SELECT COALESCE(sum(octet_length(state)), 0) FROM doc_versions WHERE doc_id = d.id)
WHERE d.version_bytes IS NULL;
ALTER TABLE documents ALTER COLUMN version_bytes SET DEFAULT 0;
ALTER TABLE documents ALTER COLUMN version_bytes SET NOT NULL;

CREATE TABLE IF NOT EXISTS user_usage (
    user_id      bigint PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    docs_count   bigint NOT NULL DEFAULT 0,
    stored_bytes bigint NOT NULL DEFAULT 0
) WITH (fillfactor = 50); -- updated on every live write: room for HOT updates

CREATE OR REPLACE FUNCTION users_usage_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO user_usage (user_id) SELECT id FROM users_new ON CONFLICT (user_id) DO NOTHING;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS users_usage_insert ON users;
CREATE TRIGGER users_usage_insert AFTER INSERT ON users
    REFERENCING NEW TABLE AS users_new FOR EACH STATEMENT EXECUTE FUNCTION users_usage_insert();

-- documents_usage adds a document's row change to its owners' counters. A
-- transfer updates both owners, the lower id first.
CREATE OR REPLACE FUNCTION documents_usage() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    old_bytes bigint;
    new_bytes bigint;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        old_bytes := COALESCE(octet_length(OLD.snapshot), 0) + COALESCE(OLD.log_bytes, 0) + COALESCE(OLD.version_bytes, 0);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        new_bytes := COALESCE(octet_length(NEW.snapshot), 0) + COALESCE(NEW.log_bytes, 0) + COALESCE(NEW.version_bytes, 0);
    END IF;
    IF TG_OP = 'INSERT' THEN
        UPDATE user_usage SET docs_count = docs_count + 1, stored_bytes = stored_bytes + new_bytes WHERE user_id = NEW.owner_id;
    ELSIF TG_OP = 'DELETE' THEN
        UPDATE user_usage SET docs_count = docs_count - 1, stored_bytes = stored_bytes - old_bytes WHERE user_id = OLD.owner_id;
    ELSIF OLD.owner_id = NEW.owner_id THEN
        IF new_bytes <> old_bytes THEN
            UPDATE user_usage SET stored_bytes = stored_bytes + new_bytes - old_bytes WHERE user_id = NEW.owner_id;
        END IF;
    ELSIF OLD.owner_id < NEW.owner_id THEN
        UPDATE user_usage SET docs_count = docs_count - 1, stored_bytes = stored_bytes - old_bytes WHERE user_id = OLD.owner_id;
        UPDATE user_usage SET docs_count = docs_count + 1, stored_bytes = stored_bytes + new_bytes WHERE user_id = NEW.owner_id;
    ELSE
        UPDATE user_usage SET docs_count = docs_count + 1, stored_bytes = stored_bytes + new_bytes WHERE user_id = NEW.owner_id;
        UPDATE user_usage SET docs_count = docs_count - 1, stored_bytes = stored_bytes - old_bytes WHERE user_id = OLD.owner_id;
    END IF;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS documents_usage_insert_delete ON documents;
CREATE TRIGGER documents_usage_insert_delete AFTER INSERT OR DELETE ON documents
    FOR EACH ROW EXECUTE FUNCTION documents_usage();
-- A live write's own UPDATE (last_seq, updated_at) does not fire this; the
-- log_bytes change of its doc_updates row does.
DROP TRIGGER IF EXISTS documents_usage_update ON documents;
CREATE TRIGGER documents_usage_update AFTER UPDATE OF owner_id, snapshot, log_bytes, version_bytes ON documents
    FOR EACH ROW WHEN (OLD.owner_id IS DISTINCT FROM NEW.owner_id
        OR octet_length(OLD.snapshot) IS DISTINCT FROM octet_length(NEW.snapshot)
        OR OLD.log_bytes IS DISTINCT FROM NEW.log_bytes
        OR OLD.version_bytes IS DISTINCT FROM NEW.version_bytes)
    EXECUTE FUNCTION documents_usage();

INSERT INTO user_usage (user_id, docs_count, stored_bytes)
SELECT u.id, count(d.id), COALESCE(sum(COALESCE(octet_length(d.snapshot), 0) + d.log_bytes + d.version_bytes), 0)
FROM users u LEFT JOIN documents d ON d.owner_id = u.id
WHERE NOT EXISTS (SELECT 1 FROM user_usage x WHERE x.user_id = u.id)
GROUP BY u.id;

-- Every live write updates its document's row (last_seq, updated_at,
-- log_bytes); none of these columns is indexed, so with free space on the
-- page the update is HOT and touches no index. Applies to pages written
-- from now on.
ALTER TABLE documents SET (fillfactor = 80);

-- Login and register counters shared by every pod (#183, ratelimit.go): one
-- row per key ("login|<ip>|<username>", "login-ip|<ip>",
-- "login-user|<username>", "register|<ip>"), never a password or a token.
-- Rows whose window is over are deleted by the hourly purge.
CREATE TABLE IF NOT EXISTS rate_limits (
    key      text        PRIMARY KEY,
    count    integer     NOT NULL,
    "limit"  integer     NOT NULL,
    reset_at timestamptz NOT NULL
);

-- The limiter admits new keys under an advisory lock per hash bucket (#222).
CREATE INDEX IF NOT EXISTS rate_limits_bucket_idx ON rate_limits ((hashtext(key) & 255));

-- Cluster-wide jobs that must run once per interval whatever the number of
-- pods (#183): the hourly purge claimed its run here until the job queue
-- (#193, jobs below) took over. Kept for pods of an older version during a
-- rollout; nothing new writes it.
CREATE TABLE IF NOT EXISTS job_runs (
    job    text        PRIMARY KEY,
    ran_at timestamptz NOT NULL
);

-- Background job queue (#193, jobs.go): workers on every pod take ready jobs
-- with SELECT ... FOR UPDATE SKIP LOCKED, so one job runs on one worker at a
-- time. A taken job is "running" until locked_until; a pod that dies with it
-- leaves it to be taken again after that time. A failed job goes back to
-- "queued" at a later run_at, and to "dead" after max_attempts. unique_key
-- makes an enqueue a no-op while a row with the same key exists (the hourly
-- purge uses one key per hour, so one pod's enqueue wins per hour).
CREATE TABLE IF NOT EXISTS jobs (
    id           bigserial   PRIMARY KEY,
    kind         text        NOT NULL,
    unique_key   text        UNIQUE,
    payload      jsonb       NOT NULL DEFAULT '{}',
    state        text        NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'dead')),
    attempts     integer     NOT NULL DEFAULT 0,
    max_attempts integer     NOT NULL,
    run_at       timestamptz NOT NULL DEFAULT now(),
    locked_until timestamptz,
    last_error   text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz
);
-- The workers' poll reads only queued and running rows.
CREATE INDEX IF NOT EXISTS jobs_ready_idx ON jobs (run_at) WHERE state IN ('queued', 'running');
-- Joins that stream a value larger than one read (#247, syncjoin.go): a
-- snapshot (seq = its snapshot_seq) or a log row (seq = its seq). While
-- a pin is unexpired, a compaction that would remove that value waits,
-- unless more than 5 x the compaction threshold of rows follow the
-- snapshot. A join renews its pin while it streams and deletes it when the
-- value is written; a pin left by a crashed pod expires, and the hourly
-- purge deletes expired pins.
CREATE TABLE IF NOT EXISTS join_pins (
    id     bigserial   PRIMARY KEY,
    doc_id uuid        NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
    seq    bigint      NOT NULL,
    until  timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS join_pins_doc_id_idx ON join_pins (doc_id, seq);

-- A join reads a snapshot or log row larger than one piece with substring,
-- a piece at a time (#226, syncjoin.go). A compressed value is decompressed
-- from its start up to the piece's end on every read, so n pieces cost about
-- n^2/2 pieces of decompression; stored uncompressed out of line, a piece
-- reads only its own chunks (#257). Storage counts octet_length, so usage
-- and limits are unchanged; the disk holds these values uncompressed.
-- Applies to values written from now on: a snapshot is rewritten by its
-- next compaction.
ALTER TABLE documents ALTER COLUMN snapshot SET STORAGE EXTERNAL;
ALTER TABLE doc_updates ALTER COLUMN data SET STORAGE EXTERNAL;

-- Telegram chat ID for access-request notifications (#339).
ALTER TABLE users ADD COLUMN IF NOT EXISTS telegram_chat_id text;
