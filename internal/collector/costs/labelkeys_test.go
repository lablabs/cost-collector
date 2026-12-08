package costs

import (
	"strings"
	"testing"
	"time"
)

func TestBuildLabelKeysBindsInputs(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	q := LabelKeysQuery{Tenants: []string{"t-secret"}, From: from, To: from.Add(time.Hour), Clusters: []string{"c-secret"}, Namespaces: []string{"ns-secret"}}
	sql, params, err := buildLabelKeys("db", q)
	if err != nil {
		t.Fatalf("buildLabelKeys: %v", err)
	}
	wantBound(t, []string{sql}, params, "t-secret", "c-secret", "ns-secret")
	if strings.Count(sql, "{namespaces:Array(String)}") != 2 {
		t.Errorf("the namespace filter must be in the key query and in the total:\n%s", sql)
	}

	q.Namespaces = nil
	sql, params, err = buildLabelKeys("db", q)
	if err != nil {
		t.Fatalf("buildLabelKeys: %v", err)
	}
	if _, ok := params["namespaces"]; ok || strings.Contains(sql, "namespaces") {
		t.Errorf("no namespace filter expected:\n%s", sql)
	}
}

func TestBuildLabelKeysRejectsBadInput(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for name, q := range map[string]LabelKeysQuery{
		"no tenants": {From: from, To: from.Add(time.Hour)},
		"bad range":  {Tenants: []string{"t"}, From: from, To: from},
	} {
		if _, _, err := buildLabelKeys("db", q); err == nil {
			t.Errorf("%s: error = nil", name)
		}
	}
}

func TestBuildLabelKeysBindsFilter(t *testing.T) {
	from := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	q := LabelKeysQuery{Tenants: []string{"t"}, From: from, To: from.Add(time.Hour),
		Filter: Filter{{Key: GroupKey{Kind: GroupLabel, Key: "env-secret"}, Op: FilterEq, Values: []string{"prod-secret"}}}}
	sql, params, err := buildLabelKeys("db", q)
	if err != nil {
		t.Fatalf("buildLabelKeys: %v", err)
	}
	wantBound(t, []string{sql}, params, "env-secret", "prod-secret")
	if strings.Count(sql, "IN {vf0:Array(String)}") != 2 {
		t.Errorf("the filter must be in the key query and in the total:\n%s", sql)
	}
	q.Filter = Filter{{Key: GroupKey{Kind: GroupNodePool}, Op: FilterEq, Values: []string{"a"}}}
	if _, _, err := buildLabelKeys("db", q); err == nil {
		t.Error("node_pool clause: error = nil")
	}
}
