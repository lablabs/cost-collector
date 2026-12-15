package ledger

import (
	"maps"
	"testing"
)

func TestLabelFilter(t *testing.T) {
	in := map[string]string{
		"app":                      "web",
		"pod-template-hash":        "7bf5dbc549",
		"controller-revision-hash": "d47fb4555",
		"example.com/x-hash":       "1",
		"job-name":                 "backup-1",
		"my-job-name-x":            "keep",
		"acme.io/service":          "search",
	}
	tests := []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"default", DefaultPodLabelExclude, []string{"app", "my-job-name-x", "acme.io/service"}},
		{"star matches slash", []string{"*-hash"}, []string{"app", "job-name", "my-job-name-x", "acme.io/service"}},
		{"question mark", []string{"jo?-name"}, []string{"app", "pod-template-hash", "controller-revision-hash", "example.com/x-hash", "my-job-name-x", "acme.io/service"}},
		{"empty keeps all", nil, []string{"app", "pod-template-hash", "controller-revision-hash", "example.com/x-hash", "job-name", "my-job-name-x", "acme.io/service"}},
		{"dot is literal", []string{"acme?io/*"}, []string{"app", "pod-template-hash", "controller-revision-hash", "example.com/x-hash", "job-name", "my-job-name-x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := NewLabelFilter(tt.patterns)
			if err != nil {
				t.Fatalf("NewLabelFilter() error = %v", err)
			}
			got := f.Apply(in)
			if len(got) != len(tt.want) {
				t.Fatalf("Apply() = %v, want keys %v", got, tt.want)
			}
			for _, k := range tt.want {
				if got[k] != in[k] {
					t.Errorf("Apply()[%q] = %q, want %q", k, got[k], in[k])
				}
			}
		})
	}
	if len(in) != 7 {
		t.Errorf("Apply changed its input: %v", in)
	}
}

func TestLabelFilterDotLiteral(t *testing.T) {
	f, err := NewLabelFilter([]string{"a.b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Apply(map[string]string{"axb": "1"}); len(got) != 1 {
		t.Errorf("a.b removed axb: %v", got)
	}
}

func TestLabelFilterNil(t *testing.T) {
	f, _ := NewLabelFilter(DefaultPodLabelExclude)
	if got := f.Apply(nil); got != nil {
		t.Errorf("Apply(nil) = %v, want nil", got)
	}
}

func TestNewLabelFilterRejectsEmptyPattern(t *testing.T) {
	if _, err := NewLabelFilter([]string{"a", ""}); err == nil {
		t.Fatal("NewLabelFilter with an empty pattern: error = nil")
	}
}

func TestUpsertPodFiltersLabels(t *testing.T) {
	f, err := NewLabelFilter(DefaultPodLabelExclude)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"app": "web", "pod-template-hash": "abc"}
	l := New(WithPodLabelFilter(f))
	l.UpsertNode(NodeEntry{UID: "n1", Name: "n", CreatedAt: hm("07:00:00")})
	l.UpsertPod(PodEntry{UID: "p1", Namespace: "ns", Name: "a", NodeName: "n", Labels: labels, ScheduledAt: hm("09:00:00")})
	got := podsByUID(l.Build(params())[0])["p1"].Labels
	if want := map[string]string{"app": "web"}; !maps.Equal(got, want) {
		t.Errorf("report labels = %v, want %v", got, want)
	}
	if len(labels) != 2 {
		t.Errorf("UpsertPod changed the caller map: %v", labels)
	}

	all := New()
	all.UpsertNode(NodeEntry{UID: "n1", Name: "n", CreatedAt: hm("07:00:00")})
	all.UpsertPod(PodEntry{UID: "p1", Namespace: "ns", Name: "a", NodeName: "n", Labels: labels, ScheduledAt: hm("09:00:00")})
	if got := podsByUID(all.Build(params())[0])["p1"].Labels; !maps.Equal(got, labels) {
		t.Errorf("report labels without filter = %v, want %v", got, labels)
	}
}
