package api

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// The limits of one filter parameter.
const (
	maxFilterClauses = 20
	maxFilterValues  = 100
)

// filterKeyKinds are the key kinds of a filter; the bool says whether the kind takes a [<key>].
var filterKeyKinds = map[string]bool{
	costs.GroupCluster: false, costs.GroupNamespace: false, costs.GroupWorkload: false,
	costs.GroupLabel: true, costs.GroupNamespaceLabel: true,
	costs.GroupNodePool: false, costs.GroupNodeLabel: true, costs.GroupInstanceType: false,
	costs.GroupCapacityType: false, costs.GroupPriceSource: false, costs.GroupNode: false,
}

// podDataFilterKeys are the filter keys of the values and label keys endpoints: the columns of pod_usage.
var podDataFilterKeys = []string{costs.GroupCluster, costs.GroupNamespace, costs.GroupWorkload, costs.GroupLabel}

// filterKeysHelp lists the filter keys in the error of an unknown key.
const filterKeysHelp = "use cluster, namespace, workload, label[<key>], namespace_label[<key>], node_pool, node_label[<key>], instance_type, capacity_type, price_source or node"

// filterScanner reads a filter text from left to right.
type filterScanner struct {
	s   string
	pos int
}

// fail returns a 400 error that names the position.
func (sc *filterScanner) fail(format string, args ...any) error {
	return fmt.Errorf("filter: %s at position %d", fmt.Sprintf(format, args...), sc.pos)
}

// skipSpace moves over spaces.
func (sc *filterScanner) skipSpace() {
	for sc.pos < len(sc.s) && sc.s[sc.pos] == ' ' {
		sc.pos++
	}
}

// next reports whether the rest starts with t and moves over it when it does.
func (sc *filterScanner) next(t string) bool {
	if strings.HasPrefix(sc.s[sc.pos:], t) {
		sc.pos += len(t)
		return true
	}
	return false
}

// key reads one filter key: a name and, for label kinds, [<key>].
func (sc *filterScanner) key() (costs.GroupKey, error) {
	start := sc.pos
	for sc.pos < len(sc.s) && (sc.s[sc.pos] == '_' || (sc.s[sc.pos] >= 'a' && sc.s[sc.pos] <= 'z')) {
		sc.pos++
	}
	kind := sc.s[start:sc.pos]
	if kind == "" {
		return costs.GroupKey{}, sc.fail("expected a key")
	}
	needKey, ok := filterKeyKinds[kind]
	if !ok {
		sc.pos = start
		return costs.GroupKey{}, sc.fail("unknown key %q; %s", kind, filterKeysHelp)
	}
	if sc.pos >= len(sc.s) || sc.s[sc.pos] != '[' {
		if needKey {
			return costs.GroupKey{}, sc.fail("key %s needs a label key: %s[<key>]", kind, kind)
		}
		return costs.GroupKey{Kind: kind}, nil
	}
	if !needKey {
		return costs.GroupKey{}, sc.fail("key %s takes no label key", kind)
	}
	sc.pos++
	end := strings.IndexByte(sc.s[sc.pos:], ']')
	if end < 0 {
		return costs.GroupKey{}, sc.fail("expected ] after the label key")
	}
	if end == 0 {
		return costs.GroupKey{}, sc.fail("key %s needs a label key", kind)
	}
	k := sc.s[sc.pos : sc.pos+end]
	sc.pos += end + 1
	return costs.GroupKey{Kind: kind, Key: k}, nil
}

// op reads the operator : or !:.
func (sc *filterScanner) op() (string, error) {
	switch {
	case sc.next(costs.FilterNe):
		return costs.FilterNe, nil
	case sc.next(costs.FilterEq):
		return costs.FilterEq, nil
	}
	rest := sc.s[sc.pos:]
	for _, o := range []string{"!~:", "!<~:", "!~>:", "~:", "<~:", "~>:"} {
		if strings.HasPrefix(rest, o) {
			return "", sc.fail("operator %s is not supported; use : or !:", o)
		}
	}
	return "", sc.fail("expected the operator : or !:")
}

// value reads one quoted value; \" and \\ are the escapes.
func (sc *filterScanner) value() (string, error) {
	if !sc.next(`"`) {
		return "", sc.fail("expected a quoted value")
	}
	var b strings.Builder
	for sc.pos < len(sc.s) {
		c := sc.s[sc.pos]
		switch c {
		case '"':
			sc.pos++
			return b.String(), nil
		case '\\':
			if sc.pos+1 >= len(sc.s) || (sc.s[sc.pos+1] != '"' && sc.s[sc.pos+1] != '\\') {
				return "", sc.fail(`unknown escape; use \" or \\`)
			}
			b.WriteByte(sc.s[sc.pos+1])
			sc.pos += 2
		default:
			b.WriteByte(c)
			sc.pos++
		}
	}
	return "", sc.fail("no closing quote")
}

// parseFilter reads the filter parameter in the OpenCost filter v2 syntax (subset); empty gives a nil Filter.
// The error text is the 400 message.
func parseFilter(s string) (costs.Filter, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	sc := &filterScanner{s: s}
	var f costs.Filter
	values := 0
	for {
		sc.skipSpace()
		key, err := sc.key()
		if err != nil {
			return nil, err
		}
		sc.skipSpace()
		op, err := sc.op()
		if err != nil {
			return nil, err
		}
		c := costs.FilterClause{Key: key, Op: op}
		for {
			sc.skipSpace()
			at := sc.pos
			v, err := sc.value()
			if err != nil {
				return nil, err
			}
			if v == costs.FilterAny && op == costs.FilterNe {
				sc.pos = at
				return nil, sc.fail(`!:"*" matches nothing`)
			}
			c.Values = append(c.Values, v)
			if values++; values > maxFilterValues {
				return nil, fmt.Errorf("filter: more than %d values", maxFilterValues)
			}
			sc.skipSpace()
			if !sc.next(",") {
				break
			}
		}
		if f = append(f, c); len(f) > maxFilterClauses {
			return nil, fmt.Errorf("filter: more than %d clauses", maxFilterClauses)
		}
		if sc.pos == len(sc.s) {
			return f, nil
		}
		if !sc.next("+") {
			return nil, sc.fail("expected + or the end")
		}
	}
}

// checkFilterKeys returns the 400 error for the first clause whose key kind is not in allowed.
func checkFilterKeys(f costs.Filter, allowed ...string) error {
	for _, c := range f {
		if !slices.Contains(allowed, c.Key.Kind) {
			name := c.Key.Kind
			if c.Key.Key != "" {
				name += "[" + c.Key.Key + "]"
			}
			return fmt.Errorf("filter key %q is not supported on this endpoint yet", name)
		}
	}
	return nil
}

// filterParam joins the non-empty filter parameters with "+": repeated parameters combine by AND.
func filterParam(v url.Values) string {
	var parts []string
	for _, s := range v["filter"] {
		if strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "+")
}
