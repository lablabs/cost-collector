package controller

import (
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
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
			Conditions: []corev1.PodCondition{{Type: corev1.ContainersReady}},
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
	wantSpec := corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c"}}}
	if !reflect.DeepEqual(got.Spec, wantSpec) {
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

func TestCacheOptionsCoversPodNodeAndNamespace(t *testing.T) {
	by := CacheOptions().ByObject
	if len(by) != 3 {
		t.Fatalf("len = %d", len(by))
	}
	for o, b := range by {
		if b.Transform == nil {
			t.Fatalf("nil transform for %T", o)
		}
	}
}

func TestStripPodKeepsLedgerFields(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	fin := metav1.NewTime(t0.Add(time.Minute))
	yes := true
	always := corev1.ContainerRestartPolicyAlways
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			UID: "u1", Name: "p", Namespace: "ns",
			Labels: map[string]string{"app": "x"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "StatefulSet", Name: "db", Controller: &yes},
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "n1",
			Overhead: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
			Containers: []corev1.Container{{
				Name:  "c",
				Image: "img",
				Env:   []corev1.EnvVar{{Name: "A", Value: "b"}},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")},
					Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
				},
			}},
			InitContainers: []corev1.Container{{
				Name:          "i",
				Image:         "img",
				RestartPolicy: &always,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")},
				},
			}},
			Volumes: []corev1.Volume{{Name: "v"}},
		},
		Status: corev1.PodStatus{
			Phase:    corev1.PodSucceeded,
			QOSClass: corev1.PodQOSBurstable,
			Message:  "m",
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(t0)},
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "c", RestartCount: 3, Image: "img",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: fin, Reason: "Completed"}},
			}},
		},
	}
	want := ledger.NewPodEntry(p.DeepCopy())
	out, err := stripPod(p)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Pod)
	if g := ledger.NewPodEntry(got); !reflect.DeepEqual(g, want) {
		t.Fatalf("entry = %+v, want %+v", g, want)
	}
	if got.Spec.Containers[0].Env != nil || got.Spec.Containers[0].Image != "" || got.Spec.Volumes != nil {
		t.Fatalf("spec not stripped: %+v", got.Spec)
	}
	if len(got.Status.Conditions) != 2 || got.Status.Conditions[0].Type != corev1.PodScheduled ||
		got.Status.Conditions[1].Type != corev1.PodReady ||
		got.Status.Message != "" || got.Status.ContainerStatuses[0].RestartCount != 0 {
		t.Fatalf("status not stripped: %+v", got.Status)
	}
}

func TestStripPodKeepsTerminalEndFields(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	terminated := func(ts time.Time) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(ts), Reason: "Error", ExitCode: 1}}
	}
	conditions := []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(t0)},
		{Type: corev1.ContainersReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(t0.Add(time.Minute))},
		{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(t0.Add(3 * time.Minute)), Reason: "PodFailed"},
	}
	tests := []struct {
		name string
		pod  *corev1.Pod
		end  time.Time
	}{
		{"init container finishedAt", &corev1.Pod{Status: corev1.PodStatus{
			Phase:      corev1.PodFailed,
			Conditions: conditions,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "init", RestartCount: 2, Image: "img", State: terminated(t0.Add(2 * time.Minute))},
			},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "c"}},
		}}, t0.Add(2 * time.Minute)},
		{"ready condition", &corev1.Pod{Status: corev1.PodStatus{
			Phase:      corev1.PodFailed,
			Conditions: conditions,
		}}, t0.Add(3 * time.Minute)},
		{"pod-level resources", &corev1.Pod{
			Spec: corev1.PodSpec{
				Resources: &corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
				},
				Containers: []corev1.Container{{Name: "c"}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: conditions},
		}, time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := ledger.NewPodEntry(tc.pod.DeepCopy())
			if !want.EndedAt.Equal(tc.end) {
				t.Fatalf("unstripped EndedAt = %v, want %v", want.EndedAt, tc.end)
			}
			out, err := stripPod(tc.pod)
			if err != nil {
				t.Fatal(err)
			}
			got := out.(*corev1.Pod)
			if g := ledger.NewPodEntry(got); !reflect.DeepEqual(g, want) {
				t.Fatalf("entry = %+v, want %+v", g, want)
			}
			for _, cs := range got.Status.InitContainerStatuses {
				if cs.RestartCount != 0 || cs.Image != "" || (cs.State.Terminated != nil && cs.State.Terminated.Reason != "") {
					t.Fatalf("init container status not stripped: %+v", cs)
				}
			}
			for _, c := range got.Status.Conditions {
				if c.Type == corev1.ContainersReady || c.Reason != "" {
					t.Fatalf("condition not stripped: %+v", c)
				}
			}
		})
	}
}

func TestStripNodeKeepsLedgerFields(t *testing.T) {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{UID: "n1", Name: "n", Labels: map[string]string{"l": "v"}},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///x"},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("3900m")},
			Images:      []corev1.ContainerImage{{Names: []string{"i"}}},
		},
	}
	want := ledger.NewNodeEntry(n.DeepCopy())
	out, err := stripNode(n)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Node)
	if g := ledger.NewNodeEntry(got); !reflect.DeepEqual(g, want) {
		t.Fatalf("entry = %+v, want %+v", g, want)
	}
	if got.Status.Images != nil {
		t.Fatalf("images kept: %+v", got.Status.Images)
	}
}

func TestStripNamespace(t *testing.T) {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			UID: "x", Name: "ns", Labels: map[string]string{"l": "v"},
			Annotations:   map[string]string{"a": "b"},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "m"}},
		},
		Spec:   corev1.NamespaceSpec{Finalizers: []corev1.FinalizerName{"kubernetes"}},
		Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
	}
	out, err := stripNamespace(ns)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Namespace)
	if got.ManagedFields != nil || got.Annotations != nil || got.Spec.Finalizers != nil || got.Status.Phase != "" {
		t.Fatalf("not stripped: %+v", got)
	}
	if got.UID != "x" || got.Labels["l"] != "v" {
		t.Fatalf("kept fields lost: %+v", got)
	}
}
