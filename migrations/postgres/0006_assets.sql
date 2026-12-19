-- 0006_assets.sql · PostgreSQL 14+
-- Confirmed logical assets, active endpoint claims, proxy groups and binding history.

CREATE TABLE IF NOT EXISTS cluster (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    engine VARCHAR(32) NOT NULL,
    topology VARCHAR(16) NOT NULL,
    status VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    cluster_identity VARCHAR(255) NOT NULL DEFAULT '',
    created_by VARCHAR(36) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    detached_at TIMESTAMPTZ(6) NULL,
    detach_reason VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT uq_cluster_project_idc_name UNIQUE (project_id, idc_id, name_norm),
    CONSTRAINT fk_cluster_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
);

CREATE INDEX IF NOT EXISTS idx_cluster_scope ON cluster (project_id, idc_id, status, id);

CREATE TABLE IF NOT EXISTS shard (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    cluster_id VARCHAR(36) NOT NULL,
    shard_index INTEGER NOT NULL,
    slot_start INTEGER NOT NULL DEFAULT -1,
    slot_end INTEGER NOT NULL DEFAULT -1,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT uq_shard_cluster_index UNIQUE (cluster_id, shard_index),
    CONSTRAINT fk_shard_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id)
);

CREATE TABLE IF NOT EXISTS instance (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    shard_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INTEGER NOT NULL,
    engine VARCHAR(32) NOT NULL,
    version VARCHAR(64) NOT NULL DEFAULT '',
    role VARCHAR(16) NOT NULL,
    node_id VARCHAR(128) NOT NULL DEFAULT '',
    data_dir VARCHAR(512) NOT NULL DEFAULT '',
    management_state VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    isolation_reason VARCHAR(255) NOT NULL DEFAULT '',
    isolation_observation TEXT NOT NULL,
    isolated_at TIMESTAMPTZ(6) NULL,
    observed_role VARCHAR(16) NOT NULL DEFAULT '',
    observed_version VARCHAR(64) NOT NULL DEFAULT '',
    observed_data_dir VARCHAR(512) NOT NULL DEFAULT '',
    observed_node_id VARCHAR(128) NOT NULL DEFAULT '',
    observed_at TIMESTAMPTZ(6) NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    retired_at TIMESTAMPTZ(6) NULL,
    retire_reason VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT fk_instance_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id),
    CONSTRAINT fk_instance_shard FOREIGN KEY (shard_id) REFERENCES shard (id),
    CONSTRAINT fk_instance_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_instance_cluster ON instance (cluster_id, management_state);
CREATE INDEX IF NOT EXISTS idx_instance_host_port ON instance (host_id, port, management_state);
CREATE INDEX IF NOT EXISTS idx_instance_shard ON instance (shard_id);

CREATE TABLE IF NOT EXISTS endpoint_binding (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    owner_kind VARCHAR(16) NOT NULL,
    owner_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INTEGER NOT NULL,
    binding_version BIGINT NOT NULL,
    status VARCHAR(16) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    released_at TIMESTAMPTZ(6) NULL,
    release_reason VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT uq_endpoint_binding_owner UNIQUE (owner_kind, owner_id),
    CONSTRAINT fk_endpoint_binding_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_endpoint_binding_host ON endpoint_binding (host_id, port, status);

CREATE TABLE IF NOT EXISTS port_claim (
    host_id VARCHAR(36) NOT NULL,
    port INTEGER NOT NULL,
    owner_kind VARCHAR(16) NOT NULL,
    owner_id VARCHAR(36) NOT NULL,
    binding_version BIGINT NOT NULL,
    claimed_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (host_id, port),
    CONSTRAINT fk_port_claim_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_port_claim_owner ON port_claim (owner_kind, owner_id);

CREATE TABLE IF NOT EXISTS slot_range (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    cluster_id VARCHAR(36) NOT NULL,
    shard_id VARCHAR(36) NOT NULL,
    start_slot INTEGER NOT NULL,
    end_slot INTEGER NOT NULL,
    binding_version BIGINT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT fk_slot_range_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id),
    CONSTRAINT fk_slot_range_shard FOREIGN KEY (shard_id) REFERENCES shard (id)
);

CREATE INDEX IF NOT EXISTS idx_slot_range_cluster ON slot_range (cluster_id, start_slot);

CREATE TABLE IF NOT EXISTS proxy_group (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    cluster_id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    status VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    created_by VARCHAR(36) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    detached_at TIMESTAMPTZ(6) NULL,
    detach_reason VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT uq_proxy_group_cluster_name UNIQUE (cluster_id, name_norm),
    CONSTRAINT fk_proxy_group_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id)
);

CREATE INDEX IF NOT EXISTS idx_proxy_group_cluster ON proxy_group (cluster_id, status);

CREATE TABLE IF NOT EXISTS proxy_instance (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    proxy_group_id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INTEGER NOT NULL,
    engine VARCHAR(32) NOT NULL,
    version VARCHAR(64) NOT NULL DEFAULT '',
    management_state VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ(6) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL,
    retired_at TIMESTAMPTZ(6) NULL,
    retire_reason VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT fk_proxy_instance_group FOREIGN KEY (proxy_group_id) REFERENCES proxy_group (id),
    CONSTRAINT fk_proxy_instance_host FOREIGN KEY (host_id) REFERENCES host (id)
);

CREATE INDEX IF NOT EXISTS idx_proxy_instance_group ON proxy_instance (proxy_group_id, management_state);
CREATE INDEX IF NOT EXISTS idx_proxy_instance_host ON proxy_instance (host_id, port, management_state);

CREATE TABLE IF NOT EXISTS binding_history (
    id VARCHAR(36) NOT NULL PRIMARY KEY,
    instance_id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    old_version BIGINT NOT NULL,
    new_version BIGINT NOT NULL,
    action VARCHAR(32) NOT NULL,
    reason VARCHAR(512) NOT NULL DEFAULT '',
    changed_by VARCHAR(36) NOT NULL DEFAULT '',
    observation_json TEXT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT fk_binding_history_instance FOREIGN KEY (instance_id) REFERENCES instance (id)
);

CREATE INDEX IF NOT EXISTS idx_binding_history_instance ON binding_history (instance_id, created_at, id);
