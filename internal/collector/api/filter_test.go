package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// cl returns a filter clause for the tests.
func cl(kind, key, op string, values ...string) costs.FilterClause {
	return costs.FilterClause{Key: costs.GroupKey{Kind: kind, Key: key}, Op: op, Values: values}
}

func TestParseFilter(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want costs.Filter
	}{
		"empty":        {"", nil},
		"values":       {`namespace:"a","b"`, costs.Filter{cl("namespace", "", ":", "a", "b")}},
		"and":          {`label[app.kubernetes.io/name]:"web"+node_pool!:""`, costs.Filter{cl("label", "app.kubernetes.io/name", ":", "web"), cl("node_pool", "", "!:", "")}},
		"spaces":       {` label[env] : "prod" , "dev" `, costs.Filter{cl("label", "env", ":", "prod", "dev")}},
		"escapes":      {`label[team]:"a\"b","c\\d"`, costs.Filter{cl("label", "team", ":", `a"b`, `c\d`)}},
		"plus inside":  {`workload:"Deployment/a+b"`, costs.Filter{cl("workload", "", ":", "Deployment/a+b")}},
		"same key":     {`label[env]:"a"+label[env]:"b"`, costs.Filter{cl("label", "env", ":", "a"), cl("label", "env", ":", "b")}},
		"any":          {`label[env]:"*"`, costs.Filter{cl("label", "env", ":", "*")}},
		"node label":   {`node_label[topology.kubernetes.io/zone]!:"a"`, costs.Filter{cl("node_label", "topology.kubernetes.io/zone", "!:", "a")}},
		"ns label":     {`namespace_label[owner]:"x"`, costs.Filter{cl("namespace_label", "owner", ":", "x")}},
		"all bare":     {`cluster:"c"+instance_type:"m5"+capacity_type:"spot"+price_source:"spot"+node:"n"`, costs.Filter{cl("cluster", "", ":", "c"), cl("instance_type", "", ":", "m5"), cl("capacity_type", "", ":", "spot"), cl("price_source", "", ":", "spot"), cl("node", "", ":", "n")}},
		"key with sep": {`label[a"b,c]:"x"`, costs.Filter{cl("label", `a"b,c`, ":", "x")}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseFilter(tc.in)
			if err != nil {
				t.Fatalf("parseFilter(%q): %v", tc.in, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseFilter(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseFilterErrors(t *testing.T) {
	many := func(n int, part, sep string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = part
		}
		return strings.Join(parts, sep)
	}
	for name, tc := range map[string]struct{ in, want string }{
		"not any":        {`label[env]!:"*"`, "matches nothing"},
		"contains op":    {`namespace~:"a"`, "operator"},
		"prefix op":      {`namespace<~:"a"`, "operator"},
		"no quote":       {`namespace:a`, "quote"},
		"no value":       {`namespace:`, "value"},
		"unknown key":    {`foo:"a"`, "unknown key"},
		"empty label":    {`label[]:"a"`, "label key"},
		"bare label":     {`label:"a"`, "label key"},
		"no bracket end": {`label[env:"a"`, "]"},
		"key on bare":    {`namespace[x]:"a"`, "takes no label key"},
		"or":             {`namespace:"a"|namespace:"b"`, "position 13"},
		"paren":          {`(namespace:"a")`, "position 0"},
		"unclosed":       {`namespace:"a`, "closing quote"},
		"trailing plus":  {`namespace:"a"+`, "position"},
		"trailing comma": {`namespace:"a",`, "position"},
		"bad escape":     {`namespace:"a\x"`, "escape"},
		"clauses":        {many(21, `namespace:"a"`, "+"), "20"},
		"values":         {`namespace:` + many(101, `"a"`, ","), "100"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseFilter(tc.in)
			if err == nil {
				t.Fatalf("parseFilter(%q): no error", tc.in)
			}
			if !strings.HasPrefix(err.Error(), "filter: ") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseFilter(%q) error %q, want prefix \"filter: \" and %q", tc.in, err, tc.want)
			}
		})
	}
}

func TestCheckFilterKeys(t *testing.T) {
	f := costs.Filter{cl("label", "env", ":", "a"), cl("node_pool", "", ":", "b")}
	err := checkFilterKeys(f, costs.GroupCluster, costs.GroupNamespace, costs.GroupWorkload, costs.GroupLabel)
	if err == nil || err.Error() != `filter key "node_pool" is not supported on this endpoint yet` {
		t.Fatalf("error %v", err)
	}
	err = checkFilterKeys(costs.Filter{cl("namespace_label", "owner", ":", "a")}, costs.GroupNamespace)
	if err == nil || err.Error() != `filter key "namespace_label[owner]" is not supported on this endpoint yet` {
		t.Fatalf("error %v", err)
	}
	if err := checkFilterKeys(f[:1], costs.GroupLabel); err != nil {
		t.Fatalf("error %v", err)
	}
}
