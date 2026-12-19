-- 0003_hosts.sql · PostgreSQL 14+
-- Physical IDC/rack/host inventory, Minion certificates and connection epochs.

CREATE TABLE IF NOT EXISTS idc (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_idc_name_norm ON idc (name_norm);

CREATE TABLE IF NOT EXISTS rack (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    idc_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT uq_rack_idc_name UNIQUE (idc_id, name_norm),
    CONSTRAINT fk_rack_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
);

CREATE TABLE IF NOT EXISTS host (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    idc_id VARCHAR(36) NOT NULL,
    rack_id VARCHAR(36) NOT NULL DEFAULT '',
    name VARCHAR(128) NOT NULL,
    mode VARCHAR(16) NOT NULL,
    maintenance SMALLINT NOT NULL DEFAULT 0,
    status VARCHAR(24) NOT NULL,
    agent_version VARCHAR(64) NOT NULL DEFAULT '',
    protocol_major INTEGER NOT NULL DEFAULT 0,
    protocol_minor INTEGER NOT NULL DEFAULT 0,
    capabilities VARCHAR(1024) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    approved_at TIMESTAMPTZ(6) NULL,
    approved_by VARCHAR(36) NOT NULL DEFAULT '',
    disabled_at TIMESTAMPTZ(6) NULL,
    disabled_by VARCHAR(36) NOT NULL DEFAULT '',
    CONSTRAINT fk_host_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
);

CREATE INDEX IF NOT EXISTS idx_host_idc_status ON host (idc_id, status, id);
CREATE INDEX IF NOT EXISTS idx_host_created ON host (created_at, id);

CREATE TABLE IF NOT EXISTS minion_certificate (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    host_id VARCHAR(36) NOT NULL,
    fingerprint CHAR(64) NOT NULL,
    purpose VARCHAR(16) NOT NULL,
    not_before TIMESTAMPTZ(6) NOT NULL,
    not_after TIMESTAMPTZ(6) NOT NULL,
    registered_at TIMESTAMPTZ(6) NOT NULL,
    registered_by VARCHAR(36) NOT NULL,
    revoked_at TIMESTAMPTZ(6) NULL,
    revoked_by VARCHAR(36) NOT NULL DEFAULT '',
    CONSTRAINT uq_minion_cert_fingerprint UNIQUE (fingerprint),
    CONSTRAINT fk_minion_cert_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_minion_cert_host_purpose ON minion_certificate (host_id, purpose);

CREATE TABLE IF NOT EXISTS minion_session (
    host_id VARCHAR(36) NOT NULL PRIMARY KEY,
    certificate_fingerprint CHAR(64) NOT NULL,
    epoch BIGINT NOT NULL,
    gateway_id VARCHAR(128) NOT NULL,
    last_seen TIMESTAMPTZ(6) NOT NULL,
    status VARCHAR(16) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT fk_minion_session_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_minion_session_gateway ON minion_session (gateway_id, status, last_seen);
