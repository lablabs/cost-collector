-- The cost of each node and report window (internal/collector/costs), one row per node and window.
-- The node cost job owns the rows. The serve user needs SELECT, and INSERT for the job.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS node_cost
(
    tenant_id      LowCardinality(String),
    cluster_id     LowCardinality(String),
    window_start   DateTime('UTC'),
    window_end     DateTime('UTC'),
    node_uid       String,
    node_name      String,
    region         LowCardinality(String),
    az_id          LowCardinality(String),
    instance_type  LowCardinality(String),
    capacity_type  LowCardinality(String),
    price_source   LowCardinality(String),
    price_per_hour Decimal(18, 8),
    run_seconds    UInt32,
    cost           Decimal(18, 8),
    model_version  LowCardinality(String),
    computed_at    DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, node_uid);
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS node_cost;
