//go:build clickhouse

package costs

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
)

// exStart is the start of the worked example hour.
var exStart = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

// podRow is one pod_usage row of a test.
type podRow struct {
	tenant, cluster string
	start           time.Time
	uid, ns, node   string
	kind, workload  string
	labels          map[string]string
	runSeconds      uint32
}

// nodeCostRow is one node_cost row of a test.
type nodeCostRow struct {
	tenant, cluster string
	start           time.Time
	node, source    string
	cost            float64
}

// chMap formats a map as a ClickHouse map literal.
func chMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	q := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("'%s', '%s'", q.Replace(k), q.Replace(m[k])))
	}
	return "map(" + strings.Join(parts, ", ") + ")"
}

// seedPods inserts pod_usage rows with a 15-minute window.
func seedPods(t *testing.T, db string, rows ...podRow) {
	t.Helper()
	for _, r := range rows {
		adminExec(t, fmt.Sprintf(`INSERT INTO %s.pod_usage
			(tenant_id, cluster_id, window_start, window_end, pod_uid, namespace, pod_name, workload_kind, workload_name, node_name, node_uid, labels, run_seconds, computed_at)
			VALUES ('%s', '%s', '%s', '%s', '%s', '%s', '%s', '%s', '%s', 'name-%s', '%s', %s, %d, '%s')`,
			db, r.tenant, r.cluster, chTime(r.start), chTime(r.start.Add(15*time.Minute)), r.uid, r.ns, r.uid, r.kind, r.workload,
			r.node, r.node, chMap(r.labels), r.runSeconds, chTime(r.start)))
	}
}

// seedNodeCost inserts node_cost rows with a 15-minute window.
func seedNodeCost(t *testing.T, db string, rows ...nodeCostRow) {
	t.Helper()
	for _, r := range rows {
		adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_cost
			(tenant_id, cluster_id, window_start, window_end, node_uid, node_name, price_source, run_seconds, cost, model_version, computed_at)
			VALUES ('%s', '%s', '%s', '%s', '%s', 'name-%s', '%s', 900, %v, 'v1', '%s')`,
			db, r.tenant, r.cluster, chTime(r.start), chTime(r.start.Add(15*time.Minute)), r.node, r.node, r.source, r.cost, chTime(r.start)))
	}
}

// seedNamespace inserts one namespace_info row.
func seedNamespace(t *testing.T, db, tenant, cluster string, start time.Time, ns string, labels map[string]string) {
	t.Helper()
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.namespace_info (tenant_id, cluster_id, window_start, namespace_uid, namespace, labels, computed_at)
		VALUES ('%s', '%s', '%s', 'uid-%s', '%s', %s, '%s')`,
		db, tenant, cluster, chTime(start), ns, ns, chMap(labels), chTime(start)))
}

// windows returns the four window starts of the worked example.
func windows() []time.Time {
	out := make([]time.Time, 4)
	for i := range out {
		out[i] = exStart.Add(time.Duration(i) * 15 * time.Minute)
	}
	return out
}

// examplePod is one pod of the worked example.
type examplePod struct {
	uid, ns, node, kind, workload string
	labels                        map[string]string
}

// examplePods are the pods of the worked example.
var examplePods = []examplePod{
	{"a1", "team-a", "x", "Deployment", "app-a", map[string]string{"app": "A"}},
	{"a2", "team-a", "y", "Deployment", "app-a", map[string]string{"app": "A"}},
	{"b-x", "team-b", "x", "Deployment", "app-b", map[string]string{"app": "B"}},
	{"b-y", "team-b", "y", "Deployment", "app-b", map[string]string{"app": "B"}},
	{"aws-node-x", "kube-system", "x", "DaemonSet", "aws-node", nil},
	{"aws-node-y", "kube-system", "y", "DaemonSet", "aws-node", nil},
}

// seedExample inserts the worked example of the spec for a tenant: node X on-demand $1.00/h,
// node Y spot $0.40/h, four 15-minute windows. run returns the run seconds of a pod in window i.
func seedExample(t *testing.T, db, tenant string, run func(uid string, i int) uint32) {
	t.Helper()
	for i, w := range windows() {
		seedNodeCost(t, db,
			nodeCostRow{tenant, "c1", w, "x", "ondemand", 0.25},
			nodeCostRow{tenant, "c1", w, "y", "spot", 0.10},
		)
		for _, p := range examplePods {
			r := uint32(900)
			if run != nil {
				r = run(p.uid, i)
			}
			seedPods(t, db, podRow{tenant, "c1", w, p.uid, p.ns, p.node, p.kind, p.workload, p.labels, r})
		}
	}
}

// allocate runs Allocation for t1 over the worked example hour.
func allocate(t *testing.T, s *Store, mutate func(*AllocationQuery)) AllocationResult {
	t.Helper()
	q := AllocationQuery{
		Tenants:           []string{"t1"},
		From:              exStart,
		To:                exStart.Add(time.Hour),
		Aggregate:         []GroupKey{{Kind: "label", Key: "app"}},
		ExcludeDaemonSets: DaemonSetRule{All: true},
	}
	if mutate != nil {
		mutate(&q)
	}
	res, err := s.Allocation(context.Background(), q)
	if err != nil {
		t.Fatalf("Allocation: %v", err)
	}
	return res
}

// groupName returns the group values joined with "/"; nil is "null".
func groupName(r AllocationRow) string {
	parts := make([]string, len(r.Groups))
	for i, g := range r.Groups {
		parts[i] = "null"
		if g != nil {
			parts[i] = *g
		}
	}
	return strings.Join(parts, "/")
}

// costsBy sums the cost of the allocation rows by group name.
func costsBy(res AllocationResult) map[string]float64 {
	out := map[string]float64{}
	for _, r := range res.Rows {
		if r.Kind == "allocation" {
			out[groupName(r)] += r.Cost
		}
	}
	return out
}

// unallocated sums the cost of the unallocated rows.
func unallocated(res AllocationResult) (float64, int) {
	var sum float64
	n := 0
	for _, r := range res.Rows {
		if r.Kind == "unallocated" {
			sum += r.Cost
			n++
		}
	}
	return sum, n
}

// near reports whether a and b differ by at most 0.0001.
func near(a, b float64) bool { return math.Abs(a-b) <= 1e-4 }

// wantCosts checks the allocation cost of each group; a group not in want must have cost 0.
func wantCosts(t *testing.T, res AllocationResult, want map[string]float64) {
	t.Helper()
	got := costsBy(res)
	for k, v := range want {
		if !near(got[k], v) {
			t.Fatalf("cost of %s = %.6f, want %.4f (all: %v)", k, got[k], v, got)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok && !near(v, 0) {
			t.Fatalf("unexpected cost of %s = %.6f (all: %v)", k, v, got)
		}
	}
}

// totalCost sums the cost of all rows.
func totalCost(res AllocationResult) float64 {
	var sum float64
	for _, r := range res.Rows {
		sum += r.Cost
	}
	return sum
}

func TestAllocationWorkedExampleExcludeAll(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, nil)
	wantCosts(t, res, map[string]float64{"A": 0.70, "B": 0.70})
	if u, _ := unallocated(res); !near(u, 0) {
		t.Fatalf("unallocated = %v, want 0", u)
	}
	if got := totalCost(res); !near(got, 1.40) {
		t.Fatalf("total = %v, want 1.40", got)
	}
	for _, r := range res.Rows {
		if r.Tenant != "t1" || r.Cluster != "c1" || !r.Bucket.IsZero() {
			t.Fatalf("row %+v: want tenant t1, cluster c1, zero bucket", r)
		}
		// PodHours counts every pod of the group: two pods for one hour.
		if !near(r.PodHours, 2) {
			t.Fatalf("pod hours of %s = %v, want 2", groupName(r), r.PodHours)
		}
	}
}

func TestAllocationWorkedExampleIncludeAll(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, func(q *AllocationQuery) { q.ExcludeDaemonSets = DaemonSetRule{} })
	wantCosts(t, res, map[string]float64{"A": 0.4667, "B": 0.4667, "null": 0.4667})
	if got := totalCost(res); !near(got, 1.40) {
		t.Fatalf("total = %v, want 1.40", got)
	}
}

func TestAllocationHalfRun(t *testing.T) {
	// B on Y runs 30 minutes of the hour: half of each window. This gives the numbers of the spec.
	t.Run("half_of_each_window", func(t *testing.T) {
		s, db := newTestStore(t)
		seedExample(t, db, "t1", func(uid string, _ int) uint32 {
			if uid == "b-y" {
				return 450
			}
			return 900
		})
		wantCosts(t, allocate(t, s, nil), map[string]float64{"A": 0.7667, "B": 0.6333})
	})
	// B on Y runs only the first two windows. The split is per window, so A2 gets all of Y in the last two windows.
	t.Run("first_two_windows", func(t *testing.T) {
		s, db := newTestStore(t)
		seedExample(t, db, "t1", func(uid string, i int) uint32 {
			if uid == "b-y" && i >= 2 {
				return 0
			}
			return 900
		})
		res := allocate(t, s, nil)
		wantCosts(t, res, map[string]float64{"A": 0.80, "B": 0.60})
		if got := totalCost(res); !near(got, 1.40) {
			t.Fatalf("total = %v, want 1.40", got)
		}
	})
}

func TestAllocationDaemonSetNamespaces(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, func(q *AllocationQuery) {
		q.ExcludeDaemonSets = DaemonSetRule{Namespaces: []string{"kube-system"}}
	})
	wantCosts(t, res, map[string]float64{"A": 0.70, "B": 0.70})

	// A DaemonSet in another namespace is counted.
	res = allocate(t, s, func(q *AllocationQuery) {
		q.ExcludeDaemonSets = DaemonSetRule{Namespaces: []string{"logging"}}
	})
	wantCosts(t, res, map[string]float64{"A": 0.4667, "B": 0.4667, "null": 0.4667})
}

func TestAllocationOnlyDaemonSets(t *testing.T) {
	s, db := newTestStore(t)
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "z", "ondemand", 0.30})
	seedPods(t, db, podRow{"t1", "c1", exStart, "ds-z", "kube-system", "z", "DaemonSet", "aws-node", nil, 900})
	res := allocate(t, s, func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "cluster"}} })
	u, n := unallocated(res)
	if n != 1 || !near(u, 0.30) {
		t.Fatalf("unallocated = %v in %d rows, want 0.30 in 1 row", u, n)
	}
	for _, r := range res.Rows {
		if r.Kind != "unallocated" {
			continue
		}
		if len(r.Groups) != 1 || r.Groups[0] == nil || *r.Groups[0] != "c1" || r.PodHours != 0 {
			t.Fatalf("unallocated row %+v: want group c1 and pod hours 0", r)
		}
	}
	if got := costsBy(res)["c1"]; !near(got, 0) {
		t.Fatalf("allocation cost = %v, want 0", got)
	}

	// A label key gives the unallocated row a null group.
	res = allocate(t, s, nil)
	for _, r := range res.Rows {
		if r.Kind == "unallocated" && (len(r.Groups) != 1 || r.Groups[0] != nil) {
			t.Fatalf("unallocated row %+v: want one null group", r)
		}
	}
}

func TestAllocationNamespaceFilter(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, func(q *AllocationQuery) { q.Namespaces = []string{"team-a"} })
	if _, n := unallocated(res); n != 0 {
		t.Fatalf("unallocated rows = %d, want 0", n)
	}
	for _, r := range res.Rows {
		if groupName(r) != "A" {
			t.Fatalf("row of group %s, want only A", groupName(r))
		}
	}
	wantCosts(t, res, map[string]float64{"A": 0.70})
}

func TestAllocationStep(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	res := allocate(t, s, func(q *AllocationQuery) { q.Step = 30 * time.Minute })
	got := map[string]map[time.Time]float64{}
	for _, r := range res.Rows {
		if r.Kind != "allocation" {
			continue
		}
		if got[groupName(r)] == nil {
			got[groupName(r)] = map[time.Time]float64{}
		}
		got[groupName(r)][r.Bucket] += r.Cost
	}
	for _, g := range []string{"A", "B"} {
		if len(got[g]) != 2 {
			t.Fatalf("buckets of %s = %v, want 2", g, got[g])
		}
		for _, b := range []time.Time{exStart, exStart.Add(30 * time.Minute)} {
			if !near(got[g][b], 0.35) {
				t.Fatalf("cost of %s at %s = %v, want 0.35", g, b, got[g][b])
			}
		}
	}
}

func TestAllocationPodWithoutNode(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedPods(t, db, podRow{"t1", "c1", exStart, "lost", "team-a", "gone", "Deployment", "app-a", map[string]string{"app": "A"}, 900})
	res := allocate(t, s, nil)
	wantCosts(t, res, map[string]float64{"A": 0.70, "B": 0.70})
	if res.Gaps.PodsWithoutNode != 1 {
		t.Fatalf("pods without node = %d, want 1", res.Gaps.PodsWithoutNode)
	}
	if res.Gaps.UnpricedNodes != 0 {
		t.Fatalf("unpriced nodes = %d, want 0", res.Gaps.UnpricedNodes)
	}
}

func TestAllocationUnpricedNodes(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "u", "unpriced", 0})
	if got := allocate(t, s, nil).Gaps.UnpricedNodes; got != 1 {
		t.Fatalf("unpriced nodes = %d, want 1", got)
	}
}

func TestAllocationTenantIsolation(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedExample(t, db, "t2", nil)
	seedNodeCost(t, db, nodeCostRow{"t2", "c1", exStart, "u", "unpriced", 0})
	seedPods(t, db, podRow{"t2", "c1", exStart, "lost", "team-a", "gone", "Deployment", "app-a", nil, 900})
	seedNodeCost(t, db, nodeCostRow{"t2", "c1", exStart.Add(time.Hour - 15*time.Minute), "late", "ondemand", 9})
	for _, w := range windows() {
		seedNamespace(t, db, "t2", "c1", w, "team-a", map[string]string{"team": "other"})
	}

	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{{Kind: "label", Key: "app"}, {Kind: "namespace_label", Key: "team"}}
	})
	wantCosts(t, res, map[string]float64{"A/null": 0.70, "B/null": 0.70})
	for _, r := range res.Rows {
		if r.Tenant != "t1" {
			t.Fatalf("row of tenant %s", r.Tenant)
		}
	}
	if res.Gaps != (Gaps{}) {
		t.Fatalf("gaps = %+v, want none", res.Gaps)
	}
	if want := map[string]time.Time{"t1/c1": exStart.Add(time.Hour)}; !reflect.DeepEqual(res.DataUntil, want) {
		t.Fatalf("data until = %v, want %v", res.DataUntil, want)
	}

	// Both tenants: each tenant has its own rows.
	res = allocate(t, s, func(q *AllocationQuery) { q.Tenants = []string{"t1", "t2"} })
	byTenant := map[string]float64{}
	for _, r := range res.Rows {
		byTenant[r.Tenant] += r.Cost
	}
	if !near(byTenant["t1"], 1.40) || !near(byTenant["t2"], 10.40) {
		t.Fatalf("cost by tenant = %v, want t1 1.40, t2 10.40", byTenant)
	}
}

func TestAllocationNamespaceLabel(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	for _, w := range windows() {
		seedNamespace(t, db, "t1", "c1", w, "team-a", map[string]string{"team": "alpha"})
		seedNamespace(t, db, "t1", "c1", w, "team-b", map[string]string{"owner": "bob"})
	}
	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{{Kind: "namespace_label", Key: "team"}}
	})
	wantCosts(t, res, map[string]float64{"alpha": 0.70, "null": 0.70})
}

func TestAllocationLabelKeyIsBound(t *testing.T) {
	s, db := newTestStore(t)
	for _, w := range windows() {
		seedNodeCost(t, db, nodeCostRow{"t1", "c1", w, "x", "ondemand", 0.25})
		seedPods(t, db,
			podRow{"t1", "c1", w, "p1", "ns", "x", "Deployment", "d", map[string]string{`a"b`: "q", "app.kubernetes.io/name": "web", `it's\`: "o'k"}, 900},
			podRow{"t1", "c1", w, "p2", "ns", "x", "Deployment", "d", map[string]string{"app.kubernetes.io/name": "db"}, 900},
		)
	}
	res := allocate(t, s, func(q *AllocationQuery) {
		q.Aggregate = []GroupKey{
			{Kind: "label", Key: `a"b`}, {Kind: "label", Key: "app.kubernetes.io/name"}, {Kind: "label", Key: `it's\`},
		}
	})
	wantCosts(t, res, map[string]float64{"q/web/o'k": 0.50, "null/db/null": 0.50})
}

func TestAllocationDataUntil(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	// A window after the range does not count.
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart.Add(time.Hour), "x", "ondemand", 0.25})
	// A second cluster with one window and a 30-minute window length.
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_cost (tenant_id, cluster_id, window_start, window_end, node_uid, price_source, cost, computed_at)
		VALUES ('t1', 'c2', '%s', '%s', 'n', 'ondemand', 0.1, now64(3))`, db, chTime(exStart), chTime(exStart.Add(30*time.Minute))))

	res := allocate(t, s, func(q *AllocationQuery) { q.Clusters = []string{"c1"} })
	if want := map[string]time.Time{"t1/c1": exStart.Add(time.Hour)}; !reflect.DeepEqual(res.DataUntil, want) {
		t.Fatalf("data until = %v, want %v", res.DataUntil, want)
	}
	if res.MaxWindow != 15*time.Minute {
		t.Fatalf("max window = %v, want 15m", res.MaxWindow)
	}

	res = allocate(t, s, nil)
	want := map[string]time.Time{"t1/c1": exStart.Add(time.Hour), "t1/c2": exStart.Add(30 * time.Minute)}
	if !reflect.DeepEqual(res.DataUntil, want) {
		t.Fatalf("data until = %v, want %v", res.DataUntil, want)
	}
	if res.MaxWindow != 30*time.Minute {
		t.Fatalf("max window = %v, want 30m", res.MaxWindow)
	}
}

func TestValues(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedPods(t, db, podRow{"t2", "c9", exStart, "o", "other-tenant", "x", "Job", "j", map[string]string{"secret": "s"}, 900})
	seedPods(t, db, podRow{"t1", "c1", exStart, "e", "team-a", "x", "Deployment", "app-a", map[string]string{"app": ""}, 900})
	seedNamespace(t, db, "t1", "c1", exStart, "team-a", map[string]string{"team": "alpha"})
	seedNamespace(t, db, "t2", "c9", exStart, "other-tenant", map[string]string{"hidden": "h"})

	for _, tc := range []struct {
		field GroupKey
		want  []string
	}{
		{GroupKey{Kind: "cluster"}, []string{"c1"}},
		{GroupKey{Kind: "namespace"}, []string{"kube-system", "team-a", "team-b"}},
		{GroupKey{Kind: "workload"}, []string{"DaemonSet/aws-node", "Deployment/app-a", "Deployment/app-b"}},
		{GroupKey{Kind: "label"}, []string{"app"}},
		{GroupKey{Kind: "label", Key: "app"}, []string{"A", "B"}},
		{GroupKey{Kind: "namespace_label"}, []string{"team"}},
		{GroupKey{Kind: "namespace_label", Key: "team"}, []string{"alpha"}},
	} {
		got, err := s.Values(context.Background(), ValuesQuery{
			Tenants: []string{"t1"}, From: exStart, To: exStart.Add(time.Hour), Field: tc.field,
		})
		if err != nil {
			t.Fatalf("Values(%v): %v", tc.field, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("Values(%v) = %v, want %v", tc.field, got, tc.want)
		}
	}

	// The cluster filter and the range apply.
	got, err := s.Values(context.Background(), ValuesQuery{
		Tenants: []string{"t1", "t2"}, From: exStart, To: exStart.Add(time.Hour), Field: GroupKey{Kind: "namespace"}, Clusters: []string{"c9"},
	})
	if err != nil || !reflect.DeepEqual(got, []string{"other-tenant"}) {
		t.Fatalf("Values with cluster c9 = %v, %v; want [other-tenant]", got, err)
	}
	got, err = s.Values(context.Background(), ValuesQuery{
		Tenants: []string{"t1"}, From: exStart.Add(time.Hour), To: exStart.Add(2 * time.Hour), Field: GroupKey{Kind: "namespace"},
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("Values after the range = %v, %v; want none", got, err)
	}
}

// TestAllocationUnallocatedWithJoinUseNulls checks that a node with no pods is unallocated when join_use_nulls is 1.
func TestAllocationUnallocatedWithJoinUseNulls(t *testing.T) {
	s, db := newTestStore(t)
	seedExample(t, db, "t1", nil)
	seedNodeCost(t, db, nodeCostRow{"t1", "c1", exStart, "idle", "ondemand", 0.5})
	ctx := ch.Context(context.Background(), ch.WithSettings(ch.Settings{"join_use_nulls": 1}))
	res, err := s.Allocation(ctx, AllocationQuery{
		Tenants:           []string{"t1"},
		From:              exStart,
		To:                exStart.Add(time.Hour),
		Aggregate:         []GroupKey{{Kind: "label", Key: "app"}},
		ExcludeDaemonSets: DaemonSetRule{All: true},
	})
	if err != nil {
		t.Fatalf("Allocation: %v", err)
	}
	if got, _ := unallocated(res); !near(got, 0.5) {
		t.Fatalf("unallocated = %v, want 0.5", got)
	}
}
