package clickhouse

import (
	"fmt"
	"regexp"
	"strings"
)

var identifierRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// validateIdentifier rejects a name that is not safe to put into SQL text.
func validateIdentifier(name string) error {
	if !identifierRe.MatchString(name) {
		return fmt.Errorf("invalid ClickHouse database name %q: use only A-Z, a-z, 0-9 and _", name)
	}
	return nil
}

const createSpotTable = `CREATE TABLE IF NOT EXISTS <db>.ec2_spot_prices (
    region              LowCardinality(String),
    az_id               LowCardinality(String),
    instance_type       LowCardinality(String),
    product_description LowCardinality(String),
    timestamp           DateTime64(3, 'UTC'),
    price_per_hour      Decimal(18, 8),
    fetched_at          DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY toYYYYMM(timestamp)
ORDER BY (region, instance_type, az_id, product_description, timestamp)`

const createOnDemandTable = `CREATE TABLE IF NOT EXISTS <db>.ec2_ondemand_prices (
    region           LowCardinality(String),
    instance_type    LowCardinality(String),
    operating_system LowCardinality(String),
    tenancy          LowCardinality(String),
    publication_id   String,
    effective_from   DateTime64(3, 'UTC'),
    price_per_hour   Decimal(18, 8),
    sku              String,
    fetched_at       DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(fetched_at)
ORDER BY (region, instance_type, operating_system, tenancy, publication_id)`

// schemaStatements returns the CREATE TABLE statements for the database.
func schemaStatements(db string) []string {
	return []string{
		strings.ReplaceAll(createSpotTable, "<db>", db),
		strings.ReplaceAll(createOnDemandTable, "<db>", db),
	}
}
