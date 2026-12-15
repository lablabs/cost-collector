package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

func TestNodeReconcileAddedUpdatedRemoved(t *testing.T) {
	var lines []string
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", UID: "u1"}}
	c := fake.NewClientBuilder().WithObjects(node).Build()
	r := NewNodeReconciler(c, ledger.New(), captureLogger(&lines))
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "n1"}}
	reconcileOnce := func() {
		t.Helper()
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
	}

	reconcileOnce()
	node.Spec.ProviderID = "aws:///i-1"
	if err := c.Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	reconcileOnce()
	reconcileOnce()
	if err := c.Delete(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	reconcileOnce()

	if len(lines) != 3 {
		t.Fatalf("lines = %v, want 3", lines)
	}
	for i, want := range []string{`"change"="added"`, `"change"="updated"`, `"change"="removed"`} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %s, want %s", i, lines[i], want)
		}
	}
	if !strings.Contains(lines[1], `"changed"=["provider_id"]`) {
		t.Errorf("line 1 = %s, want changed provider_id", lines[1])
	}
	if !strings.Contains(lines[2], `"uid"="u1"`) {
		t.Errorf("line 2 = %s, want uid u1", lines[2])
	}
}

func testNode(uid string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", UID: types.UID(uid)}}
}

func TestNodeReconcileRecreatedSameName(t *testing.T) {
	var lines []string
	old := testNode("a")
	c := fake.NewClientBuilder().WithObjects(old).Build()
	r := NewNodeReconciler(c, ledger.New(), captureLogger(&lines))
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "n1"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), testNode("b")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 ||
		!strings.Contains(lines[1], `"change"="removed"`) || !strings.Contains(lines[1], `"uid"="a"`) ||
		!strings.Contains(lines[2], `"change"="added"`) || !strings.Contains(lines[2], `"uid"="b"`) {
		t.Fatalf("lines = %v, want removed a then added b", lines)
	}
}

func TestNodeReconcileUnknownNotFound(t *testing.T) {
	var lines []string
	r := NewNodeReconciler(fake.NewClientBuilder().Build(), ledger.New(), captureLogger(&lines))
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "n1"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("lines = %v, want none", lines)
	}
}

var nodeReq = reconcile.Request{NamespacedName: types.NamespacedName{Name: "n1"}}

func reconcileNode(t *testing.T, r *NodeReconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), nodeReq); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

func TestNodeReconcileN5DeleteStarts(t *testing.T) {
	var lines []string
	node := testNode("a")
	node.Finalizers = []string{"test/hold"}
	c := fake.NewClientBuilder().WithObjects(node).Build()
	r := NewNodeReconciler(c, ledger.New(), captureLogger(&lines))
	reconcileNode(t, r)

	if err := c.Delete(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	reconcileNode(t, r)
	removeFinalizers(t, c, node)
	reconcileNode(t, r)
	expectLines(t, lines,
		[]string{`"change"="added"`, `"deleted_at"=""`},
		[]string{`"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"change"="removed"`},
	)
	if strings.Contains(lines[1], `"deleted_at"=""`) {
		t.Errorf("line 1 = %s, want deleted_at set", lines[1])
	}
	if _, ok := r.known.get(nodeReq.NamespacedName); ok {
		t.Fatal("store still holds the removed Node")
	}
}

func TestNodeReconcileN4LabelsIgnored(t *testing.T) {
	var lines []string
	node := testNode("a")
	c := fake.NewClientBuilder().WithObjects(node).Build()
	r := NewNodeReconciler(c, ledger.New(), captureLogger(&lines))
	reconcileNode(t, r)

	node.Labels = map[string]string{"a": "b"}
	node.Spec.Taints = []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}
	if err := c.Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	reconcileNode(t, r)
	expectLines(t, lines, []string{`"change"="added"`})
}

func TestNodeReconcilerFeedsLedger(t *testing.T) {
	created := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 3, 10, 7, 46, 0, time.UTC)
	node := testNode("a")
	node.CreationTimestamp = metav1.NewTime(created)
	c := fake.NewClientBuilder().WithObjects(node).Build()
	l := ledger.New()
	r := NewNodeReconciler(c, l, logr.Discard())
	r.now = func() time.Time { return end }
	reconcileNode(t, r)

	nodes := l.Build(wideWindow())[0].Nodes
	if len(nodes) != 1 || nodes[0].Uid != "a" || nodes[0].EndedAt != nil {
		t.Fatalf("nodes = %v, want one running Node a", nodes)
	}
	if err := c.Delete(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	reconcileNode(t, r)
	nodes = l.Build(wideWindow())[0].Nodes
	if len(nodes) != 1 || !nodes[0].EndedAt.AsTime().Equal(end) {
		t.Fatalf("nodes = %v, want Node a ended at %v", nodes, end)
	}
}
