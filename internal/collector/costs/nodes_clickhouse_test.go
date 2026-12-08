//go:build clickhouse

package costs

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// poolNode is one node of the node cost tests: its node_cost row and its node_usage labels.
type poolNode struct {
	uid, instanceType, capacity string
	labels                      map[string]string
	cost                        float64 // per 15-minute window
}

// poolNodes are the nodes of the node cost tests: two Karpenter pools, one EKS node group and one node without a pool label.
var poolNodes = []poolNode{
	{"k1", "m6i.large", "spot", map[string]string{"karpenter.sh/nodepool": "system"}, 0.05},
	{"k2", "m6i.large", "spot", map[string]string{"karpenter.sh/nodepool": "system"}, 0.05},
	{"k3", "r6i.xlarge", "on-demand", map[string]string{"karpenter.sh/nodepool": "clickhouse", "team": "data"}, 0.10},
	{"g1", "t3.medium", "on-demand", map[string]string{"eks.amazonaws.com/nodegroup": "workers"}, 0.02},
	{"x1", "t3.small", "on-demand", nil, 0.01},
}

// seedPoolNodes inserts the pool nodes for four 15-minute windows of the example hour.
func seedPoolNodes(t *testing.T, db, tenant, cluster string) {
	t.Helper()
	for _, w := range windows() {
		for _, n := range poolNodes {
			adminExec(t,
				fmt.Sprintf(`INSERT INTO %s.node_cost
					(tenant_id, cluster_id, window_start, window_end, node_uid, node_name, instance_type, capacity_type, price_source, run_seconds, cost, model_version, computed_at)
					VALUES ('%s', '%s', '%s', '%s', '%s', 'name-%s', '%s', '%s', 'ondemand', 900, %v, 'v1', '%s')`,
					db, tenant, cluster, chTime(w), chTime(w.Add(15*time.Minute)), n.uid, n.uid, n.instanceType, n.capacity, n.cost, chTime(w)),
				fmt.Sprintf(`INSERT INTO %s.node_usage
					(tenant_id, cluster_id, window_start, window_end, node_uid, node_name, instance_type, capacity_type, labels, run_seconds, computed_at)
					VALUES ('%s', '%s', '%s', '%s', '%s', 'name-%s', '%s', '%s', %s, 900, '%s')`,
					db, tenant, cluster, chTime(w), chTime(w.Add(15*time.Minute)), n.uid, n.uid, n.instanceType, n.capacity, chMap(n.labels), chTime(w)))
		}
	}
}

// nodeCost runs NodeCost for t1 over the example hour.
func nodeCost(t *testing.T, s *Store, mutate func(*NodeCostQuery)) AllocationResult {
	t.Helper()
	q := NodeCostQuery{Tenants: []string{"t1"}, From: exStart, To: exStart.Add(time.Hour), Aggregate: []GroupKey{{Kind: "node_pool"}}}
	if mutate != nil {
		mutate(&q)
	}
	res, err := s.NodeCost(context.Background(), q)
	if err != nil {
		t.Fatalf("NodeCost: %v", err)
	}
	return res
}

// nodeCostsBy sums the cost of the rows by group name and checks the row kind.
func nodeCostsBy(t *testing.T, res AllocationResult) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, r := range res.Rows {
		if r.Kind != KindNode {
			t.Fatalf("row kind %q, want %q", r.Kind, KindNode)
		}
		out[groupName(r)] += r.Cost
	}
	return out
}

// wantNodeCosts checks the cost of each group and that no other group exists.
func wantNodeCosts(t *testing.T, got, want map[string]float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("groups %v, want %v", got, want)
	}
	for k, v := range want {
		if !near(got[k], v) {
			t.Fatalf("cost of %s = %.6f, want %.4f (all: %v)", k, got[k], v, got)
		}
	}
}

func TestNodeCostByNodePool(t *testing.T) {
	s, db := newTestStore(t)
	seedPoolNodes(t, db, "t1", "c1")
	res := nodeCost(t, s, nil)
	// One hour: 4 windows of each node. A node without a pool label is in the group null.
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"system": 0.40, "clickhouse": 0.40, "workers": 0.08, "null": 0.04})
	for _, r := range res.Rows {
		if groupName(r) == "system" && !near(r.PodHours, 2) {
			t.Fatalf("node hours of system = %v, want 2", r.PodHours)
		}
	}
	if until := res.DataUntil["t1/c1"]; !until.Equal(exStart.Add(time.Hour)) {
		t.Fatalf("data until = %v, want %v", until, exStart.Add(time.Hour))
	}
	if res.MaxWindow != 15*time.Minute {
		t.Fatalf("max window = %v, want 15m", res.MaxWindow)
	}
}

func TestNodeCostColumnsAndLabel(t *testing.T) {
	s, db := newTestStore(t)
	seedPoolNodes(t, db, "t1", "c1")
	res := nodeCost(t, s, func(q *NodeCostQuery) {
		q.Aggregate = []GroupKey{{Kind: "cluster"}, {Kind: "capacity_type"}}
	})
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"c1/spot": 0.40, "c1/on-demand": 0.52})
	res = nodeCost(t, s, func(q *NodeCostQuery) { q.Aggregate = []GroupKey{{Kind: "node_label", Key: "team"}} })
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"data": 0.40, "null": 0.52})
	res = nodeCost(t, s, func(q *NodeCostQuery) { q.Aggregate = []GroupKey{{Kind: "instance_type"}} })
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"m6i.large": 0.40, "r6i.xlarge": 0.40, "t3.medium": 0.08, "t3.small": 0.04})
}

func TestNodeCostStepAndTenantIsolation(t *testing.T) {
	s, db := newTestStore(t)
	seedPoolNodes(t, db, "t1", "c1")
	seedPoolNodes(t, db, "t2", "c2")
	res := nodeCost(t, s, func(q *NodeCostQuery) {
		q.Step = 30 * time.Minute
		q.Aggregate = []GroupKey{{Kind: "cluster"}}
	})
	buckets := map[time.Time]float64{}
	for _, r := range res.Rows {
		if r.Tenant != "t1" || r.Cluster != "c1" {
			t.Fatalf("row of %s/%s; want only t1/c1", r.Tenant, r.Cluster)
		}
		buckets[r.Bucket] += r.Cost
	}
	if len(buckets) != 2 || !near(buckets[exStart], 0.46) || !near(buckets[exStart.Add(30*time.Minute)], 0.46) {
		t.Fatalf("buckets %v, want two buckets of 0.46", buckets)
	}
}

// seedReport inserts one report_log row with a cluster name.
func seedReport(t *testing.T, db, tenant, cluster, name string, received time.Time) {
	t.Helper()
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.report_log (tenant_id, cluster_id, cluster_name, report_id, window_start, window_end, received_at)
		VALUES ('%s', '%s', '%s', 'r-%d', '%s', '%s', '%s')`,
		db, tenant, cluster, name, received.UnixNano(), chTime(received), chTime(received), chTime(received)))
}

func TestClusterNamesNewestWins(t *testing.T) {
	s, db := newTestStore(t)
	seedReport(t, db, "t1", "c1", "old-name", exStart)
	seedReport(t, db, "t1", "c1", "new-name", exStart.Add(time.Hour))
	seedReport(t, db, "t1", "c2", "", exStart)
	seedReport(t, db, "t2", "c3", "other-tenant", exStart)
	got, err := s.ClusterNames(context.Background(), []string{"t1"})
	if err != nil {
		t.Fatalf("ClusterNames: %v", err)
	}
	if len(got) != 1 || got["t1/c1"] != "new-name" {
		t.Fatalf("names %v, want only t1/c1 = new-name", got)
	}
}

// seedExampleNodeLabels inserts node_usage rows of the worked example: node x in pool "big", node y in pool "small".
func seedExampleNodeLabels(t *testing.T, db, tenant string) {
	t.Helper()
	for _, w := range windows() {
		for node, pool := range map[string]string{"x": "big", "y": "small"} {
			adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_usage
				(tenant_id, cluster_id, window_start, window_end, node_uid, node_name, labels, run_seconds, computed_at)
				VALUES ('%s', 'c1', '%s', '%s', '%s', 'name-%s', %s, 900, '%s')`,
				db, tenant, chTime(w), chTime(w.Add(15*time.Minute)), node, node, chMap(map[string]string{"karpenter.sh/nodepool": pool}), chTime(w)))
		}
	}
}

func TestAllocationNodePoolIsNodeCost(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db, "t1")
	res := allocate(t, s, func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "node_pool"}} })
	// Only node keys: the rows are the node cost (node x $1.00/h, node y $0.40/h), kind node.
	wantNodeCosts(t, nodeCostsBy(t, res), map[string]float64{"big": 1.00, "small": 0.40})
}

func TestAllocationNodePoolAndPodLabel(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExampleNodeLabels(t, db, "t1")
	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{{Kind: "node_pool"}, {Kind: "label", Key: "app"}}
	})
	// Node x ($1.00) is split between a1 (A) and b-x (B); node y ($0.40) between a2 (A) and b-y (B).
	wantCosts(t, res, map[string]float64{"big/A": 0.50, "big/B": 0.50, "small/A": 0.20, "small/B": 0.20})

	// With DaemonSets counted, the unallocated rows keep the node pool of their node.
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "z", "ondemand", 0.30})
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_usage (tenant_id, cluster_id, window_start, window_end, node_uid, node_name, labels, run_seconds, computed_at)
		VALUES ('t1', 'c1', '%s', '%s', 'z', 'name-z', %s, 900, '%s')`,
		db, chTime(exStart), chTime(exStart.Add(15*time.Minute)), chMap(map[string]string{"karpenter.sh/nodepool": "empty"}), chTime(exStart)))
	res = allocate(t, s, func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "node_pool"}, {Kind: "label", Key: "app"}} })
	for _, r := range res.Rows {
		if r.Kind == KindUnallocated && (r.Groups[0] == nil || *r.Groups[0] != "empty" || r.Groups[1] != nil || !near(r.Cost, 0.30)) {
			t.Fatalf("unallocated row %s cost %v, want empty/null 0.30", groupName(r), r.Cost)
		}
	}
	if u, n := unallocated(res); n != 1 || !near(u, 0.30) {
		t.Fatalf("unallocated %v in %d rows, want 0.30 in 1", u, n)
	}
}
