package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// unallocatedSeries is the wide series name of the unallocated cost.
const unallocatedSeries = "__unallocated__"

// noValueSeries is the wide series name of a group value that is null.
const noValueSeries = "__none__"

// timeSeries is the wide series name of a group value "time"; the plain name is the time field.
const timeSeries = "__time__"

// modelInfo describes the cost model of an answer.
type modelInfo struct {
	Version           string `json:"version"`
	Basis             string `json:"basis"`
	ExcludeDaemonSets any    `json:"exclude_daemonsets"` // "all", "none" or the namespace list
	Idle              string `json:"idle"`
	Currency          string `json:"currency"`
}

// gapsInfo counts the data that the split cannot charge.
type gapsInfo struct {
	UnpricedNodes   int64 `json:"unpriced_nodes"`
	PodsWithoutNode int64 `json:"pods_without_node"`
}

// allocationResponse is the JSON body of the allocation endpoint.
type allocationResponse struct {
	Model     modelInfo `json:"model"`
	DataUntil *int64    `json:"data_until"` // epoch ms; null when no data
	Gaps      gapsInfo  `json:"gaps"`
	Data      any       `json:"data"` // []longRow or []map[string]any (wide)
}

// longRow is one row of the long format.
type longRow struct {
	Time        time.Time // zero for totals
	Step        time.Duration
	Start, End  time.Time // totals only
	Kind        string
	Tenant      string
	Cluster     string
	ClusterName string
	Keys        []costs.GroupKey
	Groups      []*string
	Cost        float64
	CostPerHour float64
	PodHours    float64
	Complete    bool
	totals      bool
	nodes       bool // a node cost row: node_hours instead of pod_hours, no pod fields
}

// MarshalJSON writes the row with one field per aggregate key, named as the key.
func (r longRow) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	put := func(name string, v any) error {
		val, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		n, _ := json.Marshal(name)
		b.Write(n)
		b.WriteByte(':')
		b.Write(val)
		return nil
	}
	fields := []struct {
		name string
		v    any
		skip bool
	}{
		{"time", r.Time.UnixMilli(), r.totals},
		{"step", formatStep(r.Step), r.totals},
		{"start", r.Start.UnixMilli(), !r.totals},
		{"end", r.End.UnixMilli(), !r.totals},
		{"kind", r.Kind, false},
		{"tenant", r.Tenant, false},
		{"cluster", r.Cluster, false},
		{"cluster_name", r.ClusterName, false},
	}
	for _, f := range fields {
		if f.skip {
			continue
		}
		if err := put(f.name, f.v); err != nil {
			return nil, err
		}
	}
	for i, k := range r.Keys {
		if k.Kind == costs.GroupCluster {
			continue // same value as the cluster field
		}
		if err := put(keyName(k), r.Groups[i]); err != nil {
			return nil, err
		}
	}
	type field struct {
		name string
		v    any
	}
	tail := []field{
		{"cost", r.Cost}, {"cost_per_hour", r.CostPerHour}, {"pod_hours", r.PodHours}, {"complete", r.Complete},
		{"cpu_cost", nil}, {"ram_cost", nil}, {"idle_cost", nil}, {"efficiency", nil},
	}
	if r.nodes {
		tail = []field{{"cost", r.Cost}, {"cost_per_hour", r.CostPerHour}, {"node_hours", r.PodHours}, {"complete", r.Complete}}
	}
	for _, f := range tail {
		if err := put(f.name, f.v); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// keyName returns the JSON field name of an aggregate key.
func keyName(k costs.GroupKey) string {
	if k.Key == "" {
		return k.Kind
	}
	return k.Kind + ":" + k.Key
}

// formatStep writes a step in the short form of the spec: 15m, 1h, 1d.
func formatStep(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	}
	return strconv.FormatInt(int64(d/time.Second), 10) + "s"
}

// series identifies one row group over all buckets: kind, tenant, cluster and the group values.
type series struct {
	kind, tenant, cluster string
	groups                []*string
	key                   string
}

// seriesKey builds the map key of a series; a null group value differs from an empty string.
func seriesKey(r costs.AllocationRow) string {
	var sb strings.Builder
	sb.WriteString(r.Kind)
	sb.WriteByte(0)
	sb.WriteString(r.Tenant)
	sb.WriteByte(0)
	sb.WriteString(r.Cluster)
	for _, g := range r.Groups {
		sb.WriteByte(0)
		if g == nil {
			sb.WriteByte(1)
		} else {
			sb.WriteByte(2)
			sb.WriteString(*g)
		}
	}
	return sb.String()
}

// shapeAllocation turns the result of the allocation query into the response of the endpoint.
func shapeAllocation(p allocationParams, res costs.AllocationResult) (allocationResponse, error) {
	q := p.Query
	if p.Format == "wide" && q.Step == 0 {
		return allocationResponse{}, errors.New("format=wide needs step")
	}
	basis := "pod_run_time"
	if p.Nodes {
		basis = "node_run_time"
	}
	resp := allocationResponse{
		Model: modelInfo{
			Version: "v1", Basis: basis, ExcludeDaemonSets: excludeInfo(q.ExcludeDaemonSets),
			Idle: "not_provided", Currency: "USD",
		},
		Gaps: gapsInfo{UnpricedNodes: res.Gaps.UnpricedNodes, PodsWithoutNode: res.Gaps.PodsWithoutNode},
	}
	var latest time.Time
	for _, t := range res.DataUntil {
		if t.After(latest) {
			latest = t
		}
	}
	if len(res.DataUntil) > 0 {
		ms := latest.UnixMilli()
		resp.DataUntil = &ms
	}

	rows := buildLongRows(p, res)
	if p.Format == "wide" {
		resp.Data = wideData(p, rows)
	} else {
		resp.Data = rows
	}
	return resp, nil
}

// excludeInfo returns the model value of a DaemonSet rule: "all", "none" or the namespace list.
func excludeInfo(r costs.DaemonSetRule) any {
	switch {
	case r.All:
		return "all"
	case len(r.Namespaces) == 0:
		return "none"
	}
	return r.Namespaces
}

// buildLongRows fills the empty buckets with zero rows, computes the derived fields and sorts the rows.
func buildLongRows(p allocationParams, res costs.AllocationResult) []longRow {
	q := p.Query
	from, to := q.From.UTC(), q.To.UTC()
	if q.Step > 0 {
		from, to = alignRange(from, to, q.Step)
	}
	hours := q.Step.Hours()
	if q.Step == 0 {
		hours = to.Sub(from).Hours()
	}

	// cells holds the cost of each series in each bucket (bucket start in Unix seconds; 0 for totals).
	type cell struct{ cost, podHours float64 }
	var order []series
	byKey := map[string]int{}
	cells := map[string]map[int64]cell{}
	for _, r := range res.Rows {
		k := seriesKey(r)
		if _, ok := byKey[k]; !ok {
			byKey[k] = len(order)
			order = append(order, series{kind: r.Kind, tenant: r.Tenant, cluster: r.Cluster, groups: r.Groups, key: k})
			cells[k] = map[int64]cell{}
		}
		var b int64
		if q.Step > 0 {
			b = r.Bucket.Unix()
		}
		c := cells[k][b]
		c.cost += r.Cost
		c.podHours += r.PodHours
		cells[k][b] = c
	}

	rows := make([]longRow, 0, len(res.Rows))
	for _, s := range order {
		mk := func(bucket time.Time, c cell) longRow {
			row := longRow{
				Kind: s.kind, Tenant: s.tenant, Cluster: s.cluster, ClusterName: clusterName(p.Names, s.tenant, s.cluster),
				Keys: q.Aggregate, Groups: s.groups, Cost: c.cost, PodHours: c.podHours, nodes: p.Nodes,
			}
			if hours > 0 {
				row.CostPerHour = c.cost / hours
			}
			until, known := res.DataUntil[s.tenant+"/"+s.cluster]
			if q.Step > 0 {
				row.Time, row.Step = bucket, q.Step
				row.Complete = known && !bucket.Add(q.Step).After(until)
			} else {
				row.totals, row.Start, row.End = true, from, to
				row.Complete = known && !to.After(until)
			}
			return row
		}
		if q.Step == 0 {
			rows = append(rows, mk(time.Time{}, cells[s.key][0]))
			continue
		}
		for t := from; t.Before(to); t = t.Add(q.Step) {
			rows = append(rows, mk(t, cells[s.key][t.Unix()]))
		}
	}
	slices.SortStableFunc(rows, compareRows)
	return rows
}

// kindRank orders the kinds: allocation before unallocated.
func kindRank(kind string) int {
	if kind == costs.KindAllocation {
		return 0
	}
	return 1
}

// compareRows orders rows by time, kind, tenant, cluster and group values; a null value is last.
func compareRows(a, b longRow) int {
	if c := a.Time.Compare(b.Time); c != 0 {
		return c
	}
	if c := cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Tenant, b.Tenant); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Cluster, b.Cluster); c != 0 {
		return c
	}
	for i := range a.Groups {
		x, y := a.Groups[i], b.Groups[i]
		switch {
		case x == nil && y == nil:
		case x == nil:
			return 1
		case y == nil:
			return -1
		default:
			if c := cmp.Compare(*x, *y); c != 0 {
				return c
			}
		}
	}
	return 0
}

// wideData pivots the long rows to one object per bucket with one field per series.
// Rows of one series name add up, for example one namespace in two clusters.
func wideData(p allocationParams, rows []longRow) []map[string]any {
	tenants := map[string]bool{}
	for _, r := range rows {
		tenants[r.Tenant] = true
	}
	prefix := len(tenants) > 1
	display := clusterDisplay(p.Names, rows)
	out := []map[string]any{}
	byTime := map[int64]map[string]any{}
	names := map[string]bool{}
	for _, r := range rows {
		name := seriesName(r, prefix, display)
		names[name] = true
		ms := r.Time.UnixMilli()
		obj, ok := byTime[ms]
		if !ok {
			obj = map[string]any{"time": ms}
			byTime[ms] = obj
			out = append(out, obj)
		}
		v := r.CostPerHour
		if p.Metric == "cost" {
			v = r.Cost
		}
		cur, _ := obj[name].(float64)
		obj[name] = cur + v
	}
	for _, obj := range out {
		for n := range names {
			if _, ok := obj[n]; !ok {
				obj[n] = float64(0)
			}
		}
	}
	return out
}

// clusterName returns the name of a cluster, or its ID when the agent sends no name.
func clusterName(names map[string]string, tenant, cluster string) string {
	if n := names[tenant+"/"+cluster]; n != "" {
		return n
	}
	return cluster
}

// clusterDisplay returns the series name of each cluster of the rows, by tenant + "/" + cluster ID.
// It is the cluster name; when two clusters of the rows share a name, the name gets the first 8 characters of the ID.
func clusterDisplay(names map[string]string, rows []longRow) map[string]string {
	ids := map[string]map[string]bool{} // name -> tenant/cluster keys
	for _, r := range rows {
		n := clusterName(names, r.Tenant, r.Cluster)
		if ids[n] == nil {
			ids[n] = map[string]bool{}
		}
		ids[n][r.Tenant+"/"+r.Cluster] = true
	}
	out := map[string]string{}
	for _, r := range rows {
		k := r.Tenant + "/" + r.Cluster
		n := clusterName(names, r.Tenant, r.Cluster)
		if len(ids[n]) > 1 && n != r.Cluster {
			n += " (" + r.Cluster[:min(8, len(r.Cluster))] + ")"
		}
		out[k] = n
	}
	return out
}

// seriesName returns the wide series name of a row: the group values joined with "/", with the tenant first when prefix is set.
// A cluster group value is the display name of the cluster.
func seriesName(r longRow, prefix bool, display map[string]string) string {
	var name string
	if r.Kind == costs.KindUnallocated {
		name = unallocatedSeries
	} else {
		parts := make([]string, len(r.Groups))
		for i, g := range r.Groups {
			switch {
			case g == nil:
				parts[i] = noValueSeries
			case r.Keys[i].Kind == costs.GroupCluster && display[r.Tenant+"/"+*g] != "":
				parts[i] = display[r.Tenant+"/"+*g]
			default:
				parts[i] = *g
			}
		}
		name = strings.Join(parts, "/")
	}
	if prefix {
		return r.Tenant + "/" + name
	}
	if name == "time" {
		return timeSeries
	}
	return name
}
