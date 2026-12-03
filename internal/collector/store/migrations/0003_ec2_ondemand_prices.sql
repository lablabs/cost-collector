-- The on-demand list prices of the EC2 price jobs (internal/collector/pricing), one row per publication.
-- The price jobs own the rows. The serve user needs only INSERT and SELECT.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS ec2_ondemand_prices
(
    region           LowCardinality(String),
    instance_type    LowCardinality(String),
    operating_system LowCardinality(String),
    tenancy          LowCardinality(String),
    publication_id   String,
    effective_from   DateTime64(3, 'UTC'),
    price_per_hour   Decimal(18, 8),
    sku              String,
    fetched_at       DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(fetched_at)
ORDER BY (region, instance_type, operating_system, tenancy, publication_id);
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS ec2_ondemand_prices;
