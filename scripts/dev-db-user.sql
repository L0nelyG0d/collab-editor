-- Gives dev its own database and login, separate from prod (#44). Run by
-- scripts/setup-dev-db.sh as the RDS master user; safe to run again.
-- The password comes from the environment variable DEV_DB_PASSWORD.
\set ON_ERROR_STOP on
\getenv dev_password DEV_DB_PASSWORD
SELECT 'CREATE ROLE collab_dev LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'collab_dev') \gexec
ALTER ROLE collab_dev LOGIN NOCREATEDB NOCREATEROLE PASSWORD :'dev_password';
-- The master user must be a member of the role to hand objects over to it.
SELECT format('GRANT collab_dev TO %I', current_user) \gexec
SELECT 'CREATE DATABASE collab_dev OWNER collab_dev' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'collab_dev') \gexec
ALTER DATABASE collab_dev OWNER TO collab_dev;

-- By default every login may connect to every database.
REVOKE CONNECT, TEMPORARY ON DATABASE collab FROM PUBLIC;
REVOKE CONNECT, TEMPORARY ON DATABASE collab_dev FROM PUBLIC;

-- Existing dev tables; their sequences follow. Not REASSIGN OWNED: that would
-- also hand over the prod database.
\connect collab_dev
SELECT format('ALTER TABLE public.%I OWNER TO collab_dev', tablename) FROM pg_tables
WHERE schemaname = 'public' AND tableowner <> 'collab_dev' \gexec
