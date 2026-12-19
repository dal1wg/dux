-- 0001_core.sql · MySQL 8.0+
-- 迁移控制表。业务表由后续与任务号成对的增量迁移创建。
-- 本文件同时由迁移器在取得迁移锁后执行；IF NOT EXISTS 保证引导可重复执行。

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INT NOT NULL,
    name VARCHAR(191) NOT NULL,
    checksum CHAR(64) NOT NULL,
    status VARCHAR(16) NOT NULL,
    started_at DATETIME(6) NOT NULL,
    applied_at DATETIME(6) NULL,
    PRIMARY KEY (version),
    KEY idx_schema_migrations_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
