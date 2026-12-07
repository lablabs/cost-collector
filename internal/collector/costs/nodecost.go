package costs

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// ModelVersion is the version of the cost model in node_cost.model_version.
const ModelVersion = "v1"

// zoneIDLabel is the node label with the AZ ID. The AZ ID is the same in all AWS accounts.
const zoneIDLabel = "topology.k8s.aws/zone-id"

// nodeCostQuery writes one node_cost row for each node_usage row with from <= window_start < to.
// %[1]s is the database. A spot price counts only for a spot node with the AZ ID label. The rules are in "Step 1. Node price per window" of the spec:
//   - spot node: the last Linux/UNIX spot price of the AZ ID at or before window_start;
//   - otherwise, or with no spot price: the last Linux, Shared on-demand price at or before window_start,
//     or the earliest stored publication when window_start is before it;
//   - no price: unpriced with price 0.
const nodeCostQuery = `
INSERT INTO %[1]s.node_cost
    (tenant_id, cluster_id, window_start, window_end, node_uid, node_name, region, az_id,
     instance_type, capacity_type, price_source, price_per_hour, run_seconds, cost, model_version, computed_at)
SELECT
    nu.tenant_id, nu.cluster_id, nu.window_start, nu.window_end, nu.node_uid, nu.node_name,
    nu.region, nu.az_id, nu.instance_type, nu.capacity_type,
    multiIf(
        (nu.capacity_type = 'spot' AND nu.az_id != '' AND sp.spot_price IS NOT NULL) AS spot_found, 'spot',
        od.od_price IS NOT NULL OR fp.first_price IS NOT NULL, if(nu.capacity_type = 'spot', 'ondemand_fallback', 'ondemand'),
        'unpriced') AS source,
    toDecimal64(multiIf(
        spot_found, sp.spot_price,
        od.od_price IS NOT NULL, od.od_price,
        fp.first_price IS NOT NULL, fp.first_price,
        toDecimal64(0, 8)), 8) AS price,
    nu.run_seconds,
    toDecimal64(price * nu.run_seconds / 3600, 8),
    @model_version,
    @computed_at
FROM
(
    SELECT tenant_id, cluster_id, window_start, window_end, node_uid, node_name, region,
           labels[@zone_label] AS az_id, instance_type, capacity_type, run_seconds
    FROM %[1]s.node_usage FINAL
    WHERE window_start >= @from AND window_start < @to
) AS nu
ASOF LEFT JOIN
(
    SELECT region, az_id, instance_type, toDateTime(timestamp, 'UTC') AS ts, price_per_hour AS spot_price
    FROM %[1]s.ec2_spot_prices FINAL
    WHERE product_description = 'Linux/UNIX'
) AS sp
    ON nu.region = sp.region AND nu.az_id = sp.az_id AND nu.instance_type = sp.instance_type AND nu.window_start >= sp.ts
ASOF LEFT JOIN
(
    SELECT region, instance_type, toDateTime(effective_from, 'UTC') AS ef, price_per_hour AS od_price
    FROM %[1]s.ec2_ondemand_prices FINAL
    WHERE operating_system = 'Linux' AND tenancy = 'Shared'
) AS od
    ON nu.region = od.region AND nu.instance_type = od.instance_type AND nu.window_start >= od.ef
LEFT JOIN
(
    SELECT region, instance_type, argMin(price_per_hour, effective_from) AS first_price
    FROM %[1]s.ec2_ondemand_prices FINAL
    WHERE operating_system = 'Linux' AND tenancy = 'Shared'
    GROUP BY region, instance_type
) AS fp
    ON nu.region = fp.region AND nu.instance_type = fp.instance_type
SETTINGS join_use_nulls = 1`

// ComputeNodeCost writes the node_cost rows of all node_usage rows with from <= window_start < to.
// It returns the number of rows that it wrote. A new run replaces older rows of the same node and window
// when computedAt is later.
func (s *Store) ComputeNodeCost(ctx context.Context, from, to time.Time, computedAt time.Time) (int64, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return 0, err
	}
	err = conn.Exec(ctx, fmt.Sprintf(nodeCostQuery, s.cfg.Database),
		clickhouse.DateNamed("from", from.UTC(), clickhouse.Seconds),
		clickhouse.DateNamed("to", to.UTC(), clickhouse.Seconds),
		clickhouse.DateNamed("computed_at", computedAt.UTC(), clickhouse.MilliSeconds),
		clickhouse.Named("model_version", ModelVersion),
		clickhouse.Named("zone_label", zoneIDLabel),
	)
	if err != nil {
		return 0, fmt.Errorf("compute node cost: %w", err)
	}
	var n uint64
	q := fmt.Sprintf(`SELECT count() FROM %s.node_cost
		WHERE window_start >= @from AND window_start < @to AND computed_at = @computed_at`, s.cfg.Database)
	if err := conn.QueryRow(ctx, q,
		clickhouse.DateNamed("from", from.UTC(), clickhouse.Seconds),
		clickhouse.DateNamed("to", to.UTC(), clickhouse.Seconds),
		clickhouse.DateNamed("computed_at", computedAt.UTC(), clickhouse.MilliSeconds),
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("count node cost rows: %w", err)
	}
	return int64(n), nil
}

// LastComputedAt returns max(computed_at) of node_cost. It returns false when the table is empty.
func (s *Store) LastComputedAt(ctx context.Context) (time.Time, bool, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	var ts time.Time
	var n uint64
	q := fmt.Sprintf("SELECT max(computed_at), count() FROM %s.node_cost", s.cfg.Database)
	if err := conn.QueryRow(ctx, q).Scan(&ts, &n); err != nil {
		return time.Time{}, false, fmt.Errorf("query last node cost run: %w", err)
	}
	if n == 0 {
		return time.Time{}, false, nil
	}
	return ts, true, nil
}

// EarliestComputed returns min(window_start) of node_cost. It returns false when the table is empty.
func (s *Store) EarliestComputed(ctx context.Context) (time.Time, bool, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	var ts time.Time
	var n uint64
	q := fmt.Sprintf("SELECT min(window_start), count() FROM %s.node_cost", s.cfg.Database)
	if err := conn.QueryRow(ctx, q).Scan(&ts, &n); err != nil {
		return time.Time{}, false, fmt.Errorf("query earliest node cost: %w", err)
	}
	if n == 0 {
		return time.Time{}, false, nil
	}
	return ts, true, nil
}

// EarliestUsage returns min(window_start) of node_usage. It returns false when the table is empty.
func (s *Store) EarliestUsage(ctx context.Context) (time.Time, bool, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	var ts time.Time
	var n uint64
	q := fmt.Sprintf("SELECT min(window_start), count() FROM %s.node_usage", s.cfg.Database)
	if err := conn.QueryRow(ctx, q).Scan(&ts, &n); err != nil {
		return time.Time{}, false, fmt.Errorf("query earliest node usage: %w", err)
	}
	if n == 0 {
		return time.Time{}, false, nil
	}
	return ts, true, nil
}

// WindowsReceivedSince returns min(window_start) and max(window_end) of the report_log rows with received_at > since.
// It returns false when no row was received after since.
func (s *Store) WindowsReceivedSince(ctx context.Context, since time.Time) (from, to time.Time, ok bool, err error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	var n uint64
	q := fmt.Sprintf(`SELECT min(window_start), max(window_end), count() FROM %s.report_log
		WHERE received_at > @since`, s.cfg.Database)
	if err := conn.QueryRow(ctx, q,
		clickhouse.DateNamed("since", since.UTC(), clickhouse.MilliSeconds),
	).Scan(&from, &to, &n); err != nil {
		return time.Time{}, time.Time{}, false, fmt.Errorf("query windows received since %s: %w", since, err)
	}
	if n == 0 {
		return time.Time{}, time.Time{}, false, nil
	}
	return from, to, true, nil
}
