package costs

import (
	"context"
	"strings"
	"testing"
	"time"
)

// secretNodeQuery returns a node cost query where every input value contains the word "secret".
func secretNodeQuery() NodeCostQuery {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	return NodeCostQuery{
		Tenants: []string{"t-secret-1", "t-secret-2"},
		From:    from,
		To:      from.Add(time.Hour),
		Step:    30 * time.Minute,
		Aggregate: []GroupKey{
			{Kind: "cluster"}, {Kind: "node_pool"}, {Kind: "instance_type"}, {Kind: "capacity_type"},
			{Kind: "price_source"}, {Kind: "node"}, {Kind: "node_label", Key: "nl-secret'\"x"},
		},
		Clusters: []string{"c-secret"},
	}
}

func TestBuildNodeCostBindsInputs(t *testing.T) {
	q := secretNodeQuery()
	b, err := buildNodeCost("db", q)
	if err != nil {
		t.Fatalf("buildNodeCost: %v", err)
	}
	wantBound(t, []string{b.main, b.until}, b.params, "t-secret-1", "t-secret-2", "c-secret", "nl-secret'\"x")
	if got := b.params["step"]; got != int64(1800) {
		t.Fatalf("param step = %v, want 1800", got)
	}
	if !strings.Contains(b.main, "node_usage") {
		t.Fatalf("a node label key needs the node_usage join:\n%s", b.main)
	}
}

func TestBuildNodeCostJoinsLabelsOnlyWhenNeeded(t *testing.T) {
	q := secretNodeQuery()
	q.Aggregate = []GroupKey{{Kind: "cluster"}, {Kind: "instance_type"}}
	b, err := buildNodeCost("db", q)
	if err != nil {
		t.Fatalf("buildNodeCost: %v", err)
	}
	if strings.Contains(b.main, "node_usage") {
		t.Fatalf("no label key, but the SQL joins node_usage:\n%s", b.main)
	}
}

func TestBuildNodeCostRejectsBadInput(t *testing.T) {
	ok := secretNodeQuery()
	for name, mutate := range map[string]func(*NodeCostQuery){
		"no tenants":         func(q *NodeCostQuery) { q.Tenants = nil },
		"pod kind":           func(q *NodeCostQuery) { q.Aggregate = []GroupKey{{Kind: "namespace"}} },
		"label without key":  func(q *NodeCostQuery) { q.Aggregate = []GroupKey{{Kind: "node_label"}} },
		"key on node pool":   func(q *NodeCostQuery) { q.Aggregate = []GroupKey{{Kind: "node_pool", Key: "x"}} },
		"negative step":      func(q *NodeCostQuery) { q.Step = -time.Minute },
		"from not before to": func(q *NodeCostQuery) { q.To = q.From },
	} {
		t.Run(name, func(t *testing.T) {
			q := ok
			mutate(&q)
			if _, err := buildNodeCost("db", q); err == nil {
				t.Fatal("buildNodeCost: want an error")
			}
		})
	}
}

func TestBuildClusterNamesBindsTenants(t *testing.T) {
	sql, params, err := buildClusterNames("db", []string{"t-secret"})
	if err != nil {
		t.Fatalf("buildClusterNames: %v", err)
	}
	wantBound(t, []string{sql}, params, "t-secret")
	if _, _, err := buildClusterNames("db", nil); err == nil {
		t.Fatal("buildClusterNames without tenants: want an error")
	}
}

func TestNodeCostNoTenantsFailsBeforeSQL(t *testing.T) {
	q := secretNodeQuery()
	q.Tenants = nil
	if _, err := noDialStore(t).NodeCost(context.Background(), q); err == nil {
		t.Fatal("NodeCost: want an error")
	}
	if _, err := noDialStore(t).ClusterNames(context.Background(), nil); err == nil {
		t.Fatal("ClusterNames: want an error")
	}
}

func TestNodeOnly(t *testing.T) {
	for _, c := range []struct {
		keys []GroupKey
		ns   []string
		want bool
	}{
		{[]GroupKey{{Kind: "node_pool"}}, nil, true},
		{[]GroupKey{{Kind: "cluster"}, {Kind: "node_label", Key: "x"}}, nil, true},
		{[]GroupKey{{Kind: "cluster"}}, nil, false},
		{[]GroupKey{{Kind: "node_pool"}, {Kind: "label", Key: "app"}}, nil, false},
		{[]GroupKey{{Kind: "node_pool"}}, []string{"a"}, false},
	} {
		if got := NodeOnly(AllocationQuery{Aggregate: c.keys, Namespaces: c.ns}); got != c.want {
			t.Errorf("NodeOnly(%v, %v) = %v, want %v", c.keys, c.ns, got, c.want)
		}
	}
}

func TestBuildAllocationNodeKeysBound(t *testing.T) {
	q := secretQuery()
	q.Aggregate = append(q.Aggregate, GroupKey{Kind: "node_pool"}, GroupKey{Kind: "node_label", Key: "nl-secret"}, GroupKey{Kind: "instance_type"})
	b, err := buildAllocation("db", q)
	if err != nil {
		t.Fatalf("buildAllocation: %v", err)
	}
	wantBound(t, []string{b.main, b.gaps, b.until}, b.params, "nl-secret")
	if !strings.Contains(b.main, "node_usage") {
		t.Fatalf("node keys need the node_usage join:\n%s", b.main)
	}
}
