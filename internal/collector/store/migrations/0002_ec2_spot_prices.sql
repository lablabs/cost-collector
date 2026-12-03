-- The spot prices of the EC2 price jobs (internal/collector/pricing), one row per AZ ID and time.
-- The price jobs own the rows. The serve user needs only INSERT and SELECT.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS ec2_spot_prices
(
    region              LowCardinality(String),
    az_id               LowCardinality(String),
    instance_type       LowCardinality(String),
    product_description LowCardinality(String),
    timestamp           DateTime64(3, 'UTC'),
    price_per_hour      Decimal(18, 8),
    fetched_at          DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY toYYYYMM(timestamp)
ORDER BY (region, instance_type, az_id, product_description, timestamp);
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS ec2_spot_prices;
