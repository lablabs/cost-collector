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

// Pod returns the clauses on pod keys: namespace, workload, label and namespace_label.
func (f Filter) Pod() Filter {
	var out Filter
	for _, c := range f {
		if c.Key.Kind != GroupCluster && !isNodeKind(c.Key.Kind) {
			out = append(out, c)
		}
	}
	return out
}

// Node returns the clauses on cluster and the node keys; they select nodes.
func (f Filter) Node() Filter {
	var out Filter
	for _, c := range f {
		if c.Key.Kind == GroupCluster || isNodeKind(c.Key.Kind) {
			out = append(out, c)
		}
	}
	return out
}

// Has reports whether a clause has the key kind.
func (f Filter) Has(kind string) bool {
	return slices.ContainsFunc(f, func(c FilterClause) bool { return c.Key.Kind == kind })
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
