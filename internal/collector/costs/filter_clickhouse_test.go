//go:build clickhouse

package costs

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// eq returns a FilterEq clause.
func eq(kind, key string, values ...string) FilterClause {
	return FilterClause{Key: GroupKey{Kind: kind, Key: key}, Op: FilterEq, Values: values}
}

// ne returns a FilterNe clause.
func ne(kind, key string, values ...string) FilterClause {
	return FilterClause{Key: GroupKey{Kind: kind, Key: key}, Op: FilterNe, Values: values}
}

// seedEmptyNode inserts node z ($0.30 in the first window, no pods); pool "" inserts no node_usage row, so z has no pool.
func seedEmptyNode(t *testing.T, db, pool string) {
	t.Helper()
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "z", "ondemand", 0.30})
	if pool == "" {
		return
	}
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_usage (tenant_id, cluster_id, window_start, window_end, node_uid, node_name, labels, run_seconds, computed_at)
		VALUES ('t1', 'c1', '%s', '%s', 'z', 'name-z', %s, 900, '%s')`,
		db, chTime(exStart), chTime(exStart.Add(15*time.Minute)), chMap(map[string]string{"karpenter.sh/nodepool": pool}), chTime(exStart)))
}

func TestAllocationPodFilterAfterSplit(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedEmptyNode(t, db, "big")
	res := allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{eq(GroupLabel, "app", "A")} })
	// A keeps its share of node x ($0.50) and node y ($0.20), the same as without the filter.
	wantCosts(t, res, map[string]float64{"A": 0.70})
	if u, n := unallocated(res); n != 0 {
		t.Fatalf("unallocated %v in %d rows, want no row", u, n)
	}
}

func TestAllocationNodeFilterBeforeSplit(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db)
	seedEmptyNode(t, db, "big")
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "e", "ondemand", 0.20}) // empty node without a pool
	res := allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{eq(GroupNodePool, "", "big")} })
	// Only node x ($1.00, split between a1 and b-x) and the empty node z ($0.30) of the pool big.
	wantCosts(t, res, map[string]float64{"A": 0.50, "B": 0.50})
	if u, n := unallocated(res); n != 1 || !near(u, 0.30) {
		t.Fatalf("unallocated %v in %d rows, want 0.30 in 1", u, n)
	}
	if !near(totalCost(res), 1.30) {
		t.Fatalf("total %v, want the cost of the pool big 1.30", totalCost(res))
	}
}

func TestAllocationNodeFilterKeepsGaps(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db)
	res := allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{eq(GroupNodePool, "", "big")} })
	if res.Gaps.PodsWithoutNode != 0 {
		t.Fatalf("pods without node = %d, want 0: the pods of node y have a node", res.Gaps.PodsWithoutNode)
	}
}

func TestAllocationPodFilterNodeAggregate(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db)
	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{{Kind: GroupNodePool}}
		q.Filter = Filter{eq(GroupLabel, "app", "A")}
	})
	for _, r := range res.Rows {
		if r.Kind != KindAllocation {
			t.Fatalf("row kind %q, want %q", r.Kind, KindAllocation)
		}
	}
	wantCosts(t, res, map[string]float64{"big": 0.50, "small": 0.20})
}

func TestNodeCostFilter(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db)
	seedEmptyNode(t, db, "")
	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{{Kind: GroupNodePool}}
		q.Filter = Filter{ne(GroupNodePool, "", "")}
	})
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"big": 1.00, "small": 0.40})
}

func TestAllocationFilterAny(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedEmptyNode(t, db, "big")
	res := allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{eq(GroupLabel, "app", FilterAny)} })
	// "*" (Grafana All) does nothing: the same rows as without a filter, with the unallocated node z.
	wantCosts(t, res, map[string]float64{"A": 0.70, "B": 0.70})
	if u, n := unallocated(res); n != 1 || !near(u, 0.30) {
		t.Fatalf("unallocated %v in %d rows, want 0.30 in 1: a \"*\" clause does nothing", u, n)
	}
}

func TestAllocationFilterMissing(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, func(q *AllocationQuery) {
		q.ExcludeDaemonSets = DaemonSetRule{}
		q.Filter = Filter{eq(GroupLabel, "app", "")}
	})
	// The DaemonSet pods have no app label: a third of node x ($1.00) and of node y ($0.40).
	wantCosts(t, res, map[string]float64{"null": 1.40 / 3})
}

func TestAllocationClusterFilter(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedEmptyNode(t, db, "")
	res := allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{ne(GroupCluster, "", "c1")} })
	if len(res.Rows) != 0 {
		t.Fatalf("rows %v, want none: cluster c1 is filtered out", res.Rows)
	}
	res = allocate(t, s, func(q *AllocationQuery) { q.Filter = Filter{eq(GroupCluster, "", "c1")} })
	if u, n := unallocated(res); n != 1 || !near(u, 0.30) {
		t.Fatalf("unallocated %v in %d rows, want 0.30 in 1: cluster is a node clause", u, n)
	}
}

func TestValuesFilter(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	got, err := s.Values(context.Background(), ValuesQuery{Tenants: []string{"t1"}, From: exStart, To: exStart.Add(time.Hour),
		Field: GroupKey{Kind: GroupNamespace}, Filter: Filter{eq(GroupLabel, "app", "A")}})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"team-a"}) {
		t.Fatalf("values %v, want [team-a]", got)
	}
}

func TestLabelKeysFilter(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	keys := labelKeys(t, s, func(q *LabelKeysQuery) { q.Filter = Filter{eq(GroupNamespace, "", "kube-system")} })
	if len(keys) != 0 {
		t.Fatalf("keys %v, want none: the kube-system pods have no labels", keys)
	}
	keys = labelKeys(t, s, func(q *LabelKeysQuery) { q.Filter = Filter{eq(GroupLabel, "app", "A")} })
	if len(keys) != 1 || keys[0].Key != "app" || !near(keys[0].CostShare, 1) {
		t.Fatalf("keys %v, want app with share 1 of the filtered pods", keys)
	}
}
