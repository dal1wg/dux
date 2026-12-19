-- 0002_access.sql · MySQL 8.0+
-- Accounts, sessions, role bindings, scoped grants and append-only audit.

CREATE TABLE IF NOT EXISTS account (
    id VARCHAR(36) NOT NULL,
    username VARCHAR(128) NOT NULL,
    username_norm VARCHAR(128) NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    disabled SMALLINT NOT NULL DEFAULT 0,
    must_change_password SMALLINT NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_account_username_norm (username_norm)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS role (
    id VARCHAR(36) NOT NULL,
    account_id VARCHAR(36) NOT NULL,
    name VARCHAR(32) NOT NULL,
    auth_version BIGINT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_role_account (account_id),
    KEY idx_role_name (name),
    CONSTRAINT fk_role_account FOREIGN KEY (account_id) REFERENCES account (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS grant_scope (
    id VARCHAR(36) NOT NULL,
    account_id VARCHAR(36) NOT NULL,
    action VARCHAR(64) NOT NULL,
    project_id VARCHAR(64) NOT NULL,
    idc_id VARCHAR(64) NOT NULL,
    target_id VARCHAR(64) NOT NULL,
    expires_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_grant_account (account_id),
    CONSTRAINT fk_grant_account FOREIGN KEY (account_id) REFERENCES account (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS session (
    token_hash CHAR(64) NOT NULL,
    account_id VARCHAR(36) NOT NULL,
    role_id VARCHAR(36) NOT NULL,
    auth_version BIGINT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    last_seen_at DATETIME(6) NOT NULL,
    idle_expires_at DATETIME(6) NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    revoked_at DATETIME(6) NULL,
    PRIMARY KEY (token_hash),
    KEY idx_session_account (account_id),
    KEY idx_session_expires (expires_at),
    CONSTRAINT fk_session_account FOREIGN KEY (account_id) REFERENCES account (id),
    CONSTRAINT fk_session_role FOREIGN KEY (role_id) REFERENCES role (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS audit_event (
    id VARCHAR(36) NOT NULL,
    request_id VARCHAR(64) NOT NULL,
    actor_id VARCHAR(36) NOT NULL,
    actor_name VARCHAR(128) NOT NULL,
    action VARCHAR(64) NOT NULL,
    target_id VARCHAR(64) NOT NULL,
    target_type VARCHAR(32) NOT NULL,
    idc_id VARCHAR(64) NOT NULL,
    project_id VARCHAR(64) NOT NULL,
    result VARCHAR(16) NOT NULL,
    reason_code VARCHAR(64) NOT NULL,
    occurred_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_audit_target_time (target_id, occurred_at, id),
    KEY idx_audit_request (request_id, occurred_at, id),
    KEY idx_audit_occurred (occurred_at, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
