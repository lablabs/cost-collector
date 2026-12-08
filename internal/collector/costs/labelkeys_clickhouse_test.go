//go:build clickhouse

package costs

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// labelKeys runs LabelKeys for t1 over the example hour.
func labelKeys(t *testing.T, s *Store, mutate func(*LabelKeysQuery)) []LabelKey {
	t.Helper()
	q := LabelKeysQuery{Tenants: []string{"t1"}, From: exStart, To: exStart.Add(time.Hour)}
	if mutate != nil {
		mutate(&q)
	}
	keys, err := s.LabelKeys(context.Background(), q)
	if err != nil {
		t.Fatalf("LabelKeys: %v", err)
	}
	return keys
}

func TestLabelKeys(t *testing.T) {
	s, db := newTestStore(t)
	pod := func(tenant, uid, ns string, labels map[string]string) podRow {
		return podRow{tenant: tenant, cluster: "c1", start: exStart, uid: uid, ns: ns, node: "n1", kind: "Deployment", workload: "w", labels: labels, runSeconds: 600}
	}
	rows := []podRow{
		pod("t1", "a", "shop", map[string]string{"team": "x", "app": "web"}),
		pod("t1", "b", "shop", map[string]string{"team": "y"}),
		pod("t1", "c", "infra", nil),
		pod("t2", "z", "shop", map[string]string{"other-tenant": "1"}),
	}
	// 12 pods with a value per pod: the key cannot group, so it is hidden.
	for i := 0; i < 12; i++ {
		rows = append(rows, pod("t1", fmt.Sprintf("u%d", i), "batch", map[string]string{"pod-id": fmt.Sprint(i)}))
	}
	seedPods(t, db, rows...)

	// 12 single-replica Deployments: one value per pod, but also one value per workload, so the key stays.
	var single []podRow
	for i := 0; i < 12; i++ {
		r := pod("t1", fmt.Sprintf("s%d", i), "apps", map[string]string{"svc": fmt.Sprint(i)})
		r.workload = fmt.Sprintf("svc-%d", i)
		single = append(single, r)
	}
	seedPods(t, db, single...)
	got := labelKeys(t, s, func(q *LabelKeysQuery) { q.Namespaces = []string{"apps"} })
	wantKeys(t, got, []LabelKey{{Key: "svc", CostShare: 1}})

	got = labelKeys(t, s, func(q *LabelKeysQuery) { q.Namespaces = []string{"shop", "infra", "batch"} })
	total := 15.0 * 600
	want := []LabelKey{{Key: "team", CostShare: 1200 / total}, {Key: "app", CostShare: 600 / total}}
	wantKeys(t, got, want)

	got = labelKeys(t, s, func(q *LabelKeysQuery) { q.Namespaces = []string{"shop"} })
	wantKeys(t, got, []LabelKey{{Key: "team", CostShare: 1}, {Key: "app", CostShare: 0.5}})

	got = labelKeys(t, s, func(q *LabelKeysQuery) { q.From, q.To = exStart.Add(-2*time.Hour), exStart.Add(-time.Hour) })
	if got == nil || len(got) != 0 {
		t.Errorf("empty range: %#v, want an empty non-nil slice", got)
	}
}

// wantKeys checks the keys, their order and their shares.
func wantKeys(t *testing.T, got, want []LabelKey) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Key != want[i].Key || !near(got[i].CostShare, want[i].CostShare) {
			t.Errorf("key %d = %v, want %v", i, got[i], want[i])
		}
	}
}
