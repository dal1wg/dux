-- 0001_core.sql · PostgreSQL 14+
-- 迁移控制表。业务表由后续与任务号成对的增量迁移创建。
-- 本文件同时由迁移器在取得迁移锁后执行；IF NOT EXISTS 保证引导可重复执行。

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER NOT NULL,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at TIMESTAMPTZ(6) NOT NULL,
    applied_at TIMESTAMPTZ(6) NULL,
    PRIMARY KEY (version)
);

CREATE INDEX IF NOT EXISTS idx_schema_migrations_status
    ON schema_migrations (status);
