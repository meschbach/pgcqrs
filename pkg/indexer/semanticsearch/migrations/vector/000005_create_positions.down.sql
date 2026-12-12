DROP TABLE IF EXISTS positions;
-- Retired embedding-schema tables. They are absent on a fresh vector database;
-- dropping them here lets the documented full-unwind path clear a legacy
-- database that reused these migration versions.
DROP TABLE IF EXISTS embedded_vectors_4096;
DROP TABLE IF EXISTS embedded_documents_4096;
DROP TABLE IF EXISTS embedded_vectors_2560;
DROP TABLE IF EXISTS embedded_documents_2560;
DROP TABLE IF EXISTS embedded_vectors_1024;
DROP TABLE IF EXISTS embedded_documents_1024;
DROP TABLE IF EXISTS embedded_vectors_768;
DROP TABLE IF EXISTS embedded_documents_768;
DROP TABLE IF EXISTS embedded_vectors_384;
DROP TABLE IF EXISTS embedded_documents_384;
