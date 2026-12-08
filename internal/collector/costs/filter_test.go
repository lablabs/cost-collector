package costs

import (
	"reflect"
	"strings"
	"testing"
)

func TestFilterSplit(t *testing.T) {
	ns := FilterClause{Key: GroupKey{Kind: GroupNamespace}, Op: FilterEq, Values: []string{"a"}}
	lbl := FilterClause{Key: GroupKey{Kind: GroupLabel, Key: "env"}, Op: FilterEq, Values: []string{"prod"}}
	pool := FilterClause{Key: GroupKey{Kind: GroupNodePool}, Op: FilterNe, Values: []string{""}}
	cl := FilterClause{Key: GroupKey{Kind: GroupCluster}, Op: FilterEq, Values: []string{"c1"}}
	f := Filter{ns, lbl, pool, cl}
	if got, want := f.Pod(), (Filter{ns, lbl}); !reflect.DeepEqual(got, want) {
		t.Errorf("Pod() = %v, want %v", got, want)
	}
	if got, want := f.Node(), (Filter{pool, cl}); !reflect.DeepEqual(got, want) {
		t.Errorf("Node() = %v, want %v", got, want)
	}
	if !f.Has(GroupNodePool) || f.Has(GroupWorkload) {
		t.Errorf("Has: node_pool %v, workload %v", f.Has(GroupNodePool), f.Has(GroupWorkload))
	}
}

func TestClauseSQLBindsValues(t *testing.T) {
	params := map[string]any{}
	c := FilterClause{Key: GroupKey{Kind: GroupLabel, Key: "team-secret"}, Op: FilterEq, Values: []string{`a"b`, ""}}
	sql, err := clauseSQL("pf", 0, c, "pu.x", params)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "{pf0:Array(String)}") || !strings.Contains(sql, "ifNull(pu.x, '') IN") {
		t.Errorf("sql = %s", sql)
	}
	if strings.Contains(sql, `a"b`) || strings.Contains(sql, "team-secret") {
		t.Errorf("value in SQL text: %s", sql)
	}
	if got := params["pf0"]; !reflect.DeepEqual(got, []string{`a"b`, ""}) {
		t.Errorf("params[pf0] = %v", got)
	}

	sql, err = clauseSQL("nf", 3, FilterClause{Key: GroupKey{Kind: GroupNodePool}, Op: FilterNe, Values: []string{""}}, "e", params)
	if err != nil {
		t.Fatal(err)
	}
	if sql != "ifNull(e, '') NOT IN {nf3:Array(String)}" {
		t.Errorf("sql = %s", sql)
	}
}

func TestPodKeyExprBindsKey(t *testing.T) {
	params := map[string]any{}
	e, err := podKeyExpr("pk0", GroupKey{Kind: GroupLabel, Key: "team-secret"}, params)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e, "team-secret") || params["pk0"] != "team-secret" {
		t.Errorf("expr %s, params %v", e, params)
	}
}

func TestClauseSQLAny(t *testing.T) {
	params := map[string]any{}
	sql, err := clauseSQL("pf", 0, FilterClause{Key: GroupKey{Kind: GroupNamespace}, Op: FilterEq, Values: []string{"x", FilterAny}}, "e", params)
	if err != nil {
		t.Fatal(err)
	}
	if sql != "true" || len(params) != 0 {
		t.Errorf("sql = %s, params = %v", sql, params)
	}
}

func TestClauseSQLRejects(t *testing.T) {
	for name, c := range map[string]FilterClause{
		"not any":   {Key: GroupKey{Kind: GroupNamespace}, Op: FilterNe, Values: []string{FilterAny}},
		"bad op":    {Key: GroupKey{Kind: GroupNamespace}, Op: "~:", Values: []string{"a"}},
		"no values": {Key: GroupKey{Kind: GroupNamespace}, Op: FilterEq},
	} {
		if _, err := clauseSQL("pf", 0, c, "e", map[string]any{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFilterSkipsAnyClauses(t *testing.T) {
	anyNS := FilterClause{Key: GroupKey{Kind: GroupNamespaceLabel, Key: "o"}, Op: FilterEq, Values: []string{FilterAny}}
	anyPool := FilterClause{Key: GroupKey{Kind: GroupNodePool}, Op: FilterEq, Values: []string{"a", FilterAny}}
	f := Filter{anyNS, anyPool}
	if len(f.Pod()) != 0 || len(f.Node()) != 0 || f.Has(GroupNamespaceLabel) || f.Has(GroupNodePool) {
		t.Fatalf("Pod %v, Node %v: a \"*\" clause must count as no clause", f.Pod(), f.Node())
	}
}
