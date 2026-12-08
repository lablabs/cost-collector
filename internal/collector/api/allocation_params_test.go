package api

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

func q(s string) url.Values {
	v, err := url.ParseQuery(s)
	if err != nil {
		panic(err)
	}
	return v
}

const base = "from=1733565600000&to=1733572800000"

func TestParseTime(t *testing.T) {
	a, err := parseAllocationParams(q("from=1733565600000&to=1733572800000"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseAllocationParams(q("from=2024-12-07T10:00:00Z&to=2024-12-07T12:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Query.From.Equal(b.Query.From) || !a.Query.To.Equal(b.Query.To) {
		t.Fatalf("ms %v..%v differs from RFC3339 %v..%v", a.Query.From, a.Query.To, b.Query.From, b.Query.To)
	}
	if a.Query.From.UnixMilli() != 1733565600000 {
		t.Fatalf("from = %d", a.Query.From.UnixMilli())
	}
	if _, err := parseAllocationParams(q("to=1733572800000")); err == nil || err.Error() != "from is required" {
		t.Fatalf("missing from: %v", err)
	}
	if _, err := parseAllocationParams(q("from=1733565600000")); err == nil || err.Error() != "to is required" {
		t.Fatalf("missing to: %v", err)
	}
	if _, err := parseAllocationParams(q("from=1733572800000&to=1733565600000")); err == nil {
		t.Fatal("from after to: want error")
	}
	if _, err := parseAllocationParams(q("from=1733565600000&to=1733565600000")); err == nil {
		t.Fatal("from equal to: want error")
	}
	if _, err := parseAllocationParams(q("from=yesterday&to=1733565600000")); err == nil {
		t.Fatal("bad time: want error")
	}
}

func TestParseStep(t *testing.T) {
	cases := map[string]time.Duration{
		"30s": 15 * time.Minute,
		"2m":  15 * time.Minute,
		"1h":  time.Hour,
		"20m": 30 * time.Minute,
		"1d":  24 * time.Hour,
		"1w":  7 * 24 * time.Hour,
		"90m": 90 * time.Minute,
	}
	for in, want := range cases {
		p, err := parseAllocationParams(q(base + "&step=" + in))
		if err != nil {
			t.Fatalf("step %s: %v", in, err)
		}
		if p.Query.Step != want {
			t.Errorf("step %s = %s, want %s", in, p.Query.Step, want)
		}
	}
	for _, bad := range []string{"bad", "0s", "-1h", "1x"} {
		if _, err := parseAllocationParams(q(base + "&step=" + bad)); err == nil {
			t.Errorf("step %s: want error", bad)
		}
	}
	p, err := parseAllocationParams(q(base))
	if err != nil || p.Query.Step != 0 {
		t.Fatalf("absent step = %v, %v", p.Query.Step, err)
	}
}

func TestParseAlignsRange(t *testing.T) {
	p, err := parseAllocationParams(q("from=2024-12-07T10:20:00Z&to=2024-12-07T11:10:00Z&step=1h"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2024, 12, 7, 10, 0, 0, 0, time.UTC); !p.Query.From.Equal(want) {
		t.Errorf("from = %v, want %v", p.Query.From, want)
	}
	if want := time.Date(2024, 12, 7, 12, 0, 0, 0, time.UTC); !p.Query.To.Equal(want) {
		t.Errorf("to = %v, want %v", p.Query.To, want)
	}
	p, err = parseAllocationParams(q("from=2024-12-07T10:20:00Z&to=2024-12-07T11:10:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2024, 12, 7, 10, 20, 0, 0, time.UTC); !p.Query.From.Equal(want) {
		t.Errorf("totals from = %v, want %v", p.Query.From, want)
	}
}

func TestRoundStep(t *testing.T) {
	cases := []struct{ step, window, want time.Duration }{
		{15 * time.Minute, time.Hour, time.Hour},
		{time.Hour, 15 * time.Minute, time.Hour},
		{20 * time.Minute, 0, 30 * time.Minute},
		{0, time.Hour, 0},
		{15 * time.Minute, 20 * time.Minute, 30 * time.Minute},
	}
	for _, c := range cases {
		if got := roundStep(c.step, c.window); got != c.want {
			t.Errorf("roundStep(%s, %s) = %s, want %s", c.step, c.window, got, c.want)
		}
	}
}

func TestParseAggregate(t *testing.T) {
	p, err := parseAllocationParams(q(base + "&aggregate=namespace,label:app.kubernetes.io/name"))
	if err != nil {
		t.Fatal(err)
	}
	want := []costs.GroupKey{{Kind: costs.GroupNamespace}, {Kind: costs.GroupLabel, Key: "app.kubernetes.io/name"}}
	if !reflect.DeepEqual(p.Query.Aggregate, want) {
		t.Fatalf("aggregate = %v, want %v", p.Query.Aggregate, want)
	}
	p, err = parseAllocationParams(q(base + "&aggregate=workload,namespace_label:team,cluster"))
	if err != nil || len(p.Query.Aggregate) != 3 || p.Query.Aggregate[1] != (costs.GroupKey{Kind: costs.GroupNamespaceLabel, Key: "team"}) {
		t.Fatalf("aggregate = %v, %v", p.Query.Aggregate, err)
	}
	for _, bad := range []string{"label:", "foo", "namespace,namespace", "namespace_label:", "namespace:x", ","} {
		if _, err := parseAllocationParams(q(base + "&aggregate=" + bad)); err == nil {
			t.Errorf("aggregate %q: want error", bad)
		}
	}
	p, err = parseAllocationParams(q(base))
	if err != nil || !reflect.DeepEqual(p.Query.Aggregate, []costs.GroupKey{{Kind: costs.GroupCluster}}) {
		t.Fatalf("default aggregate = %v, %v", p.Query.Aggregate, err)
	}
}

func TestParseExcludeDaemonSets(t *testing.T) {
	cases := map[string]costs.DaemonSetRule{
		"":                         {All: true},
		"&exclude_daemonsets=all":  {All: true},
		"&exclude_daemonsets=none": {},
		"&exclude_daemonsets=kube-system,logging": {Namespaces: []string{"kube-system", "logging"}},
	}
	for in, want := range cases {
		p, err := parseAllocationParams(q(base + in))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if !reflect.DeepEqual(p.Query.ExcludeDaemonSets, want) {
			t.Errorf("%q = %+v, want %+v", in, p.Query.ExcludeDaemonSets, want)
		}
	}
}

func TestParseFilters(t *testing.T) {
	p, err := parseAllocationParams(q(base + "&cluster=a&cluster=b,c&namespace=x&namespace=y,z"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(p.Query.Clusters, want) {
		t.Errorf("clusters = %v, want %v", p.Query.Clusters, want)
	}
	if want := []string{"x", "y", "z"}; !reflect.DeepEqual(p.Query.Namespaces, want) {
		t.Errorf("namespaces = %v, want %v", p.Query.Namespaces, want)
	}
	p, err = parseAllocationParams(q(base))
	if err != nil || len(p.Query.Clusters) != 0 || len(p.Query.Namespaces) != 0 {
		t.Fatalf("default filters = %v %v, %v", p.Query.Clusters, p.Query.Namespaces, err)
	}
}

func TestParseFormatAndMetric(t *testing.T) {
	p, err := parseAllocationParams(q(base))
	if err != nil || p.Format != "long" || p.Metric != "cost_per_hour" {
		t.Fatalf("defaults = %q %q, %v", p.Format, p.Metric, err)
	}
	p, err = parseAllocationParams(q(base + "&format=wide&metric=cost&step=1h"))
	if err != nil || p.Format != "wide" || p.Metric != "cost" {
		t.Fatalf("wide = %q %q, %v", p.Format, p.Metric, err)
	}
	for _, bad := range []string{"&format=csv", "&metric=bad"} {
		if _, err := parseAllocationParams(q(base + bad)); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestParseTenantRejected(t *testing.T) {
	_, err := parseAllocationParams(q(base + "&tenant=t1"))
	if err == nil || err.Error() != "tenant is not a parameter; the token selects the tenants" {
		t.Fatalf("err = %v", err)
	}
	if _, err := parseValuesParams(q(base + "&field=cluster&tenant=t1")); err == nil {
		t.Fatal("values: want tenant error")
	}
}

func TestTooManyBuckets(t *testing.T) {
	_, err := parseAllocationParams(q("from=2024-01-01T00:00:00Z&to=2025-01-01T00:00:00Z&step=15m"))
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "1h0m0s") {
		t.Fatalf("error does not name the smallest step 1h: %v", err)
	}
	if _, err := parseAllocationParams(q("from=2024-01-01T00:00:00Z&to=2025-01-01T00:00:00Z&step=1h")); err != nil {
		t.Fatalf("1h step: %v", err)
	}
}

func TestParseValuesParams(t *testing.T) {
	v, err := parseValuesParams(q(base + "&field=label:app&cluster=a,b"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Field != (costs.GroupKey{Kind: costs.GroupLabel, Key: "app"}) || !reflect.DeepEqual(v.Clusters, []string{"a", "b"}) {
		t.Fatalf("values = %+v", v)
	}
	v, err = parseValuesParams(q(base + "&field=label"))
	if err != nil || v.Field != (costs.GroupKey{Kind: costs.GroupLabel}) {
		t.Fatalf("label keys = %+v, %v", v.Field, err)
	}
	for _, bad := range []string{"", "&field=foo", "&field=label:"} {
		if _, err := parseValuesParams(q(base + bad)); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	if _, err := parseValuesParams(q("field=cluster&to=1733572800000")); err == nil {
		t.Error("missing from: want error")
	}
}

func TestParseStepBounds(t *testing.T) {
	for _, ok := range []string{"366d", "52w", "8784h"} {
		if _, err := parseAllocationParams(q(base + "&step=" + ok)); err != nil && strings.Contains(err.Error(), "at most") {
			t.Errorf("step %s: %v", ok, err)
		}
	}
	for _, bad := range []string{"367d", "53w", "9999999999d", "9999999999w", "2562047h", "9999999999999999d", "9223372036854775807w", "9223372036854775807d"} {
		_, err := parseAllocationParams(q(base + "&step=" + bad))
		if err == nil || !strings.Contains(err.Error(), "at most 366d") {
			t.Errorf("step %s: err = %v, want at most 366d", bad, err)
		}
	}
}

func TestParseAllocationParamsFilter(t *testing.T) {
	p, err := parseAllocationParams(q(base + "&filter=" + url.QueryEscape(`label[env]:"prod"+node_pool:"big"`)))
	if err != nil {
		t.Fatal(err)
	}
	want := costs.Filter{
		{Key: costs.GroupKey{Kind: "label", Key: "env"}, Op: ":", Values: []string{"prod"}},
		{Key: costs.GroupKey{Kind: "node_pool"}, Op: ":", Values: []string{"big"}},
	}
	if !reflect.DeepEqual(p.Query.Filter, want) {
		t.Fatalf("filter %#v", p.Query.Filter)
	}
	if _, err := parseAllocationParams(q(base + "&filter=" + url.QueryEscape(`namespace:a`))); err == nil || !strings.Contains(err.Error(), "quoted value") {
		t.Fatalf("bad filter: %v", err)
	}
}

func TestParseValuesParamsFilter(t *testing.T) {
	v, err := parseValuesParams(q(base + "&field=label:team&filter=" + url.QueryEscape(`label[env]:"prod"+cluster:"c1"`)))
	if err != nil || len(v.Filter) != 2 {
		t.Fatalf("filter %v, err %v", v.Filter, err)
	}
	for in, want := range map[string]string{
		"field=label:team&filter=" + url.QueryEscape(`node_pool:"big"`):           `filter key "node_pool" is not supported on this endpoint yet`,
		"field=namespace&filter=" + url.QueryEscape(`namespace_label[owner]:"a"`): `filter key "namespace_label[owner]" is not supported on this endpoint yet`,
		"field=namespace_label:owner&filter=" + url.QueryEscape(`label[env]:"a"`): `filter key "label[env]" is not supported on this endpoint yet`,
		"field=namespace_label:owner&filter=" + url.QueryEscape(`workload:"a"`):   `filter key "workload" is not supported on this endpoint yet`,
	} {
		if _, err := parseValuesParams(q(base + "&" + in)); err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %s", in, err, want)
		}
	}
	if v, err := parseValuesParams(q(base + "&field=namespace_label:owner&filter=" + url.QueryEscape(`namespace:"a"+cluster:"c"`))); err != nil || len(v.Filter) != 2 {
		t.Fatalf("namespace_label with namespace and cluster: %v %v", v.Filter, err)
	}
}

func TestParseLabelKeysParamsFilter(t *testing.T) {
	k, err := parseLabelKeysParams(q(base + "&filter=" + url.QueryEscape(`label[env]:"prod"`)))
	if err != nil || len(k.Filter) != 1 {
		t.Fatalf("filter %v, err %v", k.Filter, err)
	}
	if _, err := parseLabelKeysParams(q(base + "&filter=" + url.QueryEscape(`namespace_label[owner]:"a"`))); err == nil ||
		err.Error() != `filter key "namespace_label[owner]" is not supported on this endpoint yet` {
		t.Fatalf("error %v", err)
	}
}

func TestParseAllocationParamsRepeatedFilter(t *testing.T) {
	p, err := parseAllocationParams(q(base + "&filter=" + url.QueryEscape(`namespace:"a"`) + "&filter=&filter=" + url.QueryEscape(`node_pool:"b"`)))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Query.Filter) != 2 || p.Query.Filter[1].Key.Kind != "node_pool" {
		t.Fatalf("filter %#v, want both clauses (AND)", p.Query.Filter)
	}
}
