package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// A nil ledger (transport none) must not stop the reconcilers from logging records.
func TestReconcilersWithNilLedger(t *testing.T) {
	ctx := context.Background()
	var lines []string
	pod := testPod("a", "Running")
	node := testNode("n")
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app", UID: "ns1"}}
	c := fake.NewClientBuilder().WithObjects(pod, node, ns).Build()
	pr := NewPodReconciler(c, nil, captureLogger(&lines))
	nr := NewNodeReconciler(c, nil, captureLogger(&lines))
	nsr := NewNamespaceReconciler(c, nil)
	nsReq := reconcile.Request{NamespacedName: types.NamespacedName{Name: "app"}}

	reconcilePod(t, pr)
	reconcileNode(t, nr)
	if _, err := nsr.Reconcile(ctx, nsReq); err != nil {
		t.Fatal(err)
	}
	// A new uid ends the old Pod. A delete ends the new Pod, the Node and the Namespace.
	if err := c.Delete(ctx, pod); err != nil {
		t.Fatal(err)
	}
	podB := testPod("b", "Running")
	if err := c.Create(ctx, podB); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, pr)
	if err := c.Delete(ctx, podB); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, pr)
	if err := c.Delete(ctx, node); err != nil {
		t.Fatal(err)
	}
	reconcileNode(t, nr)
	if err := c.Delete(ctx, ns); err != nil {
		t.Fatal(err)
	}
	if _, err := nsr.Reconcile(ctx, nsReq); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 6 {
		t.Fatalf("lines = %v, want 6 record lines", lines)
	}
}
