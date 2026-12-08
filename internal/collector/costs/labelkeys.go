package costs

import (
	"context"
	"fmt"
	"time"
)

// LabelKeysQuery selects the pods whose label keys LabelKeys lists.
type LabelKeysQuery struct {
	Tenants    []string
	From, To   time.Time
	Clusters   []string // empty = all
	Namespaces []string // empty = all
	Filter     Filter   // pod-data keys: cluster, namespace, workload, label
}

// LabelKey is one pod label key and the share of the pod run time of the pods that have it.
type LabelKey struct {
	Key       string
	CostShare float64
}

// Thresholds of a key that has a value per pod: it is hidden when it has more than minPerPodKeyPods pods,
// more distinct values than perPodValueRatio times its pods, and more distinct values than workloads.
// The workload rule keeps a key with one value per workload when each workload has one pod.
const (
	minPerPodKeyPods = 10
	perPodValueRatio = 0.9
)

// labelKeysFilter returns the row filter of a label keys query on the pod_usage alias a.
func labelKeysFilter(a string, q LabelKeysQuery, params map[string]any) (string, error) {
	f := rangeFilter(a, q.Tenants, q.Clusters, q.From, q.To, params)
	if len(q.Namespaces) > 0 {
		params["namespaces"] = q.Namespaces
		f += fmt.Sprintf(" AND %s.namespace IN {namespaces:Array(String)}", a)
	}
	sel, err := filterSQL("vf", q.Filter, params, func(name string, g GroupKey) (string, error) {
		return podDataExpr(a, name, g, params)
	})
	if err != nil {
		return "", err
	}
	return f + " AND " + sel, nil
}

// buildLabelKeys returns the statement that lists the pod label keys by run time share, and its parameters.
func buildLabelKeys(db string, q LabelKeysQuery) (string, map[string]any, error) {
	if err := checkRange(q.Tenants, q.From, q.To); err != nil {
		return "", nil, err
	}
	params := map[string]any{}
	keyFilter, err := labelKeysFilter("pu", q, params)
	if err != nil {
		return "", nil, err
	}
	totalFilter, err := labelKeysFilter("t", q, params)
	if err != nil {
		return "", nil, err
	}
	sql := fmt.Sprintf(`SELECT k AS label_key,
	sum(pu.run_seconds) / greatest((SELECT sum(t.run_seconds) FROM %[1]s.pod_usage AS t FINAL WHERE %[2]s), 1) AS share
FROM %[1]s.pod_usage AS pu FINAL
ARRAY JOIN mapKeys(pu.labels) AS k, mapValues(pu.labels) AS v
WHERE %[3]s
GROUP BY k
HAVING NOT (uniqExact(pu.pod_uid) > %[4]d AND uniqExact(v) > %[5]v * uniqExact(pu.pod_uid)
	AND uniqExact(v) > uniqExact(pu.namespace, pu.workload_kind, pu.workload_name))
ORDER BY share DESC, label_key`, db, totalFilter, keyFilter, minPerPodKeyPods, perPodValueRatio)
	return sql, params, nil
}

// LabelKeys returns the pod label keys of the selected pods, sorted by the share of the pod run time
// of the pods that have the key. It leaves out keys with a value on almost every pod and more values than workloads.
func (s *Store) LabelKeys(ctx context.Context, q LabelKeysQuery) ([]LabelKey, error) {
	sql, params, err := buildLabelKeys(s.cfg.Database, q)
	if err != nil {
		return nil, err
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, namedArgs(params)...)
	if err != nil {
		return nil, fmt.Errorf("query label keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []LabelKey{}
	for rows.Next() {
		var k LabelKey
		if err := rows.Scan(&k.Key, &k.CostShare); err != nil {
			return nil, fmt.Errorf("scan label key: %w", err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read label keys: %w", err)
	}
	return out, nil
}
