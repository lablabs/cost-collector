package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

func TestSeedLedger(t *testing.T) {
	sched := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	p2 := scheduledPod("b", sched)
	p2.Name = "web2"
	node := testNode("n-a")
	node.CreationTimestamp = metav1.NewTime(sched)
	c := fake.NewClientBuilder().WithObjects(
		scheduledPod("a", sched), p2, node,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app", UID: "ns1"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "ns2"}},
	).Build()
	l := ledger.New()
	if err := SeedLedger(c)(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	reports := l.Build(wideWindow())
	if got := len(reports[0].Pods); got != 2 {
		t.Errorf("pods = %d, want 2", got)
	}
	if got := len(reports[0].Nodes); got != 1 {
		t.Errorf("nodes = %d, want 1", got)
	}
	if got := len(reports[0].Namespaces); got != 2 {
		t.Errorf("namespaces = %d, want 2", got)
	}
}

func TestSeedLedgerFailedPodWithoutFinishedAt(t *testing.T) {
	sched := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ready := scheduledPod("ready", sched)
	ready.Name = "with-ready"
	ready.Status.Phase = corev1.PodFailed
	ready.Status.Conditions = append(ready.Status.Conditions, corev1.PodCondition{
		Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(sched.Add(5 * time.Minute)),
	})
	bare := scheduledPod("bare", sched)
	bare.Name = "bare"
	bare.Status.Phase = corev1.PodFailed
	bare.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c"}}
	c := fake.NewClientBuilder().WithObjects(ready, bare).Build()
	l := ledger.New()
	if err := SeedLedger(c)(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	pods := ledgerPods(l)
	// The Pod without any end time ran 0 s, so it is not in the report. It does not run up to the seed time.
	if len(pods) != 1 || pods[0].Uid != "ready" {
		t.Fatalf("pods = %v, want only Pod ready", pods)
	}
	if got := pods[0].RunSeconds; got != 300 {
		t.Errorf("run = %d, want 300", got)
	}
	if !pods[0].EndedAt.AsTime().Equal(sched.Add(5*time.Minute)) || pods[0].EndReason != costv1.EndReason_END_REASON_FAILED {
		t.Errorf("end = %v %v", pods[0].EndedAt.AsTime(), pods[0].EndReason)
	}
}
