-- Deletes the accounts and documents of one load-test run (#197): users
-- lt<RUN_ID>u<n>, lt<RUN_ID>s<n>, lt<RUN_ID>b<n> and lt<RUN_ID>c<n>
-- (k6/lib.js userName), their documents with every update, version,
-- member and access request, and their memberships and versions elsewhere.
--
-- Dry run (counts only, nothing deleted):
--   psql "$DATABASE_URL" -v run_id=<RUN_ID> -f docs/load-testing/cleanup.sql
-- Delete:
--   psql "$DATABASE_URL" -v run_id=<RUN_ID> -v commit=yes -f docs/load-testing/cleanup.sql
--
-- The last step of every run against a shared database (README.md,
-- "Paid runs for the owner"). One transaction: all or nothing.
\set ON_ERROR_STOP on

\if :{?run_id}
\else
  \echo 'cleanup.sql: pass -v run_id=<RUN_ID> (1 to 12 characters a-z, 0-9)'
  \quit
\endif

SELECT :'run_id' ~ '^[a-z0-9]{1,12}$' AS run_id_ok \gset
\if :run_id_ok
\else
  \echo 'cleanup.sql: run_id must be 1 to 12 characters a-z, 0-9'
  \quit
\endif

BEGIN;

-- Exactly the names the suite creates: lt, the run, one kind letter, digits.
CREATE TEMP TABLE lt_users ON COMMIT DROP AS
SELECT id, username FROM users WHERE username ~ ('^lt' || :'run_id' || '[usbc][0-9]+$');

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
