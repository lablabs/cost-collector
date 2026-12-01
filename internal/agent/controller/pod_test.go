package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// captureLogger returns a logger that appends each line to lines.
func captureLogger(lines *[]string) logr.Logger {
	return funcr.New(func(prefix, args string) {
		*lines = append(*lines, prefix+" "+args)
	}, funcr.Options{})
}

func testPod(uid, phase string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "web", UID: types.UID(uid)},
		Spec:       corev1.PodSpec{NodeName: "n1"},
		Status:     corev1.PodStatus{Phase: corev1.PodPhase(phase)},
	}
}

var podReq = reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "app", Name: "web"}}

func reconcilePod(t *testing.T, r *PodReconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), podReq); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

func TestPodReconcileAdded(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Pending")).Build()
	reconcilePod(t, NewPodReconciler(c, captureLogger(&lines)))
	if len(lines) != 1 || !strings.Contains(lines[0], `"change"="added"`) || !strings.Contains(lines[0], `"node_name"="n1"`) ||
		!strings.Contains(lines[0], `"changed"=[]`) {
		t.Fatalf("lines = %v, want one added line", lines)
	}
}

func TestPodReconcileNoChange(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Pending")).Build()
	r := NewPodReconciler(c, captureLogger(&lines))
	reconcilePod(t, r)
	reconcilePod(t, r)
	if len(lines) != 1 {
		t.Fatalf("lines = %v, want one line", lines)
	}
}

func TestPodReconcileUpdated(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodRunning
	pod.Status.StartTime = &metav1.Time{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="updated"`) ||
		!strings.Contains(lines[1], `"changed"=["phase" "started_at"]`) {
		t.Fatalf("lines = %v, want updated line with phase and started_at", lines)
	}
}

func TestPodReconcilePendingToFailed(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	pod.Spec.NodeName = ""
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodFailed
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="updated"`) || !strings.Contains(lines[1], `"changed"=["phase"]`) {
		t.Fatalf("lines = %v, want updated line with phase only", lines)
	}
}

func TestPodReconcileRemoved(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="removed"`) || !strings.Contains(lines[1], `"uid"="a"`) ||
		!strings.Contains(lines[1], `"changed"=[]`) {
		t.Fatalf("lines = %v, want removed line with uid a", lines)
	}
	if _, ok := r.known.get(podReq.NamespacedName); ok {
		t.Fatal("store still holds the removed Pod")
	}
}

func TestPodReconcileRecreatedSameName(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), testPod("b", "Running")); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 3 ||
		!strings.Contains(lines[1], `"change"="removed"`) || !strings.Contains(lines[1], `"uid"="a"`) ||
		!strings.Contains(lines[2], `"change"="added"`) || !strings.Contains(lines[2], `"uid"="b"`) {
		t.Fatalf("lines = %v, want removed a then added b", lines)
	}
}

func TestPodReconcileUnknownNotFound(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().Build()
	reconcilePod(t, NewPodReconciler(c, captureLogger(&lines)))
	if len(lines) != 0 {
		t.Fatalf("lines = %v, want none", lines)
	}
}

type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return context.DeadlineExceeded
}

func TestPodReconcileGetError(t *testing.T) {
	r := NewPodReconciler(failingReader{}, logr.Discard())
	if _, err := r.Reconcile(context.Background(), podReq); err == nil {
		t.Fatal("Reconcile() error = nil, want error")
	}
}
