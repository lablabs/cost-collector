package costs

import (
	"errors"
	"fmt"
	"slices"
)

// The operators and the special value of a filter clause.
const (
	FilterEq  = ":"  // the value is one of the values
	FilterNe  = "!:" // the value is none of the values
	FilterAny = "*"  // matches every value, also a missing one
)

// FilterClause is one condition: the value of Key is (FilterEq) or is not (FilterNe) one of Values; "" matches a missing value, "*" every value.
type FilterClause struct {
	Key    GroupKey
	Op     string
	Values []string
}

// Filter is a list of clauses that all must match.
type Filter []FilterClause

// matchesAll reports whether the clause matches every row: FilterEq with "*" (Grafana All). Such a clause counts as no clause.
func (c FilterClause) matchesAll() bool {
	return c.Op == FilterEq && slices.Contains(c.Values, FilterAny)
}

// Pod returns the clauses on pod keys: namespace, workload, label and namespace_label. It leaves out the clauses that match all.
func (f Filter) Pod() Filter {
	var out Filter
	for _, c := range f {
		if !c.matchesAll() && c.Key.Kind != GroupCluster && !isNodeKind(c.Key.Kind) {
			out = append(out, c)
		}
	}
	return out
}

// Node returns the clauses on cluster and the node keys; they select nodes. It leaves out the clauses that match all.
func (f Filter) Node() Filter {
	var out Filter
	for _, c := range f {
		if !c.matchesAll() && (c.Key.Kind == GroupCluster || isNodeKind(c.Key.Kind)) {
			out = append(out, c)
		}
	}
	return out
}

// Has reports whether a clause that does not match all has the key kind.
func (f Filter) Has(kind string) bool {
	return slices.ContainsFunc(f, func(c FilterClause) bool { return !c.matchesAll() && c.Key.Kind == kind })
}

// clauseSQL returns the condition of clause i on the Nullable(String) expression expr; the values are the parameter <pre><i>.
// A missing value compares as "". A FilterEq clause with "*" returns "true".
func clauseSQL(pre string, i int, c FilterClause, expr string, params map[string]any) (string, error) {
	if len(c.Values) == 0 {
		return "", errors.New("filter clause has no value")
	}
	anyValue := slices.Contains(c.Values, FilterAny)
	var op string
	switch c.Op {
	case FilterEq:
		if anyValue {
			return "true", nil
		}
		op = "IN"
	case FilterNe:
		if anyValue {
			return "", errors.New(`filter !:"*" matches nothing`)
		}
		op = "NOT IN"
	default:
		return "", fmt.Errorf("unknown filter operator %q", c.Op)
	}
	name := fmt.Sprintf("%s%d", pre, i)
	params[name] = c.Values
	return fmt.Sprintf("ifNull(%s, '') %s {%s:Array(String)}", expr, op, name), nil
}

// filterSQL returns the AND of the clauses of f; expr gives the expression of a key with the parameter name of its label key.
// It returns "true" for an empty filter.
func filterSQL(pre string, f Filter, params map[string]any, expr func(name string, g GroupKey) (string, error)) (string, error) {
	cond := "true"
	for i, c := range f {
		e, err := expr(fmt.Sprintf("%sk%d", pre, i), c.Key)
		if err != nil {
			return "", err
		}
		s, err := clauseSQL(pre, i, c, e, params)
		if err != nil {
			return "", err
		}
		if s != "true" {
			cond += " AND " + s
		}
	}
	return cond, nil
}

// podDataExpr returns the Nullable(String) expression of a pod-data key (cluster, namespace, workload, label) on the pod_usage alias a.
// The values and label keys queries take only these keys.
func podDataExpr(a, name string, g GroupKey, params map[string]any) (string, error) {
	switch g.Kind {
	case GroupCluster:
		return fmt.Sprintf("toNullable(toString(%s.cluster_id))", a), nil
	case GroupNamespace:
		return fmt.Sprintf("toNullable(toString(%s.namespace))", a), nil
	case GroupWorkload:
		return fmt.Sprintf("toNullable(concat(%[1]s.workload_kind, '/', %[1]s.workload_name))", a), nil
	case GroupLabel:
		if g.Key == "" {
			return "", errors.New("filter label needs a key")
		}
		params[name] = g.Key
		return fmt.Sprintf("if(mapContains(%[1]s.labels, {%[2]s:String}), %[1]s.labels[{%[2]s:String}], NULL)", a, name), nil
	}
	return "", fmt.Errorf("filter key %s is not supported here", g.Kind)
}

// namespaceInfoExpr returns the Nullable(String) expression of a key on the namespace_info alias i; only cluster and namespace.
func namespaceInfoExpr(g GroupKey) (string, error) {
	switch g.Kind {
	case GroupCluster:
		return "toNullable(toString(i.cluster_id))", nil
	case GroupNamespace:
		return "toNullable(toString(i.namespace))", nil
	}
	return "", fmt.Errorf("filter key %s is not supported on namespace labels", g.Kind)
}
