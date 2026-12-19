-- 0008_process_identity.sql · PostgreSQL 14+
-- Persisted reliable process start identity for confirmed instances.

ALTER TABLE instance ADD COLUMN process_start_time VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE instance ADD COLUMN observed_process_start_time VARCHAR(128) NOT NULL DEFAULT '';
