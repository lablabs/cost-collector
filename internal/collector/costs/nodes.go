package costs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// The group kinds of a node cost key.
const (
	GroupNodePool     = "node_pool"
	GroupInstanceType = "instance_type"
	GroupCapacityType = "capacity_type"
	GroupPriceSource  = "price_source"
	GroupNode         = "node"
	GroupNodeLabel    = "node_label"
)

// KindNode is the row kind of a node cost result.
const KindNode = "node"

// nodePoolLabels are the node labels that name the node pool, in order: Karpenter NodePool, EKS managed node group, Karpenter v0 provisioner.
var nodePoolLabels = []string{"karpenter.sh/nodepool", "eks.amazonaws.com/nodegroup", "karpenter.sh/provisioner-name"}

// NodeCostQuery selects node costs and how to group them.
type NodeCostQuery struct {
	Tenants   []string
	From, To  time.Time     // window_start in [From, To)
	Step      time.Duration // 0 = one total per group
	Aggregate []GroupKey    // cluster, node_pool, instance_type, capacity_type, price_source, node, node_label:<key>
	Clusters  []string      // empty = all
	Filter    Filter        // node clauses only
}

// nodeCostSQL holds the statements of one node cost request and their parameters.
type nodeCostSQL struct {
	main, gaps, until string
	params            map[string]any
}

// isNodeKind reports whether a group kind reads the node (node_cost and node labels), not the pod.
func isNodeKind(kind string) bool {
	switch kind {
	case GroupNodePool, GroupInstanceType, GroupCapacityType, GroupPriceSource, GroupNode, GroupNodeLabel:
		return true
	}
	return false
}

// NodeOnly reports whether an allocation query needs no pod split: it has at least one node key,
// its other keys are cluster, and it has no namespace filter and no pod clause. Its answer is the node cost of each group.
func NodeOnly(q AllocationQuery) bool {
	if len(q.Namespaces) > 0 || len(q.Filter.Pod()) > 0 {
		return false
	}
	node := false
	for _, g := range q.Aggregate {
		switch {
		case isNodeKind(g.Kind):
			node = true
		case g.Kind != GroupCluster:
			return false
		}
	}
	return node
}

// nodeLabelJoin returns the LEFT JOIN of the node labels (alias nu) to the node_cost alias n, with the range filter of the u rows.
func nodeLabelJoin(db, filter string) string {
	return fmt.Sprintf(`
    LEFT JOIN
    (
        SELECT u.tenant_id, u.cluster_id, u.window_start, u.node_uid, u.labels
        FROM %s.node_usage AS u FINAL
        WHERE %s
    ) AS nu
        ON nu.tenant_id = n.tenant_id AND nu.cluster_id = n.cluster_id
        AND nu.window_start = n.window_start AND nu.node_uid = n.node_uid`, db, filter)
}

// nodeGroupExpr returns the Nullable(String) expression of the node cost key i on the node_cost alias n and the node_usage alias nu.
// It reports whether the expression needs the node labels.
func nodeGroupExpr(i int, g GroupKey, params map[string]any) (string, bool, error) {
	return nodeKeyExpr(fmt.Sprintf("gk%d", i), g, params)
}

// nodeKeyExpr returns the Nullable(String) expression of a node key on the aliases n and nu; a label key is the parameter name.
// It reports whether the expression needs the node labels.
func nodeKeyExpr(name string, g GroupKey, params map[string]any) (string, bool, error) {
	if g.Kind == GroupNodeLabel {
		if g.Key == "" {
			return "", false, fmt.Errorf("aggregate %s needs a key", g.Kind)
		}
		params[name] = g.Key
		return fmt.Sprintf("if(mapContains(nu.labels, {%[1]s:String}), nu.labels[{%[1]s:String}], NULL)", name), true, nil
	}
	if g.Key != "" {
		return "", false, fmt.Errorf("aggregate %s takes no key", g.Kind)
	}
	switch g.Kind {
	case GroupCluster:
		return "toNullable(toString(n.cluster_id))", false, nil
	case GroupNodePool:
		var parts []string
		for _, l := range nodePoolLabels {
			parts = append(parts, fmt.Sprintf("mapContains(nu.labels, '%[1]s'), nu.labels['%[1]s']", l))
		}
		return "multiIf(" + strings.Join(parts, ", ") + ", NULL)", true, nil
	case GroupInstanceType:
		return "nullIf(toString(n.instance_type), '')", false, nil
	case GroupCapacityType:
		return "nullIf(toString(n.capacity_type), '')", false, nil
	case GroupPriceSource:
		return "nullIf(toString(n.price_source), '')", false, nil
	case GroupNode:
		return "nullIf(n.node_name, '')", false, nil
	}
	return "", false, fmt.Errorf("unknown aggregate kind %q", g.Kind)
}

// untilSQL returns the statement that reads the end of the last node_cost window and the largest window per cluster.
func untilSQL(db, ncFilter string) string {
	return fmt.Sprintf(`SELECT toString(n.tenant_id), toString(n.cluster_id), max(n.window_end),
       max(dateDiff('second', n.window_start, n.window_end))
FROM %s.node_cost AS n FINAL
WHERE %s
GROUP BY n.tenant_id, n.cluster_id`, db, ncFilter)
}

// readUntil runs the until statement and fills DataUntil and MaxWindow of res.
func readUntil(ctx context.Context, conn driver.Conn, sql string, args []any, res *AllocationResult) error {
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("query data until: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tenant, cluster string
		var end time.Time
		var window int64
		if err := rows.Scan(&tenant, &cluster, &end, &window); err != nil {
			return fmt.Errorf("scan data until: %w", err)
		}
		res.DataUntil[tenant+"/"+cluster] = end.UTC()
		if w := time.Duration(window) * time.Second; w > res.MaxWindow {
			res.MaxWindow = w
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read data until: %w", err)
	}
	return nil
}

// buildNodeCost returns the node cost and data-until statements of q on the database db.
// All input values are query parameters; the SQL text holds only the database name and fixed parts.
func buildNodeCost(db string, q NodeCostQuery) (nodeCostSQL, error) {
	if err := checkRange(q.Tenants, q.From, q.To); err != nil {
		return nodeCostSQL{}, err
	}
	if q.Step < 0 || (q.Step > 0 && q.Step%time.Second != 0) {
		return nodeCostSQL{}, fmt.Errorf("step %s is not a positive number of seconds", q.Step)
	}
	params := map[string]any{}
	ncFilter := rangeFilter("n", q.Tenants, q.Clusters, q.From, q.To, params)

	var groups, names []string
	needLabels := false
	for i, g := range q.Aggregate {
		e, labels, err := nodeGroupExpr(i, g, params)
		if err != nil {
			return nodeCostSQL{}, err
		}
		needLabels = needLabels || labels
		groups = append(groups, fmt.Sprintf(", %s AS g%d", e, i))
		names = append(names, fmt.Sprintf(", g%d", i))
	}

	if len(q.Filter.Pod()) > 0 {
		return nodeCostSQL{}, errors.New("node cost takes only node clauses")
	}
	nodeSel, err := filterSQL("nf", q.Filter, params, func(name string, g GroupKey) (string, error) {
		e, labels, err := nodeKeyExpr(name, g, params)
		needLabels = needLabels || labels
		return e, err
	})
	if err != nil {
		return nodeCostSQL{}, err
	}

	join := ""
	if needLabels {
		join = nodeLabelJoin(db, rangeFilter("u", q.Tenants, q.Clusters, q.From, q.To, params))
	}

	bucket := "toDateTime(0, 'UTC')"
	if q.Step > 0 {
		params["step"] = int64(q.Step / time.Second)
		bucket = "toStartOfInterval(n.window_start, toIntervalSecond({step:UInt32}))"
	}

	main := fmt.Sprintf(`SELECT %[1]s AS bucket, '%[2]s' AS kind, toString(n.tenant_id) AS tenant, toString(n.cluster_id) AS cluster%[3]s,
       sum(toFloat64(n.cost)) AS cost, sum(n.run_seconds) / 3600 AS node_hours
FROM %[4]s.node_cost AS n FINAL%[5]s
WHERE %[6]s AND %[8]s
GROUP BY bucket, tenant, cluster%[7]s`, bucket, KindNode, strings.Join(groups, ""), db, join, ncFilter, strings.Join(names, ""), nodeSel)

	gaps := fmt.Sprintf(`SELECT uniqExact(n.tenant_id, n.cluster_id, n.node_uid)
FROM %s.node_cost AS n FINAL%s
WHERE %s AND %s AND n.price_source = 'unpriced'`, db, join, ncFilter, nodeSel)
	return nodeCostSQL{main: main, gaps: gaps, until: untilSQL(db, ncFilter), params: params}, nil
}

// NodeCost sums the node costs by the aggregate keys. The rows have the kind "node"; PodHours holds the node hours.
func (s *Store) NodeCost(ctx context.Context, q NodeCostQuery) (AllocationResult, error) {
	b, err := buildNodeCost(s.cfg.Database, q)
	if err != nil {
		return AllocationResult{}, err
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return AllocationResult{}, err
	}
	args := namedArgs(b.params)

	res := AllocationResult{DataUntil: map[string]time.Time{}}
	rows, err := conn.Query(ctx, b.main, args...)
	if err != nil {
		return AllocationResult{}, fmt.Errorf("query node cost: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		r := AllocationRow{Groups: make([]*string, len(q.Aggregate))}
		dest := []any{&r.Bucket, &r.Kind, &r.Tenant, &r.Cluster}
		for i := range r.Groups {
			dest = append(dest, &r.Groups[i])
		}
		dest = append(dest, &r.Cost, &r.PodHours)
		if err := rows.Scan(dest...); err != nil {
			return AllocationResult{}, fmt.Errorf("scan node cost row: %w", err)
		}
		if q.Step == 0 {
			r.Bucket = time.Time{}
		} else {
			r.Bucket = r.Bucket.UTC()
		}
		res.Rows = append(res.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return AllocationResult{}, fmt.Errorf("read node cost rows: %w", err)
	}
	var unpriced uint64
	if err := conn.QueryRow(ctx, b.gaps, args...).Scan(&unpriced); err != nil {
		return AllocationResult{}, fmt.Errorf("query node cost gaps: %w", err)
	}
	res.Gaps.UnpricedNodes = int64(unpriced)
	if err := readUntil(ctx, conn, b.until, args, &res); err != nil {
		return AllocationResult{}, err
	}
	return res, nil
}

// buildClusterNames returns the statement that reads the newest non-empty cluster name of each cluster of the tenants.
func buildClusterNames(db string, tenants []string) (string, map[string]any, error) {
	if len(tenants) == 0 {
		return "", nil, errors.New("no tenant")
	}
	sql := fmt.Sprintf(`SELECT toString(tenant_id), toString(cluster_id), argMax(cluster_name, received_at)
FROM %s.report_log
WHERE tenant_id IN {tenants:Array(String)} AND cluster_name != ''
GROUP BY tenant_id, cluster_id`, db)
	return sql, map[string]any{"tenants": tenants}, nil
}

// ClusterNames returns the newest cluster name that the agents sent, by tenant + "/" + cluster ID.
// A cluster whose agent sends no name is not in the map.
func (s *Store) ClusterNames(ctx context.Context, tenants []string) (map[string]string, error) {
	sql, params, err := buildClusterNames(s.cfg.Database, tenants)
	if err != nil {
		return nil, err
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, namedArgs(params)...)
	if err != nil {
		return nil, fmt.Errorf("query cluster names: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var tenant, cluster, name string
		if err := rows.Scan(&tenant, &cluster, &name); err != nil {
			return nil, fmt.Errorf("scan cluster name: %w", err)
		}
		out[tenant+"/"+cluster] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster names: %w", err)
	}
	return out, nil
}
