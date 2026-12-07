package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

func sp(s string) *string { return &s }

func ts(h, m int) time.Time { return time.Date(2024, 12, 7, h, m, 0, 0, time.UTC) }

func nsParams(step time.Duration, from, to time.Time) allocationParams {
	return allocationParams{
		Query: costs.AllocationQuery{
			From: from, To: to, Step: step,
			Aggregate:         []costs.GroupKey{{Kind: costs.GroupNamespace}},
			ExcludeDaemonSets: costs.DaemonSetRule{All: true},
		},
		Format: "long",
		Metric: "cost_per_hour",
	}
}

func row(b time.Time, kind, tenant, cluster string, g *string, cost float64) costs.AllocationRow {
	return costs.AllocationRow{Bucket: b, Kind: kind, Tenant: tenant, Cluster: cluster, Groups: []*string{g}, Cost: cost, PodHours: 2}
}

func longRows(t *testing.T, r allocationResponse) []map[string]any {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out.Data
}

func TestShapeLongFillsZeros(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(12, 0))
	res := costs.AllocationResult{
		Rows: []costs.AllocationRow{
			row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("b"), 1),
			row(ts(11, 0), costs.KindAllocation, "t1", "c1", sp("a"), 2),
			row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("a"), 3),
		},
		DataUntil: map[string]time.Time{"t1/c1": ts(12, 0)},
	}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	rows := longRows(t, r)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4: %v", len(rows), rows)
	}
	want := []struct {
		time int64
		ns   string
		cost float64
	}{
		{ts(10, 0).UnixMilli(), "a", 3},
		{ts(10, 0).UnixMilli(), "b", 1},
		{ts(11, 0).UnixMilli(), "a", 2},
		{ts(11, 0).UnixMilli(), "b", 0},
	}
	for i, w := range want {
		g := rows[i]
		if int64(g["time"].(float64)) != w.time || g["namespace"] != w.ns || g["cost"].(float64) != w.cost {
			t.Errorf("row %d = %v, want %+v", i, g, w)
		}
		if g["step"] != "1h" || g["kind"] != "allocation" || g["tenant"] != "t1" || g["cluster"] != "c1" {
			t.Errorf("row %d fields = %v", i, g)
		}
		if _, ok := g["start"]; ok {
			t.Errorf("row %d has start", i)
		}
	}
}

func TestShapeLongEmptyIsArray(t *testing.T) {
	p := nsParams(0, ts(10, 0), ts(11, 0))
	r, err := shapeAllocation(p, costs.AllocationResult{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var out map[string]json.RawMessage
	_ = json.Unmarshal(b, &out)
	if string(out["data"]) != "[]" {
		t.Fatalf("data = %s", out["data"])
	}
	if string(out["data_until"]) != "null" {
		t.Fatalf("data_until = %s", out["data_until"])
	}
	p.Format, p.Query.Step = "wide", time.Hour
	r, err = shapeAllocation(p, costs.AllocationResult{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(r)
	_ = json.Unmarshal(b, &out)
	if string(out["data"]) != "[]" {
		t.Fatalf("wide data = %s", out["data"])
	}
}

func TestShapeCostPerHour(t *testing.T) {
	p := nsParams(30*time.Minute, ts(10, 0), ts(10, 30))
	res := costs.AllocationResult{Rows: []costs.AllocationRow{row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("a"), 0.35)}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	if got := longRows(t, r)[0]["cost_per_hour"].(float64); got < 0.699999 || got > 0.700001 {
		t.Errorf("step cost_per_hour = %v, want 0.70", got)
	}

	p = nsParams(0, ts(10, 0), ts(11, 0))
	res = costs.AllocationResult{
		Rows:      []costs.AllocationRow{row(time.Time{}, costs.KindAllocation, "t1", "c1", sp("a"), 0.70)},
		DataUntil: map[string]time.Time{"t1/c1": ts(11, 0)},
	}
	r, err = shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	g := longRows(t, r)[0]
	if g["cost_per_hour"].(float64) != 0.70 {
		t.Errorf("totals cost_per_hour = %v", g["cost_per_hour"])
	}
	if _, ok := g["time"]; ok {
		t.Error("totals has time")
	}
	if _, ok := g["step"]; ok {
		t.Error("totals has step")
	}
	if int64(g["start"].(float64)) != ts(10, 0).UnixMilli() || int64(g["end"].(float64)) != ts(11, 0).UnixMilli() {
		t.Errorf("start/end = %v %v", g["start"], g["end"])
	}
	if g["complete"] != true {
		t.Errorf("complete = %v", g["complete"])
	}
}

func TestShapeComplete(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(12, 0))
	res := costs.AllocationResult{
		Rows: []costs.AllocationRow{
			row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("a"), 1),
			row(ts(11, 0), costs.KindAllocation, "t1", "c1", sp("a"), 1),
			row(ts(11, 0), costs.KindAllocation, "t1", "c2", sp("a"), 1),
			row(ts(10, 0), costs.KindAllocation, "t1", "c3", sp("a"), 1),
		},
		DataUntil: map[string]time.Time{"t1/c1": ts(11, 30), "t1/c2": ts(12, 0)},
	}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, g := range longRows(t, r) {
		got[g["cluster"].(string)+"@"+time.UnixMilli(int64(g["time"].(float64))).UTC().Format("15")] = g["complete"].(bool)
	}
	want := map[string]bool{
		"c1@10": true, "c1@11": false,
		"c2@10": true, "c2@11": true,
		"c3@10": false, "c3@11": false,
	}
	for k, w := range want {
		if g, ok := got[k]; !ok || g != w {
			t.Errorf("%s complete = %v (present %v), want %v", k, g, ok, w)
		}
	}
	ms := ts(12, 0).UnixMilli()
	b, _ := json.Marshal(r)
	var out struct {
		DataUntil *int64 `json:"data_until"`
	}
	_ = json.Unmarshal(b, &out)
	if out.DataUntil == nil || *out.DataUntil != ms {
		t.Errorf("data_until = %v, want %d", out.DataUntil, ms)
	}

	// Totals: complete is To <= DataUntil of the cluster.
	pt := nsParams(0, ts(10, 0), ts(12, 0))
	rt := costs.AllocationResult{
		Rows: []costs.AllocationRow{
			row(time.Time{}, costs.KindAllocation, "t1", "c1", sp("a"), 1),
			row(time.Time{}, costs.KindAllocation, "t1", "c2", sp("a"), 1),
		},
		DataUntil: map[string]time.Time{"t1/c1": ts(11, 0), "t1/c2": ts(12, 0)},
	}
	r, err = shapeAllocation(pt, rt)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range longRows(t, r) {
		if want := g["cluster"] == "c2"; g["complete"] != want {
			t.Errorf("totals %v complete = %v, want %v", g["cluster"], g["complete"], want)
		}
	}
}

func TestShapeWide(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(12, 0))
	p.Format = "wide"
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("payments"), 0.7),
		row(ts(10, 0), costs.KindUnallocated, "t1", "c1", nil, 0.1),
		row(ts(11, 0), costs.KindAllocation, "t1", "c1", sp("payments"), 1.4),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	rows := longRows(t, r)
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
	if int64(rows[0]["time"].(float64)) != ts(10, 0).UnixMilli() || rows[0]["payments"] != 0.7 || rows[0]["__unallocated__"] != 0.1 {
		t.Errorf("bucket 0 = %v", rows[0])
	}
	if rows[1]["payments"] != 1.4 || rows[1]["__unallocated__"] != float64(0) {
		t.Errorf("bucket 1 = %v", rows[1])
	}
	if _, ok := rows[0]["complete"]; ok {
		t.Error("wide has complete")
	}

	p.Metric = "cost"
	r, err = shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	if got := longRows(t, r)[1]["payments"]; got != 1.4 {
		t.Errorf("metric cost = %v, want 1.4", got)
	}

	p.Query.Step = 0
	if _, err := shapeAllocation(p, res); err == nil || err.Error() != "format=wide needs step" {
		t.Errorf("wide totals err = %v", err)
	}
}

func TestShapeWideCostPerHourDividesByStep(t *testing.T) {
	p := nsParams(30*time.Minute, ts(10, 0), ts(10, 30))
	p.Format = "wide"
	res := costs.AllocationResult{Rows: []costs.AllocationRow{row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("a"), 0.35)}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	if got := longRows(t, r)[0]["a"].(float64); got < 0.699999 || got > 0.700001 {
		t.Errorf("a = %v, want 0.70", got)
	}
}

func TestWideTwoTenants(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(11, 0))
	p.Format = "wide"
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("payments"), 1),
		row(ts(10, 0), costs.KindAllocation, "t2", "c9", sp("payments"), 2),
		row(ts(10, 0), costs.KindUnallocated, "t2", "c9", nil, 3),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	g := longRows(t, r)[0]
	if g["t1/payments"] != float64(1) || g["t2/payments"] != float64(2) || g["t2/__unallocated__"] != float64(3) {
		t.Errorf("row = %v", g)
	}
	if _, ok := g["payments"]; ok {
		t.Error("unprefixed series present")
	}
}

func TestWideSumsClusters(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(11, 0))
	p.Format = "wide"
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("payments"), 1),
		row(ts(10, 0), costs.KindAllocation, "t1", "c2", sp("payments"), 2),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	if got := longRows(t, r)[0]["payments"]; got != float64(3) {
		t.Errorf("payments = %v, want 3", got)
	}
}

func TestShapeNullFields(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(11, 0))
	res := costs.AllocationResult{Rows: []costs.AllocationRow{row(ts(10, 0), costs.KindUnallocated, "t1", "c1", nil, 0.5)}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var out struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	g := out.Data[0]
	for _, k := range []string{"cpu_cost", "ram_cost", "idle_cost", "efficiency", "namespace"} {
		v, ok := g[k]
		if !ok || string(v) != "null" {
			t.Errorf("%s = %s (present %v), want null", k, v, ok)
		}
	}
}

func TestShapeMultiKeyAndSort(t *testing.T) {
	p := allocationParams{
		Query: costs.AllocationQuery{
			From: ts(10, 0), To: ts(11, 0), Step: time.Hour,
			Aggregate: []costs.GroupKey{{Kind: costs.GroupCluster}, {Kind: costs.GroupLabel, Key: "app"}},
		},
		Format: "long", Metric: "cost_per_hour",
	}
	mk := func(kind, cluster string, app *string) costs.AllocationRow {
		return costs.AllocationRow{Bucket: ts(10, 0), Kind: kind, Tenant: "t1", Cluster: cluster, Groups: []*string{sp(cluster), app}, Cost: 1}
	}
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		mk(costs.KindUnallocated, "c1", nil),
		mk(costs.KindAllocation, "c1", nil),
		mk(costs.KindAllocation, "c1", sp("web")),
		mk(costs.KindAllocation, "c0", sp("web")),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	rows := longRows(t, r)
	order := []string{"allocation/c0/web", "allocation/c1/web", "allocation/c1/<nil>", "unallocated/c1/<nil>"}
	for i, o := range order {
		g := rows[i]
		got := g["kind"].(string) + "/" + g["cluster"].(string) + "/"
		if g["label:app"] == nil {
			got += "<nil>"
		} else {
			got += g["label:app"].(string)
		}
		if got != o {
			t.Errorf("row %d = %s, want %s", i, got, o)
		}
	}
}

func TestShapeModelAndGaps(t *testing.T) {
	cases := []struct {
		rule costs.DaemonSetRule
		want string
	}{
		{costs.DaemonSetRule{All: true}, `"all"`},
		{costs.DaemonSetRule{}, `"none"`},
		{costs.DaemonSetRule{Namespaces: []string{"a", "b"}}, `["a","b"]`},
	}
	for _, c := range cases {
		p := nsParams(0, ts(10, 0), ts(11, 0))
		p.Query.ExcludeDaemonSets = c.rule
		r, err := shapeAllocation(p, costs.AllocationResult{Gaps: costs.Gaps{UnpricedNodes: 2, PodsWithoutNode: 3}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(r)
		var out struct {
			Model struct {
				Version, Basis, Idle, Currency string
				Exclude                        json.RawMessage `json:"exclude_daemonsets"`
			} `json:"model"`
			Gaps map[string]int64 `json:"gaps"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if string(out.Model.Exclude) != c.want {
			t.Errorf("exclude = %s, want %s", out.Model.Exclude, c.want)
		}
		if out.Model.Version != "v1" || out.Model.Basis != "pod_run_time" || out.Model.Idle != "not_provided" || out.Model.Currency != "USD" {
			t.Errorf("model = %+v", out.Model)
		}
		if out.Gaps["unpriced_nodes"] != 2 || out.Gaps["pods_without_node"] != 3 {
			t.Errorf("gaps = %v", out.Gaps)
		}
	}
}

func TestWideSeriesNamedTimeIsReserved(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(11, 0))
	p.Format = "wide"
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("time"), 4),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	g := longRows(t, r)[0]
	if g["time"] != float64(ts(10, 0).UnixMilli()) {
		t.Errorf("time field overwritten: %v", g["time"])
	}
	if g["__time__"] != float64(4) {
		t.Errorf("row = %v", g)
	}
}
