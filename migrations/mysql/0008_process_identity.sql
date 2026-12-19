-- 0008_process_identity.sql · MySQL 8.0+
-- Persisted reliable process start identity for confirmed instances.

ALTER TABLE instance
    ADD COLUMN process_start_time VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN observed_process_start_time VARCHAR(128) NOT NULL DEFAULT '';
