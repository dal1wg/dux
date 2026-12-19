-- 0004_workflow.sql · MySQL 8.0+
-- Workflow templates/runs/steps/jobs and idempotent request deduplication.

CREATE TABLE IF NOT EXISTS workflow_template (
    id VARCHAR(36) NOT NULL,
    version INT NOT NULL,
    name VARCHAR(128) NOT NULL,
    definition TEXT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id, version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS workflow_run (
    id VARCHAR(36) NOT NULL,
    template_id VARCHAR(36) NOT NULL,
    template_version INT NOT NULL,
    state VARCHAR(24) NOT NULL,
    params_digest CHAR(64) NOT NULL,
    allowed_partial SMALLINT NOT NULL DEFAULT 0,
    created_by VARCHAR(36) NOT NULL,
    request_id VARCHAR(64) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    started_at DATETIME(6) NULL,
    completed_at DATETIME(6) NULL,
    PRIMARY KEY (id),
    KEY idx_workflow_run_state (state, updated_at, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS step_run (
    id VARCHAR(36) NOT NULL,
    run_id VARCHAR(36) NOT NULL,
    step_key VARCHAR(64) NOT NULL,
    position INT NOT NULL,
    state VARCHAR(24) NOT NULL,
    next_at DATETIME(6) NOT NULL,
    lease_owner VARCHAR(128) NOT NULL,
    lease_epoch BIGINT NOT NULL DEFAULT 0,
    lease_expires_at DATETIME(6) NULL,
    attempt INT NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    started_at DATETIME(6) NULL,
    completed_at DATETIME(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_step_run_key (run_id, step_key),
    KEY idx_step_run_claim (state, next_at, id),
    CONSTRAINT fk_step_run_run FOREIGN KEY (run_id) REFERENCES workflow_run (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS job (
    id VARCHAR(36) NOT NULL,
    run_id VARCHAR(36) NOT NULL,
    step_id VARCHAR(36) NOT NULL,
    step_key VARCHAR(64) NOT NULL,
    target_id VARCHAR(36) NOT NULL,
    target_type VARCHAR(16) NOT NULL,
    idc_id VARCHAR(36) NOT NULL,
    action_key VARCHAR(64) NOT NULL,
    action_class VARCHAR(16) NOT NULL,
    params_digest CHAR(64) NOT NULL,
    params_json TEXT NOT NULL,
    state VARCHAR(24) NOT NULL,
    attempt INT NOT NULL DEFAULT 0,
    lease_owner VARCHAR(128) NOT NULL,
    lease_epoch BIGINT NOT NULL DEFAULT 0,
    lease_expires_at DATETIME(6) NULL,
    next_at DATETIME(6) NOT NULL,
    result_outcome VARCHAR(16) NOT NULL,
    result_id VARCHAR(36) NOT NULL,
    error_code VARCHAR(64) NOT NULL,
    evidence_digest CHAR(64) NOT NULL,
    result_json MEDIUMTEXT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    dispatched_at DATETIME(6) NULL,
    completed_at DATETIME(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_job_step_target_action (step_id, target_id, action_key),
    KEY idx_job_claim (target_id, state, next_at, id),
    KEY idx_job_step (step_id, state),
    KEY idx_job_state_next (state, next_at, id),
    CONSTRAINT fk_job_run FOREIGN KEY (run_id) REFERENCES workflow_run (id),
    CONSTRAINT fk_job_step FOREIGN KEY (step_id) REFERENCES step_run (id),
    CONSTRAINT fk_job_target FOREIGN KEY (target_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS request_dedup (
    actor_id VARCHAR(36) NOT NULL,
    operation VARCHAR(64) NOT NULL,
    idem_key VARCHAR(128) NOT NULL,
    request_digest CHAR(64) NOT NULL,
    resource_type VARCHAR(32) NOT NULL,
    resource_id VARCHAR(36) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    PRIMARY KEY (actor_id, operation, idem_key),
    KEY idx_request_dedup_resource (resource_type, resource_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
