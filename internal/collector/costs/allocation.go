package costs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// The group kinds of an aggregate key.
const (
	GroupCluster        = "cluster"
	GroupNamespace      = "namespace"
	GroupWorkload       = "workload"
	GroupLabel          = "label"
	GroupNamespaceLabel = "namespace_label"
)

// The row kinds of an allocation result.
const (
	KindAllocation  = "allocation"
	KindUnallocated = "unallocated"
)

// GroupKey is one aggregate key: Kind is a pod kind (cluster, namespace, workload, label, namespace_label) or a node kind (see isNodeKind); Key is the label key.
type GroupKey struct{ Kind, Key string }

// DaemonSetRule says which DaemonSet pods the split leaves out.
type DaemonSetRule struct {
	All        bool     // leave out every DaemonSet pod
	Namespaces []string // when All is false: leave out DaemonSets in these namespaces; empty = count all
}

// AllocationQuery selects the node costs to split and how to group them.
type AllocationQuery struct {
	Tenants           []string
	From, To          time.Time     // window_start in [From, To)
	Step              time.Duration // 0 = one total per group
	Aggregate         []GroupKey
	Clusters          []string // empty = all
	Namespaces        []string // empty = all; filter after the split
	ExcludeDaemonSets DaemonSetRule
	Filter            Filter // pod clauses filter after the split, node clauses before it
}

// AllocationRow is the cost of one group in one bucket.
type AllocationRow struct {
	Bucket   time.Time // zero when Step is 0
	Kind     string    // allocation | unallocated | node
	Tenant   string
	Cluster  string
	Groups   []*string // one value per Aggregate key; nil = null
	Cost     float64
	PodHours float64 // node hours for the kind node
}

// Gaps counts the data that the split cannot charge.
type Gaps struct{ UnpricedNodes, PodsWithoutNode int64 }

// AllocationResult is the result of Allocation.
type AllocationResult struct {
	Rows      []AllocationRow
	Gaps      Gaps
	DataUntil map[string]time.Time // key: tenant + "/" + cluster; end of the last node_cost window
	MaxWindow time.Duration        // largest window_end - window_start of node_cost in range
}

// ValuesQuery selects the values of one group field.
type ValuesQuery struct {
	Tenants  []string
	From, To time.Time
	Field    GroupKey // Kind "label" with empty Key lists label keys
	Clusters []string
	Filter   Filter // pod-data keys; on namespace_label fields only cluster and namespace
}

// allocationSQL holds the statements of one allocation request and their parameters.
type allocationSQL struct {
	main, gaps, until string
	params            map[string]any
}

// ceilSecond rounds t up to a full second. window_start has no fraction, so the range filter does not change.
func ceilSecond(t time.Time) time.Time {
	t = t.UTC()
	if r := t.Truncate(time.Second); !r.Equal(t) {
		return r.Add(time.Second)
	}
	return t
}

// checkRange checks the tenants and the time range of a query.
func checkRange(tenants []string, from, to time.Time) error {
	if len(tenants) == 0 {
		return errors.New("no tenant")
	}
	if !from.Before(to) {
		return fmt.Errorf("from %s is not before to %s", from, to)
	}
	return nil
}

// rangeFilter returns the tenant, range and cluster filter on the columns of alias a, and adds its parameters.
func rangeFilter(a string, tenants, clusters []string, from, to time.Time, params map[string]any) string {
	params["tenants"] = tenants
	params["from"] = ceilSecond(from)
	params["to"] = ceilSecond(to)
	f := fmt.Sprintf("%[1]s.tenant_id IN {tenants:Array(String)} AND %[1]s.window_start >= {from:DateTime} AND %[1]s.window_start < {to:DateTime}", a)
	if len(clusters) > 0 {
		params["clusters"] = clusters
		f += fmt.Sprintf(" AND %s.cluster_id IN {clusters:Array(String)}", a)
	}
	return f
}

// groupExpr returns the Nullable(String) expression of the aggregate key i on the pod_usage alias pu and the namespace_info alias ns.
func groupExpr(i int, g GroupKey, params map[string]any) (string, error) {
	return podKeyExpr(fmt.Sprintf("gk%d", i), g, params)
}

// podKeyExpr returns the Nullable(String) expression of a pod key on the aliases pu and ns; a label key is the parameter name.
func podKeyExpr(name string, g GroupKey, params map[string]any) (string, error) {
	needKey := g.Kind == GroupLabel || g.Kind == GroupNamespaceLabel
	switch {
	case g.Kind != GroupCluster && g.Kind != GroupNamespace && g.Kind != GroupWorkload && !needKey:
		return "", fmt.Errorf("unknown aggregate kind %q", g.Kind)
	case needKey && g.Key == "":
		return "", fmt.Errorf("aggregate %s needs a key", g.Kind)
	case !needKey && g.Key != "":
		return "", fmt.Errorf("aggregate %s takes no key", g.Kind)
	}
	key := fmt.Sprintf("{%s:String}", name)
	switch g.Kind {
	case GroupCluster:
		return "toNullable(toString(pu.cluster_id))", nil
	case GroupNamespace:
		return "toNullable(toString(pu.namespace))", nil
	case GroupWorkload:
		return "toNullable(concat(pu.workload_kind, '/', pu.workload_name))", nil
	case GroupLabel:
		params[name] = g.Key
		return fmt.Sprintf("if(mapContains(pu.labels, %[1]s), pu.labels[%[1]s], NULL)", key), nil
	default:
		params[name] = g.Key
		return fmt.Sprintf("if(mapContains(ns.labels, %[1]s), ns.labels[%[1]s], NULL)", key), nil
	}
}

// countedExpr returns the expression that is true for the pods that the split counts.
func countedExpr(r DaemonSetRule, params map[string]any) string {
	switch {
	case r.All:
		return "NOT (pu.workload_kind = 'DaemonSet')"
	case len(r.Namespaces) > 0:
		params["ds_namespaces"] = r.Namespaces
		return "NOT (pu.workload_kind = 'DaemonSet' AND pu.namespace IN {ds_namespaces:Array(String)})"
	default:
		return "true"
	}
}

// buildAllocation returns the allocation, gaps and data-until statements of q on the database db.
// All input values are query parameters; the SQL text holds only the database name and fixed parts.
// The split rules are in "Step 2. Split by pod run time" of the spec.
func buildAllocation(db string, q AllocationQuery) (allocationSQL, error) {
	if err := checkRange(q.Tenants, q.From, q.To); err != nil {
		return allocationSQL{}, err
	}
	if q.Step < 0 || (q.Step > 0 && q.Step%time.Second != 0) {
		return allocationSQL{}, fmt.Errorf("step %s is not a positive number of seconds", q.Step)
	}
	params := map[string]any{}
	podFilter := rangeFilter("pu", q.Tenants, q.Clusters, q.From, q.To, params)
	ncFilter := rangeFilter("n", q.Tenants, q.Clusters, q.From, q.To, params)
	nsFilter := rangeFilter("i", q.Tenants, q.Clusters, q.From, q.To, params)

	var podGroups, outGroups, unallocGroups, unallocNodeGroups, ncGroups []string
	needNS, needNodeLabels := false, false
	for i, g := range q.Aggregate {
		if isNodeKind(g.Kind) {
			// A node key is a column of nc: the pod rows and the unallocated rows read it from their node.
			e, labels, err := nodeGroupExpr(i, g, params)
			if err != nil {
				return allocationSQL{}, err
			}
			needNodeLabels = needNodeLabels || labels
			ncGroups = append(ncGroups, fmt.Sprintf("%s AS ng%d", e, i))
			outGroups = append(outGroups, fmt.Sprintf("nc.ng%d", i))
			unallocGroups = append(unallocGroups, fmt.Sprintf("nc.ng%d", i))
			unallocNodeGroups = append(unallocNodeGroups, fmt.Sprintf("nc.ng%d", i))
			continue
		}
		e, err := groupExpr(i, g, params)
		if err != nil {
			return allocationSQL{}, err
		}
		needNS = needNS || g.Kind == GroupNamespaceLabel
		podGroups = append(podGroups, fmt.Sprintf("%s AS g%d", e, i))
		outGroups = append(outGroups, fmt.Sprintf("p.g%d", i))
		if g.Kind == GroupCluster {
			unallocGroups = append(unallocGroups, "toNullable(toString(nc.cluster_id))")
		} else {
			unallocGroups = append(unallocGroups, "CAST(NULL AS Nullable(String))")
		}
	}

	podSel, err := filterSQL("pf", q.Filter.Pod(), params, func(name string, g GroupKey) (string, error) {
		return podKeyExpr(name, g, params)
	})
	if err != nil {
		return allocationSQL{}, err
	}
	needNS = needNS || q.Filter.Has(GroupNamespaceLabel)
	nodeSel, err := filterSQL("nf", q.Filter.Node(), params, func(name string, g GroupKey) (string, error) {
		e, labels, err := nodeKeyExpr(name, g, params)
		needNodeLabels = needNodeLabels || labels
		return e, err
	})
	if err != nil {
		return allocationSQL{}, err
	}

	ncJoin := ""
	if needNodeLabels {
		ncJoin = nodeLabelJoin(db, rangeFilter("u", q.Tenants, q.Clusters, q.From, q.To, params))
	}

	nsJoin := ""
	if needNS {
		nsJoin = fmt.Sprintf(`
    LEFT JOIN
    (
        SELECT i.tenant_id, i.cluster_id, i.window_start, i.namespace, i.labels
        FROM %s.namespace_info AS i FINAL
        WHERE %s
    ) AS ns
        ON ns.tenant_id = pu.tenant_id AND ns.cluster_id = pu.cluster_id
        AND ns.window_start = pu.window_start AND ns.namespace = pu.namespace`, db, nsFilter)
	}

	bucket := func(col string) string { return "toDateTime(0, 'UTC')" }
	if q.Step > 0 {
		params["step"] = int64(q.Step / time.Second)
		bucket = func(col string) string {
			return fmt.Sprintf("toStartOfInterval(%s, toIntervalSecond({step:UInt32}))", col)
		}
	}

	// podWhere selects the pods of the answer: the pod clauses and the namespace filter, after the split.
	podWhere := "p.psel"
	if len(q.Namespaces) > 0 {
		params["namespaces"] = q.Namespaces
		podWhere += " AND p.namespace IN {namespaces:Array(String)}"
	}

	join := func(a, b string) string {
		return fmt.Sprintf("%[1]s.tenant_id = %[2]s.tenant_id AND %[1]s.cluster_id = %[2]s.cluster_id AND %[1]s.window_start = %[2]s.window_start AND %[1]s.node_uid = %[2]s.node_uid", a, b)
	}
	sep := func(list []string) string {
		if len(list) == 0 {
			return ""
		}
		return ", " + strings.Join(list, ", ")
	}

	ctes := fmt.Sprintf(`WITH
p AS
(
    SELECT pu.tenant_id AS tenant_id, pu.cluster_id AS cluster_id, pu.window_start AS window_start,
           pu.node_uid AS node_uid, pu.pod_uid AS pod_uid, pu.namespace AS namespace, pu.run_seconds AS run_seconds,
           %[2]s AS counted, %[9]s AS psel%[3]s
    FROM %[1]s.pod_usage AS pu FINAL%[4]s
    WHERE %[5]s
),
w AS
(
    SELECT tenant_id, cluster_id, window_start, node_uid, sumIf(run_seconds, counted) AS total
    FROM p
    GROUP BY tenant_id, cluster_id, window_start, node_uid
),
nc AS
(
    SELECT n.tenant_id AS tenant_id, n.cluster_id AS cluster_id, n.window_start AS window_start,
           n.window_end AS window_end, n.node_uid AS node_uid, n.price_source AS price_source, toFloat64(n.cost) AS cost, %[10]s AS nsel%[7]s
    FROM %[1]s.node_cost AS n FINAL%[8]s
    WHERE %[6]s
)
`, db, countedExpr(q.ExcludeDaemonSets, params), sep(podGroups), nsJoin, podFilter, ncFilter, sep(ncGroups), ncJoin, podSel, nodeSel)

	groupBy := "bucket, tenant, cluster" + sep(outGroups)
	main := ctes + fmt.Sprintf(`SELECT %[1]s AS bucket, '%[2]s' AS kind, toString(p.tenant_id) AS tenant, toString(p.cluster_id) AS cluster%[3]s,
       sum(if(p.counted AND w.total > 0, nc.cost * p.run_seconds / w.total, 0)) AS cost,
       sum(p.run_seconds) / 3600 AS pod_hours
FROM p
INNER JOIN w ON %[4]s
INNER JOIN nc ON %[5]s
WHERE %[6]s AND nc.nsel
GROUP BY %[7]s`, bucket("p.window_start"), KindAllocation, sep(outGroups), join("p", "w"), join("p", "nc"), podWhere, groupBy)
	// The unallocated cost belongs to no pod: the answer has it only when no pod is filtered out.
	if len(q.Namespaces) == 0 && len(q.Filter.Pod()) == 0 {
		main += fmt.Sprintf(`
UNION ALL
SELECT %[1]s AS bucket, '%[2]s' AS kind, toString(nc.tenant_id) AS tenant, toString(nc.cluster_id) AS cluster%[3]s,
       sum(nc.cost) AS cost, toFloat64(0) AS pod_hours
FROM nc
LEFT JOIN w ON %[4]s
WHERE nc.nsel AND ifNull(w.total, 0) = 0
GROUP BY bucket, tenant, cluster%[5]s`, bucket("nc.window_start"), KindUnallocated, sep(unallocGroups), join("nc", "w"), sep(unallocNodeGroups))
	}

	gaps := ctes + fmt.Sprintf(`SELECT
    (SELECT uniqExact(tenant_id, cluster_id, node_uid) FROM nc WHERE price_source = 'unpriced' AND nsel),
    (SELECT uniqExact(p.tenant_id, p.cluster_id, p.pod_uid) FROM p LEFT ANTI JOIN nc ON %s
     WHERE p.node_uid != '' AND %s)`, join("p", "nc"), podWhere)

	return allocationSQL{main: main, gaps: gaps, until: untilSQL(db, ncFilter), params: params}, nil
}

// namedArgs converts the parameters to named query arguments.
func namedArgs(params map[string]any) []any {
	args := make([]any, 0, len(params))
	for k, v := range params {
		args = append(args, clickhouse.Named(k, v))
	}
	return args
}

// Allocation splits the node costs between the pods and sums them by the aggregate keys.
// The rules are in "Step 2. Split by pod run time" and "Step 3. Group and sum" of the spec.
// A query with only node keys (NodeOnly) reads the node cost directly: its rows have the kind "node".
func (s *Store) Allocation(ctx context.Context, q AllocationQuery) (AllocationResult, error) {
	if NodeOnly(q) {
		return s.NodeCost(ctx, NodeCostQuery{Tenants: q.Tenants, From: q.From, To: q.To, Step: q.Step, Aggregate: q.Aggregate, Clusters: q.Clusters, Filter: q.Filter.Node()})
	}
	b, err := buildAllocation(s.cfg.Database, q)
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
		return AllocationResult{}, fmt.Errorf("query allocation: %w", err)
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
			return AllocationResult{}, fmt.Errorf("scan allocation row: %w", err)
		}
		if q.Step == 0 {
			r.Bucket = time.Time{}
		} else {
			r.Bucket = r.Bucket.UTC()
		}
		res.Rows = append(res.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return AllocationResult{}, fmt.Errorf("read allocation rows: %w", err)
	}

	var unpriced, withoutNode uint64
	if err := conn.QueryRow(ctx, b.gaps, args...).Scan(&unpriced, &withoutNode); err != nil {
		return AllocationResult{}, fmt.Errorf("query allocation gaps: %w", err)
	}
	res.Gaps = Gaps{UnpricedNodes: int64(unpriced), PodsWithoutNode: int64(withoutNode)}

	if err := readUntil(ctx, conn, b.until, args, &res); err != nil {
		return AllocationResult{}, err
	}
	return res, nil
}

// buildValues returns the statement that lists the distinct non-empty values of q.Field, and its parameters.
func buildValues(db string, q ValuesQuery) (string, map[string]any, error) {
	if err := checkRange(q.Tenants, q.From, q.To); err != nil {
		return "", nil, err
	}
	params := map[string]any{}
	table, alias := "pod_usage", "pu"
	var expr string
	switch q.Field.Kind {
	case GroupCluster:
		expr = "toString(pu.cluster_id)"
	case GroupNamespace:
		expr = "toString(pu.namespace)"
	case GroupWorkload:
		expr = "concat(pu.workload_kind, '/', pu.workload_name)"
	case GroupLabel, GroupNamespaceLabel:
		if q.Field.Kind == GroupNamespaceLabel {
			table, alias = "namespace_info", "i"
		}
		if q.Field.Key == "" {
			expr = fmt.Sprintf("arrayJoin(mapKeys(%s.labels))", alias)
		} else {
			params["key"] = q.Field.Key
			expr = fmt.Sprintf("%s.labels[{key:String}]", alias)
		}
	default:
		return "", nil, fmt.Errorf("unknown field kind %q", q.Field.Kind)
	}
	filter := rangeFilter(alias, q.Tenants, q.Clusters, q.From, q.To, params)
	sel, err := filterSQL("vf", q.Filter, params, func(name string, g GroupKey) (string, error) {
		if table == "namespace_info" {
			return namespaceInfoExpr(g)
		}
		return podDataExpr(alias, name, g, params)
	})
	if err != nil {
		return "", nil, err
	}
	sql := fmt.Sprintf(`SELECT DISTINCT toString(%s) AS v
FROM %s.%s AS %s FINAL
WHERE %s AND %s AND v != ''
ORDER BY v`, expr, db, table, alias, filter, sel)
	return sql, params, nil
}

// Values returns the sorted distinct non-empty values of one group field in the range.
// A label field with no key returns the label keys.
func (s *Store) Values(ctx context.Context, q ValuesQuery) ([]string, error) {
	sql, params, err := buildValues(s.cfg.Database, q)
	if err != nil {
		return nil, err
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, namedArgs(params)...)
	if err != nil {
		return nil, fmt.Errorf("query values: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan value: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read values: %w", err)
	}
	return out, nil
}
