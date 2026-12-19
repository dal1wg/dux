-- 0004_workflow.sql · PostgreSQL 14+
-- Workflow templates/runs/steps/jobs and idempotent request deduplication.

CREATE TABLE IF NOT EXISTS workflow_template (
    id VARCHAR(36) NOT NULL,
    version INTEGER NOT NULL,
    name VARCHAR(128) NOT NULL,
    definition TEXT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (id, version)
);

CREATE TABLE IF NOT EXISTS workflow_run (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    template_id VARCHAR(36) NOT NULL,
    template_version INTEGER NOT NULL,
    state VARCHAR(24) NOT NULL,
    params_digest CHAR(64) NOT NULL,
    allowed_partial SMALLINT NOT NULL DEFAULT 0,
    created_by VARCHAR(36) NOT NULL,
    request_id VARCHAR(64) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    started_at TIMESTAMPTZ(6) NULL,
    completed_at TIMESTAMPTZ(6) NULL
);

CREATE INDEX IF NOT EXISTS idx_workflow_run_state ON workflow_run (state, updated_at, id);

CREATE TABLE IF NOT EXISTS step_run (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    run_id VARCHAR(36) NOT NULL,
    step_key VARCHAR(64) NOT NULL,
    position INTEGER NOT NULL,
    state VARCHAR(24) NOT NULL,
    next_at TIMESTAMPTZ(6) NOT NULL,
    lease_owner VARCHAR(128) NOT NULL,
    lease_epoch BIGINT NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ(6) NULL,
    attempt INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    started_at TIMESTAMPTZ(6) NULL,
    completed_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT uq_step_run_key UNIQUE (run_id, step_key),
    CONSTRAINT fk_step_run_run FOREIGN KEY (run_id) REFERENCES workflow_run (id)
);

CREATE INDEX IF NOT EXISTS idx_step_run_claim ON step_run (state, next_at, id);

CREATE TABLE IF NOT EXISTS job (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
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
    attempt INTEGER NOT NULL DEFAULT 0,
    lease_owner VARCHAR(128) NOT NULL,
    lease_epoch BIGINT NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ(6) NULL,
    next_at TIMESTAMPTZ(6) NOT NULL,
    result_outcome VARCHAR(16) NOT NULL,
    result_id VARCHAR(36) NOT NULL,
    error_code VARCHAR(64) NOT NULL,
    evidence_digest CHAR(64) NOT NULL,
    result_json TEXT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    dispatched_at TIMESTAMPTZ(6) NULL,
    completed_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT uq_job_step_target_action UNIQUE (step_id, target_id, action_key),
    CONSTRAINT fk_job_run FOREIGN KEY (run_id) REFERENCES workflow_run (id),
    CONSTRAINT fk_job_step FOREIGN KEY (step_id) REFERENCES step_run (id),
    CONSTRAINT fk_job_target FOREIGN KEY (target_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_job_claim ON job (target_id, state, next_at, id);
CREATE INDEX IF NOT EXISTS idx_job_step ON job (step_id, state);
CREATE INDEX IF NOT EXISTS idx_job_state_next ON job (state, next_at, id);

CREATE TABLE IF NOT EXISTS request_dedup (
    actor_id VARCHAR(36) NOT NULL,
    operation VARCHAR(64) NOT NULL,
    idem_key VARCHAR(128) NOT NULL,
    request_digest CHAR(64) NOT NULL,
    resource_type VARCHAR(32) NOT NULL,
    resource_id VARCHAR(36) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (actor_id, operation, idem_key)
);

CREATE INDEX IF NOT EXISTS idx_request_dedup_resource ON request_dedup (resource_type, resource_id);
