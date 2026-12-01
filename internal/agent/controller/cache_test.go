package controller

import (
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestStripPod(t *testing.T) {
	now := metav1.NewTime(time.Unix(1700000000, 0))
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			UID: "u1", Name: "p", Namespace: "ns",
			Labels:            map[string]string{"app": "x"},
			Annotations:       map[string]string{"a": "b"},
			ManagedFields:     []metav1.ManagedFieldsEntry{{Manager: "kubelet"}},
			DeletionTimestamp: &now,
		},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, StartTime: &now, Message: "m",
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady}},
		},
	}
	out, err := stripPod(p)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Pod)
	if got.ManagedFields != nil || got.Annotations != nil {
		t.Fatalf("metadata not stripped: %+v", got.ObjectMeta)
	}
	if got.UID != "u1" || got.Labels["app"] != "x" || got.DeletionTimestamp == nil {
		t.Fatalf("metadata lost: %+v", got.ObjectMeta)
	}
	if !reflect.DeepEqual(got.Spec, corev1.PodSpec{NodeName: "n1"}) {
		t.Fatalf("spec = %+v", got.Spec)
	}
	if got.Status.Phase != corev1.PodRunning || got.Status.StartTime == nil ||
		got.Status.Conditions != nil || got.Status.Message != "" {
		t.Fatalf("status = %+v", got.Status)
	}
	again, err := stripPod(got.DeepCopy())
	if err != nil || !reflect.DeepEqual(again, out) {
		t.Fatalf("not idempotent: %v", err)
	}
	n := &corev1.Node{}
	if res, err := stripPod(n); err != nil || res != any(n) {
		t.Fatalf("non-Pod changed: %v", err)
	}
}

func TestStripNode(t *testing.T) {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			UID: "n1", Name: "n", Labels: map[string]string{"l": "v"},
			Annotations:   map[string]string{"a": "b"},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet"}},
		},
		Spec: corev1.NodeSpec{ProviderID: "aws:///x"},
		Status: corev1.NodeStatus{
			Images:     []corev1.ContainerImage{{Names: []string{"i"}}},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady}},
		},
	}
	out, err := stripNode(n)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Node)
	if !reflect.DeepEqual(got.Status, corev1.NodeStatus{}) || got.ManagedFields != nil || got.Annotations != nil {
		t.Fatalf("not stripped: %+v", got)
	}
	if got.Spec.ProviderID != "aws:///x" || got.Labels["l"] != "v" {
		t.Fatalf("kept fields lost: %+v", got)
	}
	p := &corev1.Pod{}
	if res, err := stripNode(p); err != nil || res != any(p) {
		t.Fatalf("non-Node changed: %v", err)
	}
}

func TestCacheOptionsCoversPodAndNode(t *testing.T) {
	by := CacheOptions().ByObject
	if len(by) != 2 {
		t.Fatalf("len = %d", len(by))
	}
	for o, b := range by {
		if b.Transform == nil {
			t.Fatalf("nil transform for %T", o)
		}
	}
}
