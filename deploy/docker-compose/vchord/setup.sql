-- Dev-stack roles for the vector database:
--   * postgres (the container superuser) applies the schema: migration 000001
--     creates extensions, which requires superuser. Operators hand this DSN
--     to ./migrator vector up via --url or PGCQRS_SEMANTIC_SEARCH_STORE_URL;
--     the service uses a DML-only DSN for the pgcqrs app user. Static SQL
--     cannot interpolate that variable, so the grants below stay explicit.
--   * pgcqrs (the app user) is the runtime role: DML only, no DDL, no
--     ownership. The database is owned by postgres so pgcqrs cannot create
--     or alter tables in it.
CREATE USER pgcqrs WITH PASSWORD 'pgcqrs-password';
CREATE DATABASE pgcqrs_vector WITH ENCODING 'UTF8' LC_COLLATE = 'en_US.utf8' LC_CTYPE = 'en_US.utf8' ;
\connect pgcqrs_vector
GRANT CONNECT ON DATABASE pgcqrs_vector TO pgcqrs;
-- Runtime DML on every table and sequence the migrator (superuser) creates:
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO pgcqrs;
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO pgcqrs;
