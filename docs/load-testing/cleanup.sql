-- Deletes the accounts and documents of one load-test run (#197): users
-- lt<RUN_ID>u<n>, lt<RUN_ID>s<n>, lt<RUN_ID>b<n> and lt<RUN_ID>c<n>
-- (k6/lib.js userName), their documents with every update, version,
-- member and access request, and their memberships and versions elsewhere.
--
-- Dry run (counts only, nothing deleted):
--   psql "$DATABASE_URL" -v run_id=<RUN_ID> -f docs/load-testing/cleanup.sql
-- It prints the counts and the first and last account by creation time;
-- check that both fall within the run before you delete.
-- Delete:
--   psql "$DATABASE_URL" -v run_id=<RUN_ID> -v commit=yes -f docs/load-testing/cleanup.sql
--
-- The last step of every run against a shared database (README.md,
-- "Paid runs for the owner"). One transaction: all or nothing.
\set ON_ERROR_STOP on

-- A run's accounts are found by name only, so the RUN_ID must be one no real
-- account can share by chance: exactly 12 hex characters, as a production
-- run requires (k6/config.js; `openssl rand -hex 6`). A refusal fails with a
-- non-zero exit (#211), so a scripted last step does not report success.
\if :{?run_id}
\else
  \set run_id ''
\endif
SELECT :'run_id' ~ '^[0-9a-f]{12}$' AS run_id_ok \gset
\if :run_id_ok
\else
  DO $$ BEGIN RAISE EXCEPTION 'cleanup.sql: run_id must be exactly 12 characters 0-9, a-f (the run''s RUN_ID, from openssl rand -hex 6); nothing deleted'; END $$;
\endif

BEGIN;

-- Exactly the names the suite creates: lt, the run, one kind letter, digits.
CREATE TEMP TABLE lt_users ON COMMIT DROP AS
SELECT id, username, created_at FROM users WHERE username ~ ('^lt' || :'run_id' || '[usbc][0-9]+$');

CREATE TEMP TABLE lt_docs ON COMMIT DROP AS
SELECT id FROM documents WHERE owner_id IN (SELECT id FROM lt_users);

SELECT
    (SELECT count(*) FROM lt_users) AS users,
    (SELECT count(*) FROM lt_docs) AS documents,
    (SELECT count(*) FROM doc_updates WHERE doc_id IN (SELECT id FROM lt_docs)) AS updates,
    (SELECT count(*) FROM doc_versions WHERE doc_id IN (SELECT id FROM lt_docs)
        OR author_id IN (SELECT id FROM lt_users)) AS versions,
    (SELECT count(*) FROM doc_members WHERE user_id IN (SELECT id FROM lt_users)
        AND doc_id NOT IN (SELECT id FROM lt_docs)) AS memberships_elsewhere;

-- The first and last accounts by creation time: all of them belong to the
-- run's time window, or something else has the run's names.
(SELECT 'first' AS account, username, created_at FROM lt_users ORDER BY created_at, username LIMIT 1)
UNION ALL
(SELECT 'last', username, created_at FROM lt_users ORDER BY created_at DESC, username DESC LIMIT 1);

-- Versions an account of the run wrote on a document it does not own (the
-- author has no ON DELETE action), then its own documents (updates,
-- versions, members and access requests cascade), then the accounts
-- (memberships and access requests elsewhere cascade; added_by is set null).
DELETE FROM doc_versions WHERE author_id IN (SELECT id FROM lt_users);
DELETE FROM documents WHERE id IN (SELECT id FROM lt_docs);
DELETE FROM users WHERE id IN (SELECT id FROM lt_users);

\if :{?commit}
  \if :commit
    COMMIT;
    \echo 'cleanup.sql: deleted'
  \else
    ROLLBACK;
    \echo 'cleanup.sql: dry run, nothing deleted (pass -v commit=yes to delete)'
  \endif
\else
  ROLLBACK;
  \echo 'cleanup.sql: dry run, nothing deleted (pass -v commit=yes to delete)'
\endif
