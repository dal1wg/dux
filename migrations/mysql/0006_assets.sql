-- 0006_assets.sql · MySQL 8.0+
-- Confirmed logical assets, active endpoint claims, proxy groups and binding history.

CREATE TABLE IF NOT EXISTS cluster (
    id VARCHAR(36) NOT NULL,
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
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    detached_at DATETIME(6) NULL,
    detach_reason VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    UNIQUE KEY uq_cluster_project_idc_name (project_id, idc_id, name_norm),
    KEY idx_cluster_scope (project_id, idc_id, status, id),
    CONSTRAINT fk_cluster_idc FOREIGN KEY (idc_id) REFERENCES idc (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS shard (
    id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    shard_index INT NOT NULL,
    slot_start INT NOT NULL DEFAULT -1,
    slot_end INT NOT NULL DEFAULT -1,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_shard_cluster_index (cluster_id, shard_index),
    CONSTRAINT fk_shard_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS instance (
    id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    shard_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INT NOT NULL,
    engine VARCHAR(32) NOT NULL,
    version VARCHAR(64) NOT NULL DEFAULT '',
    role VARCHAR(16) NOT NULL,
    node_id VARCHAR(128) NOT NULL DEFAULT '',
    data_dir VARCHAR(512) NOT NULL DEFAULT '',
    management_state VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    isolation_reason VARCHAR(255) NOT NULL DEFAULT '',
    isolation_observation MEDIUMTEXT NOT NULL,
    isolated_at DATETIME(6) NULL,
    observed_role VARCHAR(16) NOT NULL DEFAULT '',
    observed_version VARCHAR(64) NOT NULL DEFAULT '',
    observed_data_dir VARCHAR(512) NOT NULL DEFAULT '',
    observed_node_id VARCHAR(128) NOT NULL DEFAULT '',
    observed_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    retired_at DATETIME(6) NULL,
    retire_reason VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    KEY idx_instance_cluster (cluster_id, management_state),
    KEY idx_instance_host_port (host_id, port, management_state),
    KEY idx_instance_shard (shard_id),
    CONSTRAINT fk_instance_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id),
    CONSTRAINT fk_instance_shard FOREIGN KEY (shard_id) REFERENCES shard (id),
    CONSTRAINT fk_instance_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS endpoint_binding (
    id VARCHAR(36) NOT NULL,
    owner_kind VARCHAR(16) NOT NULL,
    owner_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INT NOT NULL,
    binding_version BIGINT NOT NULL,
    status VARCHAR(16) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    released_at DATETIME(6) NULL,
    release_reason VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    UNIQUE KEY uq_endpoint_binding_owner (owner_kind, owner_id),
    KEY idx_endpoint_binding_host (host_id, port, status),
    CONSTRAINT fk_endpoint_binding_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS port_claim (
    host_id VARCHAR(36) NOT NULL,
    port INT NOT NULL,
    owner_kind VARCHAR(16) NOT NULL,
    owner_id VARCHAR(36) NOT NULL,
    binding_version BIGINT NOT NULL,
    claimed_at DATETIME(6) NOT NULL,
    PRIMARY KEY (host_id, port),
    KEY idx_port_claim_owner (owner_kind, owner_id),
    CONSTRAINT fk_port_claim_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS slot_range (
    id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    shard_id VARCHAR(36) NOT NULL,
    start_slot INT NOT NULL,
    end_slot INT NOT NULL,
    binding_version BIGINT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_slot_range_cluster (cluster_id, start_slot),
    CONSTRAINT fk_slot_range_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id),
    CONSTRAINT fk_slot_range_shard FOREIGN KEY (shard_id) REFERENCES shard (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS proxy_group (
    id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    name VARCHAR(128) NOT NULL,
    name_norm VARCHAR(128) NOT NULL,
    status VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    created_by VARCHAR(36) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    detached_at DATETIME(6) NULL,
    detach_reason VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    UNIQUE KEY uq_proxy_group_cluster_name (cluster_id, name_norm),
    KEY idx_proxy_group_cluster (cluster_id, status),
    CONSTRAINT fk_proxy_group_cluster FOREIGN KEY (cluster_id) REFERENCES cluster (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS proxy_instance (
    id VARCHAR(36) NOT NULL,
    proxy_group_id VARCHAR(36) NOT NULL,
    project_id VARCHAR(64) NOT NULL DEFAULT '',
    idc_id VARCHAR(36) NOT NULL,
    host_id VARCHAR(36) NOT NULL,
    port INT NOT NULL,
    engine VARCHAR(32) NOT NULL,
    version VARCHAR(64) NOT NULL DEFAULT '',
    management_state VARCHAR(24) NOT NULL,
    binding_version BIGINT NOT NULL DEFAULT 1,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    retired_at DATETIME(6) NULL,
    retire_reason VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    KEY idx_proxy_instance_group (proxy_group_id, management_state),
    KEY idx_proxy_instance_host (host_id, port, management_state),
    CONSTRAINT fk_proxy_instance_group FOREIGN KEY (proxy_group_id) REFERENCES proxy_group (id),
    CONSTRAINT fk_proxy_instance_host FOREIGN KEY (host_id) REFERENCES host (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS binding_history (
    id VARCHAR(36) NOT NULL,
    instance_id VARCHAR(36) NOT NULL,
    cluster_id VARCHAR(36) NOT NULL,
    old_version BIGINT NOT NULL,
    new_version BIGINT NOT NULL,
    action VARCHAR(32) NOT NULL,
    reason VARCHAR(512) NOT NULL DEFAULT '',
    changed_by VARCHAR(36) NOT NULL DEFAULT '',
    observation_json MEDIUMTEXT NOT NULL,
    created_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_binding_history_instance (instance_id, created_at, id),
    CONSTRAINT fk_binding_history_instance FOREIGN KEY (instance_id) REFERENCES instance (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
