package ledger

import (
	"errors"
	"regexp"
	"strings"
)

// DefaultPodLabelExclude lists the pod label keys that the agent does not send by default.
// These keys have a value per rollout, per job run or per pod, so they cannot group cost.
var DefaultPodLabelExclude = []string{
	"*-hash",
	"pod-template-generation",
	"controller-uid",
	"batch.kubernetes.io/controller-uid",
	"job-name",
	"batch.kubernetes.io/job-name",
	"statefulset.kubernetes.io/pod-name",
	"apps.kubernetes.io/pod-index",
}

// LabelFilter removes the label keys that match one of its glob patterns. The zero value removes nothing.
type LabelFilter struct {
	re *regexp.Regexp
}

// NewLabelFilter builds a LabelFilter from glob patterns: * matches any characters (also /), ? matches one character.
// A pattern must match the whole key. An empty pattern is an error; an empty list gives a filter that removes nothing.
func NewLabelFilter(patterns []string) (LabelFilter, error) {
	if len(patterns) == 0 {
		return LabelFilter{}, nil
	}
	parts := make([]string, len(patterns))
	for i, p := range patterns {
		if p == "" {
			return LabelFilter{}, errors.New("empty label pattern")
		}
		q := regexp.QuoteMeta(p)
		q = strings.ReplaceAll(q, `\*`, ".*")
		q = strings.ReplaceAll(q, `\?`, ".")
		parts[i] = q
	}
	re, err := regexp.Compile("^(?:" + strings.Join(parts, "|") + ")$")
	if err != nil {
		return LabelFilter{}, err
	}
	return LabelFilter{re: re}, nil
}

// Apply returns a new map with the labels of m that the filter keeps. A nil m gives nil.
func (f LabelFilter) Apply(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if f.re == nil || !f.re.MatchString(k) {
			out[k] = v
		}
	}
	return out
}

// Option changes a Ledger in New.
type Option func(*Ledger)

// WithPodLabelFilter makes the Ledger store only the pod labels that f keeps.
func WithPodLabelFilter(f LabelFilter) Option {
	return func(l *Ledger) { l.podLabels = f }
}
