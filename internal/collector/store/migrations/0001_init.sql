-- The first schema: the four tables of the windowed reports.
-- ClickHouse has no transactional DDL, so goose runs each statement on its own.
-- IF NOT EXISTS makes a repeated run safe when a run stops half way.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS pod_usage
(
    tenant_id     LowCardinality(String),
    cluster_id    LowCardinality(String),
    window_start  DateTime('UTC'),
    window_end    DateTime('UTC'),
    pod_uid       String,
    namespace     LowCardinality(String),
    pod_name      String,
    workload_kind LowCardinality(String),
    workload_name String,
    node_name     String,
    node_uid      String,
    labels        Map(LowCardinality(String), String),
    requests      Map(LowCardinality(String), Int64),
    limits        Map(LowCardinality(String), Int64),
    qos_class     LowCardinality(String),
    scheduled_at  DateTime('UTC'),
    ended_at      Nullable(DateTime('UTC')),
    end_reason    LowCardinality(String),
    run_seconds   UInt32,
    computed_at   DateTime64(3, 'UTC'),
    agent_version LowCardinality(String),
    inserted_at   DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, pod_uid)
SETTINGS non_replicated_deduplication_window = 10000;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS node_usage
(
    tenant_id     LowCardinality(String),
    cluster_id    LowCardinality(String),
    window_start  DateTime('UTC'),
    window_end    DateTime('UTC'),
    node_uid      String,
    node_name     String,
    provider_id   String,
    instance_id   String,
    region        LowCardinality(String),
    zone          LowCardinality(String),
    instance_type LowCardinality(String),
    capacity_type LowCardinality(String),
    labels        Map(LowCardinality(String), String),
    capacity      Map(LowCardinality(String), Int64),
    allocatable   Map(LowCardinality(String), Int64),
    created_at    DateTime('UTC'),
    ended_at      Nullable(DateTime('UTC')),
    run_seconds   UInt32,
    computed_at   DateTime64(3, 'UTC'),
    agent_version LowCardinality(String),
    inserted_at   DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, node_uid)
SETTINGS non_replicated_deduplication_window = 10000;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS namespace_info
(
    tenant_id     LowCardinality(String),
    cluster_id    LowCardinality(String),
    window_start  DateTime('UTC'),
    namespace_uid String,
    namespace     LowCardinality(String),
    labels        Map(LowCardinality(String), String),
    computed_at   DateTime64(3, 'UTC'),
    inserted_at   DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, namespace)
SETTINGS non_replicated_deduplication_window = 10000;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS report_log
(
    tenant_id     LowCardinality(String),
    cluster_id    LowCardinality(String),
    cluster_name  String,
    report_id     String,
    transport     LowCardinality(String),
    window_start  DateTime('UTC'),
    window_end    DateTime('UTC'),
    observed_from DateTime64(3, 'UTC'),
    observed_to   DateTime64(3, 'UTC'),
    computed_at   DateTime64(3, 'UTC'),
    chunk_index   UInt16,
    chunk_count   UInt16,
    agent_session String,
    agent_version LowCardinality(String),
    pods          UInt32,
    nodes         UInt32,
    namespaces    UInt32,
    received_at   DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(received_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, computed_at, chunk_index)
SETTINGS non_replicated_deduplication_window = 10000;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS report_log;
DROP TABLE IF EXISTS namespace_info;
DROP TABLE IF EXISTS node_usage;
DROP TABLE IF EXISTS pod_usage;
