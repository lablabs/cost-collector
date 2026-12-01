package clusterid

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestGetClusterID(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "abc-123"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns).Build()
	got, err := Get(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got != "abc-123" {
		t.Errorf("Get() = %q, want abc-123", got)
	}

	empty := fake.NewClientBuilder().WithScheme(scheme).Build()
	_, err = Get(context.Background(), empty)
	if err == nil || !strings.Contains(err.Error(), "kube-system") {
		t.Errorf("Get() error = %v, want an error that contains kube-system", err)
	}
}
