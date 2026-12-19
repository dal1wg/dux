-- 0002_access.sql · PostgreSQL 14+
-- Accounts, sessions, role bindings, scoped grants and append-only audit.

CREATE TABLE IF NOT EXISTS account (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    username VARCHAR(128) NOT NULL,
    username_norm VARCHAR(128) NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    disabled SMALLINT NOT NULL DEFAULT 0,
    must_change_password SMALLINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_account_username_norm ON account (username_norm);

CREATE TABLE IF NOT EXISTS role (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    account_id VARCHAR(36) NOT NULL,
    name VARCHAR(32) NOT NULL,
    auth_version BIGINT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT uq_role_account UNIQUE (account_id),
    CONSTRAINT fk_role_account FOREIGN KEY (account_id) REFERENCES account (id)
);

CREATE INDEX IF NOT EXISTS idx_role_name ON role (name);

CREATE TABLE IF NOT EXISTS grant_scope (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    account_id VARCHAR(36) NOT NULL,
    action VARCHAR(64) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(64) NOT NULL DEFAULT '',
    target_id VARCHAR(64) NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ(6) NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT fk_grant_account FOREIGN KEY (account_id) REFERENCES account (id)
);

CREATE INDEX IF NOT EXISTS idx_grant_account ON grant_scope (account_id);

CREATE TABLE IF NOT EXISTS session (
    token_hash CHAR(64) NOT NULL PRIMARY KEY,
    account_id VARCHAR(36) NOT NULL,
    role_id VARCHAR(36) NOT NULL,
    auth_version BIGINT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    last_seen_at TIMESTAMPTZ(6) NOT NULL,
    idle_expires_at TIMESTAMPTZ(6) NOT NULL,
    expires_at TIMESTAMPTZ(6) NOT NULL,
    revoked_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT fk_session_account FOREIGN KEY (account_id) REFERENCES account (id),
    CONSTRAINT fk_session_role FOREIGN KEY (role_id) REFERENCES role (id)
);

CREATE INDEX IF NOT EXISTS idx_session_account ON session (account_id);
CREATE INDEX IF NOT EXISTS idx_session_expires ON session (expires_at);

CREATE TABLE IF NOT EXISTS audit_event (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    request_id VARCHAR(64) NOT NULL,
    actor_id VARCHAR(36) NOT NULL DEFAULT '',
    actor_name VARCHAR(128) NOT NULL DEFAULT '',
    action VARCHAR(64) NOT NULL,
    target_id VARCHAR(64) NOT NULL DEFAULT '',
    target_type VARCHAR(32) NOT NULL DEFAULT '',
    idc_id VARCHAR(64) NOT NULL DEFAULT '',
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    result VARCHAR(16) NOT NULL,
    reason_code VARCHAR(64) NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ(6) NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_target_time ON audit_event (target_id, occurred_at, id);
CREATE INDEX IF NOT EXISTS idx_audit_request ON audit_event (request_id, occurred_at, id);
CREATE INDEX IF NOT EXISTS idx_audit_occurred ON audit_event (occurred_at, id);
