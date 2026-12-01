package controller

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func mustTime(s string) metav1.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return metav1.NewTime(t)
}

func TestNewPodRecord(t *testing.T) {
	started := mustTime("2026-12-01T10:00:05Z")
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			UID: types.UID("u1"), Namespace: "shop", Name: "api",
			CreationTimestamp: mustTime("2026-12-01T10:00:00Z"),
		},
		Spec:   corev1.PodSpec{NodeName: "n1"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &started},
	}
	want := PodRecord{"u1", "shop", "api", "n1", "Running", "2026-12-01T10:00:00Z", "2026-12-01T10:00:05Z", ""}
	if got := NewPodRecord(p); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNewNodeRecord(t *testing.T) {
	del := mustTime("2026-12-02T00:00:00Z")
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			UID: types.UID("n-u1"), Name: "n1",
			CreationTimestamp: mustTime("2026-12-01T09:00:00Z"),
			DeletionTimestamp: &del,
		},
		Spec: corev1.NodeSpec{ProviderID: "kind://docker/c/n1"},
	}
	want := NodeRecord{"n-u1", "n1", "kind://docker/c/n1", "2026-12-01T09:00:00Z", "2026-12-02T00:00:00Z"}
	if got := NewNodeRecord(n); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPodRecordDiff(t *testing.T) {
	a := PodRecord{UID: "u1", Phase: "Pending"}
	b := PodRecord{UID: "u1", Phase: "Running", StartedAt: "x"}
	got := b.Diff(a)
	if len(got) != 2 || got[0] != "phase" || got[1] != "started_at" {
		t.Fatalf("got %v", got)
	}
	if d := a.Diff(a); d != nil {
		t.Fatalf("want nil, got %v", d)
	}
}

func TestNodeRecordDiff(t *testing.T) {
	a := NodeRecord{UID: "u", ProviderID: "a"}
	b := NodeRecord{UID: "u", ProviderID: "b"}
	got := b.Diff(a)
	if len(got) != 1 || got[0] != "provider_id" {
		t.Fatalf("got %v", got)
	}
}

func TestPodRecordKeysAndValues(t *testing.T) {
	kv := PodRecord{UID: "u1", Namespace: "shop"}.KeysAndValues()
	want := []any{"uid", "u1", "namespace", "shop"}
	for i, w := range want {
		if kv[i] != w {
			t.Fatalf("index %d: got %v, want %v", i, kv[i], w)
		}
	}
	if len(kv) != 16 {
		t.Fatalf("len %d", len(kv))
	}
}
