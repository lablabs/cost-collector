package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func updateEvent(oldObj, newObj client.Object) event.UpdateEvent {
	return event.UpdateEvent{ObjectOld: oldObj, ObjectNew: newObj}
}

func TestPodTrigger(t *testing.T) {
	now := metav1.Now()
	base := func() *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", ResourceVersion: "1"}}
	}
	mod := func(f func(p *corev1.Pod)) *corev1.Pod {
		p := base()
		f(p)
		return p
	}
	pred := podTrigger()

	if !pred.Create(event.CreateEvent{Object: base()}) {
		t.Error("create: want true")
	}
	if !pred.Delete(event.DeleteEvent{Object: base()}) {
		t.Error("delete: want true")
	}
	if pred.Generic(event.GenericEvent{Object: base()}) {
		t.Error("generic: want false")
	}

	updates := []struct {
		name string
		new  *corev1.Pod
		want bool
	}{
		{"resourceVersion only", mod(func(p *corev1.Pod) { p.ResourceVersion = "2" }), false},
		{"conditions only", mod(func(p *corev1.Pod) {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}), false},
		{"startTime only", mod(func(p *corev1.Pod) { p.Status.StartTime = &now }), false},
		{"P7 restartCount only", mod(func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", RestartCount: 1}}
		}), false},
		{"P7 podIP only", mod(func(p *corev1.Pod) { p.Status.PodIP = "10.0.0.1" }), false},
		{"nodeName", mod(func(p *corev1.Pod) { p.Spec.NodeName = "n1" }), true},
		{"phase", mod(func(p *corev1.Pod) { p.Status.Phase = corev1.PodRunning }), true},
		{"deletionTimestamp", mod(func(p *corev1.Pod) { p.DeletionTimestamp = &now }), true},
	}
	for _, tc := range updates {
		t.Run(tc.name, func(t *testing.T) {
			if got := pred.Update(updateEvent(base(), tc.new)); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("wrong type", func(t *testing.T) {
		if pred.Update(updateEvent(&corev1.Node{}, base())) {
			t.Error("want false")
		}
	})
}

func TestNodeTrigger(t *testing.T) {
	now := metav1.Now()
	base := func() *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", ResourceVersion: "1"}}
	}
	mod := func(f func(n *corev1.Node)) *corev1.Node {
		n := base()
		f(n)
		return n
	}
	pred := nodeTrigger()

	if !pred.Create(event.CreateEvent{Object: base()}) {
		t.Error("create: want true")
	}
	if !pred.Delete(event.DeleteEvent{Object: base()}) {
		t.Error("delete: want true")
	}
	if pred.Generic(event.GenericEvent{Object: base()}) {
		t.Error("generic: want false")
	}

	updates := []struct {
		name string
		new  *corev1.Node
		want bool
	}{
		{"conditions only", mod(func(n *corev1.Node) {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
		}), false},
		{"images only", mod(func(n *corev1.Node) {
			n.Status.Images = []corev1.ContainerImage{{Names: []string{"a"}}}
		}), false},
		{"labels (ledger entry)", mod(func(n *corev1.Node) { n.Labels = map[string]string{"a": "b"} }), true},
		{"N4 taints only", mod(func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}
		}), false},
		{"providerID", mod(func(n *corev1.Node) { n.Spec.ProviderID = "aws://x" }), true},
		{"deletionTimestamp", mod(func(n *corev1.Node) { n.DeletionTimestamp = &now }), true},
	}
	for _, tc := range updates {
		t.Run(tc.name, func(t *testing.T) {
			if got := pred.Update(updateEvent(base(), tc.new)); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("wrong type", func(t *testing.T) {
		if pred.Update(updateEvent(&corev1.Pod{}, base())) {
			t.Error("want false")
		}
	})
}

func TestTriggerDeleteStateUnknown(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns"}}
	if !podTrigger().Delete(event.DeleteEvent{Object: pod, DeleteStateUnknown: true}) {
		t.Error("pod delete with unknown state: want true")
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}}
	if !nodeTrigger().Delete(event.DeleteEvent{Object: node, DeleteStateUnknown: true}) {
		t.Error("node delete with unknown state: want true")
	}
}

func TestPodTriggerLabelChange(t *testing.T) {
	base := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", Labels: map[string]string{"a": "1"}}}
	pred := podTrigger()

	labels := base.DeepCopy()
	labels.Labels["a"] = "2"
	if !pred.Update(updateEvent(base, labels)) {
		t.Error("label change: want true")
	}
	annot := base.DeepCopy()
	annot.Annotations = map[string]string{"x": "y"}
	if pred.Update(updateEvent(base, annot)) {
		t.Error("annotation change: want false")
	}
}

func TestPodTriggerRequestChange(t *testing.T) {
	mk := func(cpu string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)},
				},
			}}},
		}
	}
	if !podTrigger().Update(updateEvent(mk("100m"), mk("200m"))) {
		t.Error("request change: want true")
	}
	if podTrigger().Update(updateEvent(mk("100m"), mk("100m"))) {
		t.Error("same request: want false")
	}
}

func TestNodeTriggerAllocatableChange(t *testing.T) {
	mk := func(cpu string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "n"},
			Status:     corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}},
		}
	}
	pred := nodeTrigger()
	if !pred.Update(updateEvent(mk("3"), mk("4"))) {
		t.Error("allocatable change: want true")
	}
	imgs := mk("3")
	imgs.Status.Images = []corev1.ContainerImage{{Names: []string{"a"}}}
	if pred.Update(updateEvent(mk("3"), imgs)) {
		t.Error("images change: want false")
	}
}
