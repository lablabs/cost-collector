package api

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

const (
	// stepUnit is the unit of the bucket size: a step is a multiple of it.
	stepUnit = 15 * time.Minute
	// maxStep is the largest step of a request.
	maxStep = 366 * 24 * time.Hour
	// maxBuckets is the largest number of buckets of one group in one answer.
	maxBuckets = 11000
)

// allocationParams are the parsed query parameters of the allocation endpoint.
type allocationParams struct {
	Query  costs.AllocationQuery // Tenants is filled by the handler
	Format string                // long | wide
	Metric string                // cost_per_hour | cost
	Names  map[string]string     // cluster name by tenant + "/" + cluster ID; filled by the handler
	Nodes  bool                  // the rows are node costs: they have node_hours and no pod fields
}

// errTenantParam is the error for a tenant parameter: the token selects the tenants.
var errTenantParam = errors.New("tenant is not a parameter; the token selects the tenants")

// errStepTooLarge is the error for a step above maxStep.
var errStepTooLarge = errors.New("step must be at most 366d")

// parseAllocationParams reads and checks the parameters of the allocation endpoint; the error text is the 400 message.
func parseAllocationParams(v url.Values) (allocationParams, error) {
	var p allocationParams
	if v.Has("tenant") {
		return p, errTenantParam
	}
	from, to, err := parseRange(v)
	if err != nil {
		return p, err
	}
	step, err := parseStep(v.Get("step"))
	if err != nil {
		return p, err
	}
	if step > 0 {
		from, to = alignRange(from, to, step)
		if err := checkBuckets(from, to, step); err != nil {
			return p, err
		}
	}
	aggregate, err := parseAggregate(v.Get("aggregate"))
	if err != nil {
		return p, err
	}
	exclude, err := parseExcludeDaemonSets(v)
	if err != nil {
		return p, err
	}
	filter, err := parseFilter(filterParam(v))
	if err != nil {
		return p, err
	}
	p.Format = valueOr(v.Get("format"), "long")
	if p.Format != "long" && p.Format != "wide" {
		return p, fmt.Errorf("format %q is not long or wide", p.Format)
	}
	p.Metric = valueOr(v.Get("metric"), "cost_per_hour")
	if p.Metric != "cost_per_hour" && p.Metric != "cost" {
		return p, fmt.Errorf("metric %q is not cost_per_hour or cost", p.Metric)
	}
	p.Query = costs.AllocationQuery{
		From: from, To: to, Step: step,
		Aggregate:         aggregate,
		Clusters:          splitList(v["cluster"]),
		Namespaces:        splitList(v["namespace"]),
		ExcludeDaemonSets: exclude,
		Filter:            filter,
	}
	return p, nil
}

// parseValuesParams reads and checks the parameters of the values endpoint; the error text is the 400 message.
func parseValuesParams(v url.Values) (costs.ValuesQuery, error) {
	var q costs.ValuesQuery
	if v.Has("tenant") {
		return q, errTenantParam
	}
	from, to, err := parseRange(v)
	if err != nil {
		return q, err
	}
	field := v.Get("field")
	if field == "" {
		return q, errors.New("field is required")
	}
	key, err := parseGroupKey(field, true)
	if err != nil {
		return q, err
	}
	if costs.NodeOnly(costs.AllocationQuery{Aggregate: []costs.GroupKey{key}}) {
		return q, fmt.Errorf("field %q is a node key; use cluster, namespace, workload, label or namespace_label", field)
	}
	filter, err := parseFilter(filterParam(v))
	if err != nil {
		return q, err
	}
	allowed := podDataFilterKeys
	if key.Kind == costs.GroupNamespaceLabel {
		allowed = []string{costs.GroupCluster, costs.GroupNamespace}
	}
	if err := checkFilterKeys(filter, allowed...); err != nil {
		return q, err
	}
	return costs.ValuesQuery{From: from, To: to, Field: key, Clusters: splitList(v["cluster"]), Filter: filter}, nil
}

// roundStep rounds step up to a multiple of 15m and to at least maxWindow; a zero step stays zero (totals).
func roundStep(step, maxWindow time.Duration) time.Duration {
	if step <= 0 {
		return 0
	}
	return max(ceilToUnit(step), ceilToUnit(maxWindow))
}

// alignRange rounds from down and to up to the bucket edges of step; the edges are UTC multiples of step.
func alignRange(from, to time.Time, step time.Duration) (time.Time, time.Time) {
	return floorTo(from, step), ceilBucket(to, step)
}

// floorTo rounds t down to a UTC multiple of step, counted from the Unix epoch.
func floorTo(t time.Time, step time.Duration) time.Time {
	s := int64(step / time.Second)
	u := t.Unix()
	r := u - ((u%s)+s)%s
	return time.Unix(r, 0).UTC()
}

// ceilBucket rounds t up to a UTC multiple of step, counted from the Unix epoch.
func ceilBucket(t time.Time, step time.Duration) time.Time {
	f := floorTo(t, step)
	if f.Equal(t) {
		return f
	}
	return f.Add(step)
}

// ceilToUnit rounds d up to a multiple of 15m.
func ceilToUnit(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return (d + stepUnit - 1) / stepUnit * stepUnit
}

// checkBuckets returns an error that names the smallest allowed step when the aligned range has too many buckets.
func checkBuckets(from, to time.Time, step time.Duration) error {
	n := int64(to.Sub(from) / step)
	if n <= maxBuckets {
		return nil
	}
	small := ceilToUnit(to.Sub(from) / maxBuckets)
	for int64(ceilBucket(to, small).Sub(floorTo(from, small))/small) > maxBuckets {
		small += stepUnit
	}
	return fmt.Errorf("step %s gives %d buckets per group; the limit is %d; use a step of at least %s", step, n, maxBuckets, small)
}

// parseRange reads the required from and to parameters; from must be before to.
func parseRange(v url.Values) (time.Time, time.Time, error) {
	from, err := parseTimeParam(v, "from")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	to, err := parseTimeParam(v, "to")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	return from, to, nil
}

// parseTimeParam reads a time parameter as epoch milliseconds or RFC3339.
func parseTimeParam(v url.Values, name string) (time.Time, error) {
	s := v.Get(name)
	if s == "" {
		return time.Time{}, fmt.Errorf("%s is required", name)
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.UnixMilli(ms).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is not epoch milliseconds or RFC3339", name)
	}
	return t.UTC(), nil
}

// parseStep reads a Go duration or a Grafana interval (d = 24h, w = 7d) and rounds it up to a multiple of 15m; empty means 0.
func parseStep(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	var d time.Duration
	if n, unit := s[:len(s)-1], s[len(s)-1]; unit == 'd' || unit == 'w' {
		days, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("step %q is not a duration", s)
		}
		perUnit := int64(1)
		if unit == 'w' {
			perUnit = 7
		}
		if days > int64(maxStep/(24*time.Hour))/perUnit {
			return 0, errStepTooLarge
		}
		days *= perUnit
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("step %q is not a duration", s)
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("step %q must be positive", s)
	}
	if d > maxStep {
		return 0, errStepTooLarge
	}
	return ceilToUnit(d), nil
}

// parseAggregate reads the comma list of aggregate keys; empty means cluster.
func parseAggregate(s string) ([]costs.GroupKey, error) {
	if s == "" {
		return []costs.GroupKey{{Kind: costs.GroupCluster}}, nil
	}
	var keys []costs.GroupKey
	seen := map[costs.GroupKey]bool{}
	for _, part := range strings.Split(s, ",") {
		k, err := parseGroupKey(strings.TrimSpace(part), false)
		if err != nil {
			return nil, err
		}
		if seen[k] {
			return nil, fmt.Errorf("aggregate key %q is repeated", part)
		}
		seen[k] = true
		keys = append(keys, k)
	}
	return keys, nil
}

// parseGroupKey reads one key: a pod key (cluster, namespace, workload, label:<key>, namespace_label:<key>) or a node key.
// With bareLabel, label and namespace_label without a key are allowed (they list the label keys).
func parseGroupKey(s string, bareLabel bool) (costs.GroupKey, error) {
	kind, key, hasKey := strings.Cut(s, ":")
	switch kind {
	case costs.GroupCluster, costs.GroupNamespace, costs.GroupWorkload:
		if hasKey {
			return costs.GroupKey{}, fmt.Errorf("key %q takes no label key", s)
		}
		return costs.GroupKey{Kind: kind}, nil
	case costs.GroupLabel, costs.GroupNamespaceLabel:
		if key == "" && (hasKey || !bareLabel) {
			return costs.GroupKey{}, fmt.Errorf("key %q needs a label key", s)
		}
		return costs.GroupKey{Kind: kind, Key: key}, nil
	case costs.GroupNodePool, costs.GroupInstanceType, costs.GroupCapacityType, costs.GroupPriceSource, costs.GroupNode:
		if hasKey {
			return costs.GroupKey{}, fmt.Errorf("key %q takes no label key", s)
		}
		return costs.GroupKey{Kind: kind}, nil
	case costs.GroupNodeLabel:
		if key == "" {
			return costs.GroupKey{}, fmt.Errorf("key %q needs a label key", s)
		}
		return costs.GroupKey{Kind: kind, Key: key}, nil
	}
	return costs.GroupKey{}, fmt.Errorf("unknown key %q; use cluster, namespace, workload, label:<key>, namespace_label:<key>, node_pool, node_label:<key>, instance_type, capacity_type, price_source or node", s)
}

// parseExcludeDaemonSets reads exclude_daemonsets: all (default), none or a comma list of namespaces.
func parseExcludeDaemonSets(v url.Values) (costs.DaemonSetRule, error) {
	switch s := v.Get("exclude_daemonsets"); s {
	case "", "all":
		return costs.DaemonSetRule{All: true}, nil
	case "none":
		return costs.DaemonSetRule{}, nil
	default:
		ns := splitList([]string{s})
		if len(ns) == 0 {
			return costs.DaemonSetRule{}, errors.New("exclude_daemonsets is empty; use all, none or a namespace list")
		}
		return costs.DaemonSetRule{Namespaces: ns}, nil
	}
}

// splitList joins repeated and comma-separated parameter values into one list without empty items.
func splitList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, item := range strings.Split(v, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
	}
	return out
}

// valueOr returns s, or def when s is empty.
func valueOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
