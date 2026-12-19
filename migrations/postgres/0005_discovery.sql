-- 0005_discovery.sql · PostgreSQL 14+
-- Read-only discovery observations and topology review candidates.

CREATE TABLE IF NOT EXISTS observation (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    run_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    endpoint VARCHAR(255) NOT NULL,
    action_key VARCHAR(64) NOT NULL,
    engine VARCHAR(32) NOT NULL DEFAULT '',
    version VARCHAR(64) NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 0,
    data_dir VARCHAR(512) NOT NULL DEFAULT '',
    role VARCHAR(32) NOT NULL DEFAULT '',
    node_id VARCHAR(128) NOT NULL DEFAULT '',
    cluster_enabled SMALLINT NOT NULL DEFAULT 0,
    cluster_state VARCHAR(32) NOT NULL DEFAULT '',
    completeness VARCHAR(16) NOT NULL DEFAULT '',
    error_class VARCHAR(32) NOT NULL DEFAULT '',
    error_code VARCHAR(64) NOT NULL DEFAULT '',
    issues_json TEXT NOT NULL,
    evidence_json TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    fingerprint CHAR(64) NOT NULL,
    observed_at TIMESTAMPTZ(6) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT uq_observation_run_host_endpoint UNIQUE (run_id, host_id, endpoint),
    CONSTRAINT fk_observation_run FOREIGN KEY (run_id) REFERENCES workflow_run (id),
    CONSTRAINT fk_observation_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_observation_host_observed ON observation (host_id, observed_at, id);
CREATE INDEX IF NOT EXISTS idx_observation_host_port ON observation (host_id, port, observed_at);

CREATE TABLE IF NOT EXISTS candidate (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    run_id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    candidate_key CHAR(64) NOT NULL,
    name_suggest VARCHAR(128) NOT NULL DEFAULT '',
    engine VARCHAR(32) NOT NULL DEFAULT '',
    topology VARCHAR(16) NOT NULL,
    primary_idc_id VARCHAR(36) NOT NULL DEFAULT '',
    members_json TEXT NOT NULL,
    proxies_json TEXT NOT NULL,
    conflicts_json TEXT NOT NULL,
    missing_json TEXT NOT NULL,
    slots_json TEXT NOT NULL,
    status VARCHAR(24) NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    snapshot_digest CHAR(64) NOT NULL,
    review_run_id VARCHAR(36) NOT NULL DEFAULT '',
    review_status VARCHAR(16) NOT NULL DEFAULT '',
    review_requested_at TIMESTAMPTZ(6) NULL,
    reviewed_at TIMESTAMPTZ(6) NULL,
    review_expires_at TIMESTAMPTZ(6) NULL,
    confirmed_cluster_id VARCHAR(36) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT uq_candidate_run_key UNIQUE (run_id, candidate_key),
    CONSTRAINT fk_candidate_run FOREIGN KEY (run_id) REFERENCES workflow_run (id)
);

CREATE INDEX IF NOT EXISTS idx_candidate_run ON candidate (run_id, created_at, id);
CREATE INDEX IF NOT EXISTS idx_candidate_status ON candidate (status, updated_at, id);
