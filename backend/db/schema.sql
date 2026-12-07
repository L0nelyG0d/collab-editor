-- collab-editor schema. Idempotent: applied at every server start.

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
