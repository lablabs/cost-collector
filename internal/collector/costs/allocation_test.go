package costs

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

// secretQuery returns a query where every input value contains the word "secret".
func secretQuery() AllocationQuery {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	return AllocationQuery{
		Tenants: []string{"t-secret-1", "t-secret-2"},
		From:    from,
		To:      from.Add(time.Hour),
		Step:    30 * time.Minute,
		Aggregate: []GroupKey{
			{Kind: "cluster"}, {Kind: "namespace"}, {Kind: "workload"},
			{Kind: "label", Key: "lbl-secret'\"x"}, {Kind: "namespace_label", Key: "nslbl-secret"},
		},
		Clusters:          []string{"c-secret"},
		Namespaces:        []string{"ns-secret"},
		ExcludeDaemonSets: DaemonSetRule{Namespaces: []string{"dsns-secret"}},
	}
}

// paramValues returns all string values of the params, with the array elements.
func paramValues(params map[string]any) []string {
	var out []string
	for _, v := range params {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case []string:
			out = append(out, v...)
		}
	}
	return out
}

// wantBound fails when a SQL text holds the word "secret" or when the params miss a value.
func wantBound(t *testing.T, sqls []string, params map[string]any, values ...string) {
	t.Helper()
	for _, s := range sqls {
		if strings.Contains(s, "secret") {
			t.Fatalf("SQL holds an input value:\n%s", s)
		}
	}
	got := paramValues(params)
	for _, v := range values {
		found := false
		for _, g := range got {
			if g == v {
				found = true
			}
		}
		if !found {
			t.Fatalf("params %v miss %q", params, v)
		}
	}
}

func TestBuildAllocationBindsInputs(t *testing.T) {
	q := secretQuery()
	b, err := buildAllocation("db", q)
	if err != nil {
		t.Fatalf("buildAllocation: %v", err)
	}
	wantBound(t, []string{b.main, b.gaps, b.until}, b.params,
		"t-secret-1", "t-secret-2", "c-secret", "ns-secret", "lbl-secret'\"x", "nslbl-secret", "dsns-secret")
	if got, ok := b.params["from"].(time.Time); !ok || !got.Equal(q.From) {
		t.Fatalf("param from = %v, want %v", b.params["from"], q.From)
	}
	if got, ok := b.params["to"].(time.Time); !ok || !got.Equal(q.To) {
		t.Fatalf("param to = %v, want %v", b.params["to"], q.To)
	}
	if got := b.params["step"]; got != int64(1800) {
		t.Fatalf("param step = %v, want 1800", got)
	}
}

func TestBuildValuesBindsInputs(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for _, f := range []GroupKey{
		{Kind: "cluster"}, {Kind: "namespace"}, {Kind: "workload"}, {Kind: "label"},
		{Kind: "label", Key: "lbl-secret"}, {Kind: "namespace_label"}, {Kind: "namespace_label", Key: "lbl-secret"},
	} {
		sql, params, err := buildValues("db", ValuesQuery{
			Tenants: []string{"t-secret"}, From: from, To: from.Add(time.Hour), Field: f, Clusters: []string{"c-secret"},
		})
		if err != nil {
			t.Fatalf("buildValues(%v): %v", f, err)
		}
		want := []string{"t-secret", "c-secret"}
		if f.Key != "" {
			want = append(want, f.Key)
		}
		wantBound(t, []string{sql}, params, want...)
	}
}

func TestBuildAllocationRejectsBadInput(t *testing.T) {
	ok := secretQuery()
	for name, mutate := range map[string]func(*AllocationQuery){
		"no tenants":         func(q *AllocationQuery) { q.Tenants = nil },
		"unknown kind":       func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "pod"}} },
		"label without key":  func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "label"}} },
		"nslabel no key":     func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "namespace_label"}} },
		"key on cluster":     func(q *AllocationQuery) { q.Aggregate = []GroupKey{{Kind: "cluster", Key: "x"}} },
		"negative step":      func(q *AllocationQuery) { q.Step = -time.Minute },
		"sub-second step":    func(q *AllocationQuery) { q.Step = time.Millisecond },
		"from not before to": func(q *AllocationQuery) { q.To = q.From },
	} {
		t.Run(name, func(t *testing.T) {
			q := ok
			mutate(&q)
			if _, err := buildAllocation("db", q); err == nil {
				t.Fatal("buildAllocation: want an error")
			}
		})
	}
}

func TestBuildValuesRejectsBadInput(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for name, q := range map[string]ValuesQuery{
		"no tenants":   {From: from, To: from.Add(time.Hour), Field: GroupKey{Kind: "namespace"}},
		"unknown kind": {Tenants: []string{"t1"}, From: from, To: from.Add(time.Hour), Field: GroupKey{Kind: "pod"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := buildValues("db", q); err == nil {
				t.Fatal("buildValues: want an error")
			}
		})
	}
}

// noDialStore returns a store that fails the test when it connects.
func noDialStore(t *testing.T) *Store {
	t.Helper()
	s := New(store.Config{Database: "db"}, logr.Discard())
	s.lazy.Dial = func(context.Context) (driver.Conn, error) {
		t.Fatal("the store connected to ClickHouse")
		return nil, nil
	}
	return s
}

func TestAllocationNoTenantsFailsBeforeSQL(t *testing.T) {
	q := secretQuery()
	q.Tenants = nil
	if _, err := noDialStore(t).Allocation(context.Background(), q); err == nil {
		t.Fatal("Allocation: want an error")
	}
}

func TestValuesNoTenantsFailsBeforeSQL(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	_, err := noDialStore(t).Values(context.Background(), ValuesQuery{From: from, To: from.Add(time.Hour), Field: GroupKey{Kind: "namespace"}})
	if err == nil {
		t.Fatal("Values: want an error")
	}
}

func TestBuildAllocationDaemonSetRule(t *testing.T) {
	for name, tc := range map[string]struct {
		rule    DaemonSetRule
		want    string
		wantArr []string
	}{
		"all":        {DaemonSetRule{All: true}, "workload_kind = 'DaemonSet'", nil},
		"none":       {DaemonSetRule{}, "", nil},
		"namespaces": {DaemonSetRule{Namespaces: []string{"kube-system"}}, "{ds_namespaces:Array(String)}", []string{"kube-system"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := secretQuery()
			q.ExcludeDaemonSets = tc.rule
			b, err := buildAllocation("db", q)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && !strings.Contains(b.main, tc.want) {
				t.Fatalf("SQL misses %q:\n%s", tc.want, b.main)
			}
			if tc.want == "" && strings.Contains(b.main, "'DaemonSet'") {
				t.Fatalf("rule none: SQL leaves out DaemonSets:\n%s", b.main)
			}
			if got, _ := b.params["ds_namespaces"].([]string); !reflect.DeepEqual(got, tc.wantArr) {
				t.Fatalf("ds_namespaces = %v, want %v", got, tc.wantArr)
			}
		})
	}
}

func TestBuildAllocationBindsFilter(t *testing.T) {
	q := secretQuery()
	q.Filter = Filter{
		{Key: GroupKey{Kind: GroupLabel, Key: "fk-secret"}, Op: FilterEq, Values: []string{"prod-secret"}},
		{Key: GroupKey{Kind: GroupNodeLabel, Key: "nk-secret"}, Op: FilterNe, Values: []string{"pool-secret"}},
	}
	b, err := buildAllocation("db", q)
	if err != nil {
		t.Fatalf("buildAllocation: %v", err)
	}
	wantBound(t, []string{b.main, b.gaps, b.until}, b.params, "fk-secret", "prod-secret", "nk-secret", "pool-secret")
}

func TestBuildNodeCostBindsFilter(t *testing.T) {
	q := secretQuery()
	b, err := buildNodeCost("db", NodeCostQuery{
		Tenants: q.Tenants, From: q.From, To: q.To, Aggregate: []GroupKey{{Kind: GroupNodePool}},
		Filter: Filter{{Key: GroupKey{Kind: GroupNodeLabel, Key: "nk-secret"}, Op: FilterEq, Values: []string{"pool-secret"}}},
	})
	if err != nil {
		t.Fatalf("buildNodeCost: %v", err)
	}
	wantBound(t, []string{b.main, b.gaps, b.until}, b.params, "nk-secret", "pool-secret")
}

func TestNodeOnlyWithPodFilter(t *testing.T) {
	q := AllocationQuery{Aggregate: []GroupKey{{Kind: GroupNodePool}}}
	if !NodeOnly(q) {
		t.Fatal("NodeOnly = false without a filter")
	}
	q.Filter = Filter{{Key: GroupKey{Kind: GroupNodePool}, Op: FilterEq, Values: []string{"a"}}}
	if !NodeOnly(q) {
		t.Fatal("NodeOnly = false with a node clause")
	}
	q.Filter = append(q.Filter, FilterClause{Key: GroupKey{Kind: GroupLabel, Key: "env"}, Op: FilterEq, Values: []string{"a"}})
	if NodeOnly(q) {
		t.Fatal("NodeOnly = true with a pod clause")
	}
}

func TestBuildValuesBindsFilter(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	f := Filter{
		{Key: GroupKey{Kind: GroupLabel, Key: "env-secret"}, Op: FilterEq, Values: []string{"prod-secret"}},
		{Key: GroupKey{Kind: GroupCluster}, Op: FilterNe, Values: []string{"cl-secret"}},
	}
	sql, params, err := buildValues("db", ValuesQuery{Tenants: []string{"t"}, From: from, To: from.Add(time.Hour), Field: GroupKey{Kind: GroupNamespace}, Filter: f})
	if err != nil {
		t.Fatalf("buildValues: %v", err)
	}
	wantBound(t, []string{sql}, params, "env-secret", "prod-secret", "cl-secret")

	nsf := Filter{
		{Key: GroupKey{Kind: GroupNamespace}, Op: FilterEq, Values: []string{"ns-secret"}},
		{Key: GroupKey{Kind: GroupCluster}, Op: FilterEq, Values: []string{"cl-secret"}},
	}
	sql, params, err = buildValues("db", ValuesQuery{Tenants: []string{"t"}, From: from, To: from.Add(time.Hour), Field: GroupKey{Kind: GroupNamespaceLabel, Key: "owner"}, Filter: nsf})
	if err != nil {
		t.Fatalf("buildValues namespace_label: %v", err)
	}
	wantBound(t, []string{sql}, params, "ns-secret", "cl-secret")
	if !strings.Contains(sql, "i.namespace") {
		t.Errorf("namespace clause must read namespace_info:\n%s", sql)
	}
}

func TestBuildValuesRejectsFilterKey(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for name, q := range map[string]ValuesQuery{
		"node key": {Field: GroupKey{Kind: GroupNamespace}, Filter: Filter{{Key: GroupKey{Kind: GroupNodePool}, Op: FilterEq, Values: []string{"a"}}}},
		"namespace_label key": {Field: GroupKey{Kind: GroupNamespace},
			Filter: Filter{{Key: GroupKey{Kind: GroupNamespaceLabel, Key: "o"}, Op: FilterEq, Values: []string{"a"}}}},
		"label on namespace_info": {Field: GroupKey{Kind: GroupNamespaceLabel, Key: "o"},
			Filter: Filter{{Key: GroupKey{Kind: GroupLabel, Key: "env"}, Op: FilterEq, Values: []string{"a"}}}},
	} {
		q.Tenants, q.From, q.To = []string{"t"}, from, from.Add(time.Hour)
		if _, _, err := buildValues("db", q); err == nil {
			t.Errorf("%s: error = nil", name)
		}
	}
}

func TestNodeOnlyWithAnyPodClause(t *testing.T) {
	q := AllocationQuery{
		Aggregate: []GroupKey{{Kind: GroupCluster}, {Kind: GroupNodePool}},
		Filter:    Filter{{Key: GroupKey{Kind: GroupLabel, Key: "env"}, Op: FilterEq, Values: []string{"prod", FilterAny}}},
	}
	if !NodeOnly(q) {
		t.Fatal(`NodeOnly = false with a label clause "*": the clause does nothing`)
	}
}
