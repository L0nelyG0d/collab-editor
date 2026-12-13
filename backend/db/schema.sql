-- collab-editor schema. Idempotent and additive: applied at a server start or by
-- "server migrate" when the database records an older version, or this version
-- with another hash (#178, #204). A server with an older file never applies it.
-- Raise the number below by one with every change to this file.
-- schema-version: 1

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
