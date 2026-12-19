-- 0003_hosts.sql · MySQL 8.0+
-- Physical IDC/rack/host inventory, Minion certificates and connection epochs.

CREATE TABLE IF NOT EXISTS idc (
    id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_idc_name_norm (name_norm)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS rack (
    id VARCHAR(36) NOT NULL,
    idc_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_rack_idc_name (idc_id, name_norm),
    CONSTRAINT fk_rack_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS host (
    id VARCHAR(36) NOT NULL,
    idc_id VARCHAR(36) NOT NULL,
    rack_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    mode VARCHAR(16) NOT NULL,
    maintenance SMALLINT NOT NULL DEFAULT 0,
    status VARCHAR(24) NOT NULL,
    agent_version VARCHAR(64) NOT NULL,
    protocol_major INT NOT NULL DEFAULT 0,
    protocol_minor INT NOT NULL DEFAULT 0,
    capabilities VARCHAR(1024) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    approved_at DATETIME(6) NULL,
    approved_by VARCHAR(36) NOT NULL,
    disabled_at DATETIME(6) NULL,
    disabled_by VARCHAR(36) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_host_idc_status (idc_id, status, id),
    KEY idx_host_created (created_at, id),
    CONSTRAINT fk_host_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS minion_certificate (
    id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    fingerprint CHAR(64) NOT NULL,
    purpose VARCHAR(16) NOT NULL,
    not_before DATETIME(6) NOT NULL,
    not_after DATETIME(6) NOT NULL,
    registered_at DATETIME(6) NOT NULL,
    registered_by VARCHAR(36) NOT NULL,
    revoked_at DATETIME(6) NULL,
    revoked_by VARCHAR(36) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_minion_cert_fingerprint (fingerprint),
    KEY idx_minion_cert_host_purpose (host_id, purpose),
    CONSTRAINT fk_minion_cert_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS minion_session (
    host_id VARCHAR(36) NOT NULL,
    certificate_fingerprint CHAR(64) NOT NULL,
    epoch BIGINT NOT NULL,
    gateway_id VARCHAR(128) NOT NULL,
    last_seen DATETIME(6) NOT NULL,
    status VARCHAR(16) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (host_id),
    KEY idx_minion_session_gateway (gateway_id, status, last_seen),
    CONSTRAINT fk_minion_session_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
