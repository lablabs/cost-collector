package ledger

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

func at(h, m, s int) time.Time { return time.Date(2026, 12, 3, h, m, s, 0, time.UTC) }

func container(cpu, mem string) corev1.Container {
	rl := corev1.ResourceList{}
	if cpu != "" {
		rl[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	if mem != "" {
		rl[corev1.ResourceMemory] = resource.MustParse(mem)
	}
	return corev1.Container{Resources: corev1.ResourceRequirements{Requests: rl}}
}

func TestNewPodEntryRunning(t *testing.T) {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			UID: "u1", Namespace: "ns", Name: "web-7d9f-x",
			Labels: map[string]string{"pod-template-hash": "7d9f"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: "web-7d9f", Controller: ptr(true)},
			},
		},
		Spec: corev1.PodSpec{
			NodeName:   "n1",
			Containers: []corev1.Container{container("250m", "256Mi"), container("250m", "256Mi")},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at(10, 7, 31))},
			},
		},
	}
	e := NewPodEntry(p)
	if !e.ScheduledAt.Equal(at(10, 7, 31)) {
		t.Errorf("ScheduledAt = %v", e.ScheduledAt)
	}
	if !e.EndedAt.IsZero() || e.EndReason != costv1.EndReason_END_REASON_UNSPECIFIED {
		t.Errorf("EndedAt = %v, EndReason = %v", e.EndedAt, e.EndReason)
	}
	if e.Requests["cpu"] != 500 || e.Requests["memory"] != 536870912 {
		t.Errorf("Requests = %v", e.Requests)
	}
	if e.Workload != (Workload{Kind: "Deployment", Name: "web"}) {
		t.Errorf("Workload = %v", e.Workload)
	}
	if e.UID != "u1" || e.Namespace != "ns" || e.Name != "web-7d9f-x" || e.NodeName != "n1" {
		t.Errorf("identity = %+v", e)
	}
	if e.Limits == nil {
		t.Errorf("Limits is nil")
	}
}

func TestNewPodEntryInitContainer(t *testing.T) {
	p := &corev1.Pod{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{container("1", "")},
		Containers:     []corev1.Container{container("200m", "")},
	}}
	e := NewPodEntry(p)
	if e.Requests["cpu"] != 1000 {
		t.Errorf("Requests = %v", e.Requests)
	}
}

func TestNewPodEntrySucceeded(t *testing.T) {
	term := func(ts time.Time) corev1.ContainerStatus {
		return corev1.ContainerStatus{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(ts)}}}
	}
	p := &corev1.Pod{Status: corev1.PodStatus{
		Phase:             corev1.PodSucceeded,
		ContainerStatuses: []corev1.ContainerStatus{term(at(10, 1, 0)), term(at(10, 3, 0))},
	}}
	e := NewPodEntry(p)
	if !e.EndedAt.Equal(at(10, 3, 0)) || e.EndReason != costv1.EndReason_END_REASON_SUCCEEDED {
		t.Errorf("EndedAt = %v, EndReason = %v", e.EndedAt, e.EndReason)
	}
}

func TestNewPodEntryTerminalEndFallback(t *testing.T) {
	finished := func(ts time.Time) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(ts)}}
	}
	scheduled := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at(10, 0, 0))}
	ready := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(at(10, 4, 0))}
	tests := []struct {
		name   string
		status corev1.PodStatus
		want   time.Time
	}{
		{"init container finishedAt", corev1.PodStatus{
			Phase:      corev1.PodFailed,
			Conditions: []corev1.PodCondition{scheduled, ready},
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "a", State: finished(at(10, 1, 0))}, {Name: "b", State: finished(at(10, 2, 0))},
			},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "c"}},
		}, at(10, 2, 0)},
		{"container wins over init container", corev1.PodStatus{
			Phase:                 corev1.PodSucceeded,
			Conditions:            []corev1.PodCondition{scheduled, ready},
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "a", State: finished(at(10, 1, 0))}},
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "c", State: finished(at(10, 3, 0))}},
		}, at(10, 3, 0)},
		{"ready condition", corev1.PodStatus{
			Phase:      corev1.PodFailed,
			Conditions: []corev1.PodCondition{scheduled, ready},
		}, at(10, 4, 0)},
		{"scheduled time", corev1.PodStatus{
			Phase:      corev1.PodFailed,
			Conditions: []corev1.PodCondition{scheduled},
		}, at(10, 0, 0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := NewPodEntry(&corev1.Pod{Status: tc.status})
			if !e.EndedAt.Equal(tc.want) {
				t.Errorf("EndedAt = %v, want %v", e.EndedAt, tc.want)
			}
		})
	}
}

func TestNewPodEntryRunningIgnoresReady(t *testing.T) {
	p := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodRunning,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at(10, 0, 0))},
			{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at(10, 1, 0))},
		},
	}}
	if e := NewPodEntry(p); !e.EndedAt.IsZero() {
		t.Errorf("EndedAt = %v, want zero", e.EndedAt)
	}
}

func TestNewPodEntryPending(t *testing.T) {
	p := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(at(10, 0, 0))},
		},
	}}
	e := NewPodEntry(p)
	if !e.ScheduledAt.IsZero() {
		t.Errorf("ScheduledAt = %v", e.ScheduledAt)
	}
}

func TestNewPodEntryWorkload(t *testing.T) {
	tests := []struct {
		name   string
		labels map[string]string
		owners []metav1.OwnerReference
		want   Workload
	}{
		{"statefulset", nil, []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", Controller: ptr(true)}}, Workload{"StatefulSet", "db"}},
		{"replicaset without hash", nil, []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc", Controller: ptr(true)}}, Workload{"ReplicaSet", "web-abc"}},
		{"not controller", nil, []metav1.OwnerReference{{Kind: "Job", Name: "x", Controller: ptr(false)}}, Workload{}},
		{"no owner", nil, nil, Workload{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: tc.labels, OwnerReferences: tc.owners}}
			if got := NewPodEntry(p).Workload; got != tc.want {
				t.Errorf("Workload = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewNodeEntry(t *testing.T) {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{UID: "nu", Name: "n1", Labels: map[string]string{"a": "b"}, CreationTimestamp: metav1.NewTime(at(9, 0, 0))},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///x"},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1930m")},
		},
	}
	e := NewNodeEntry(n)
	if e.Capacity["cpu"] != 2000 || e.Capacity["memory"] != 8589934592 || e.Allocatable["cpu"] != 1930 {
		t.Errorf("Capacity = %v, Allocatable = %v", e.Capacity, e.Allocatable)
	}
	if e.UID != "nu" || e.Name != "n1" || e.ProviderID != "aws:///x" || e.Labels["a"] != "b" || !e.CreatedAt.Equal(at(9, 0, 0)) {
		t.Errorf("entry = %+v", e)
	}
}

func TestNewNamespaceEntry(t *testing.T) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{UID: "x", Name: "team", Labels: map[string]string{"k": "v"}}}
	e := NewNamespaceEntry(ns)
	if e.UID != "x" || e.Name != "team" || e.Labels["k"] != "v" {
		t.Errorf("entry = %+v", e)
	}
}

func ptr[T any](v T) *T { return &v }
