package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

func TestNamespaceReconciler(t *testing.T) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app", UID: "u1", Labels: map[string]string{"team": "a"}}}
	c := fake.NewClientBuilder().WithObjects(ns).Build()
	l := ledger.New()
	r := NewNamespaceReconciler(c, l)
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "app"}}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := l.Build(wideWindow())[0].Namespaces
	if len(got) != 1 || got[0].Name != "app" || got[0].Labels["team"] != "a" {
		t.Fatalf("namespaces = %v, want app with label", got)
	}
	if err := c.Delete(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := l.Build(wideWindow())[0].Namespaces; len(got) != 0 {
		t.Fatalf("namespaces = %v, want none", got)
	}
}
