package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// nodeRow returns one node cost row with one group value.
func nodeRow(b time.Time, cluster string, g *string, cost float64) costs.AllocationRow {
	return costs.AllocationRow{Bucket: b, Kind: costs.KindNode, Tenant: "t1", Cluster: cluster, Groups: []*string{g}, Cost: cost, PodHours: 3}
}

// decodeData returns the data list of a JSON answer.
func decodeData(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out.Data
}

func TestHandlerNodeKeysLong(t *testing.T) {
	fc := &fakeCosts{
		allocRes: []costs.AllocationResult{{Rows: []costs.AllocationRow{nodeRow(time.Time{}, "c1", sp("system"), 1.5)}}},
		names:    map[string]string{"t1/c1": "prod-eu-west-1"},
	}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&aggregate=node_pool&cluster=c1", "one")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(fc.allocCalls) != 1 || fc.allocCalls[0].Aggregate[0].Kind != costs.GroupNodePool || len(fc.allocCalls[0].Clusters) != 1 {
		t.Fatalf("calls %+v", fc.allocCalls)
	}
	rows := decodeData(t, rec.Body.String())
	if len(rows) != 1 {
		t.Fatalf("rows %v", rows)
	}
	r := rows[0]
	if r["kind"] != "node" || r["node_pool"] != "system" || r["cost"] != 1.5 || r["node_hours"] != float64(3) || r["cluster_name"] != "prod-eu-west-1" {
		t.Fatalf("row %v", r)
	}
	for _, k := range []string{"pod_hours", "cpu_cost", "idle_cost"} {
		if _, ok := r[k]; ok {
			t.Errorf("node row has %s", k)
		}
	}
	if !strings.Contains(rec.Body.String(), `"basis":"node_run_time"`) {
		t.Errorf("model basis: %s", rec.Body)
	}
}

func TestHandlerNodeKeysWideNamesClusters(t *testing.T) {
	b := time.UnixMilli(1700000000000).UTC().Truncate(time.Hour)
	fc := &fakeCosts{
		allocRes: []costs.AllocationResult{{Rows: []costs.AllocationRow{
			{Bucket: b, Kind: costs.KindNode, Tenant: "t1", Cluster: "c1", Groups: []*string{sp("c1"), sp("system")}, Cost: 1},
			{Bucket: b, Kind: costs.KindNode, Tenant: "t1", Cluster: "c1", Groups: []*string{sp("c1"), nil}, Cost: 2},
		}}},
		names: map[string]string{"t1/c1": "prod"},
	}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&step=1h&format=wide&metric=cost&aggregate=cluster,node_pool", "one")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	rows := decodeData(t, rec.Body.String())
	if len(rows) == 0 || rows[0]["prod/system"] != float64(1) || rows[0]["prod/__none__"] != float64(2) {
		t.Fatalf("rows %v", rows)
	}
}

func TestHandlerNodeKeyParams(t *testing.T) {
	h := costHandler(&fakeCosts{}, logr.Discard())
	for q, want := range map[string]int{
		"&aggregate=node_label":                                    400,
		"&aggregate=node_pool:x":                                   400,
		"&aggregate=node_label:team":                               200,
		"&aggregate=node_pool,label:app":                           200,
		"&aggregate=instance_type,capacity_type,price_source,node": 200,
	} {
		if rec := get(h, "/api/v1/analytics/allocation"+rangeQuery+q, "one"); rec.Code != want {
			t.Errorf("%s: status %d, want %d: %s", q, rec.Code, want, rec.Body)
		}
	}
	if rec := get(h, "/api/v1/analytics/allocation/values"+rangeQuery+"&field=node_pool", "one"); rec.Code != 400 {
		t.Errorf("values node_pool: status %d", rec.Code)
	}
}

func TestAllocationClusterName(t *testing.T) {
	fc := &fakeCosts{
		allocRes: []costs.AllocationResult{{Rows: []costs.AllocationRow{
			row(time.Time{}, costs.KindAllocation, "t1", "c1", sp("a"), 1),
			row(time.Time{}, costs.KindAllocation, "t1", "c2", sp("a"), 1),
		}}},
		names: map[string]string{"t1/c1": "prod"},
	}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&aggregate=namespace", "one")
	rows := decodeData(t, rec.Body.String())
	got := map[string]any{}
	for _, r := range rows {
		got[r["cluster"].(string)] = r["cluster_name"]
	}
	// A cluster without a name uses its ID as the name.
	if got["c1"] != "prod" || got["c2"] != "c2" {
		t.Fatalf("cluster names %v", got)
	}
}

func TestWideClusterSeriesUseNames(t *testing.T) {
	p := nsParams(time.Hour, ts(10, 0), ts(11, 0))
	p.Format = "wide"
	p.Query.Aggregate = []costs.GroupKey{{Kind: costs.GroupCluster}}
	p.Names = map[string]string{"t1/c1": "prod", "t1/c2": "prod", "t1/c3": "dev"}
	res := costs.AllocationResult{Rows: []costs.AllocationRow{
		row(ts(10, 0), costs.KindAllocation, "t1", "c1", sp("c1"), 1),
		row(ts(10, 0), costs.KindAllocation, "t1", "c2", sp("c2"), 2),
		row(ts(10, 0), costs.KindAllocation, "t1", "c3", sp("c3"), 3),
		row(ts(10, 0), costs.KindAllocation, "t1", "c4", sp("c4"), 4),
	}}
	r, err := shapeAllocation(p, res)
	if err != nil {
		t.Fatal(err)
	}
	g := longRows(t, r)[0]
	// Two clusters with the same name get the cluster ID; a cluster without a name keeps its ID.
	if g["prod (c1)"] != float64(1) || g["prod (c2)"] != float64(2) || g["dev"] != float64(3) || g["c4"] != float64(4) {
		t.Fatalf("row %v", g)
	}
}

func TestHandlerValuesClusterText(t *testing.T) {
	fc := &fakeCosts{values: []string{"c1", "c2"}, names: map[string]string{"t1/c1": "prod"}}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation/values"+rangeQuery+"&field=cluster", "one")
	if got := strings.TrimSpace(rec.Body.String()); got != `{"data":[{"value":"c1","text":"prod"},{"value":"c2","text":"c2"}]}` {
		t.Fatalf("body %s", got)
	}
}
