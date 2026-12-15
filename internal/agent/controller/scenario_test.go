package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// scenario runs a Pod reconciler and a Node reconciler on one fake client, and writes both logs to one list.
type scenario struct {
	t     *testing.T
	c     client.Client
	pod   *corev1.Pod
	node  *corev1.Node
	pods  *PodReconciler
	nodes *NodeReconciler
	lines []string
}

// newScenario makes Node n1 (uid node-a) and Pod app/web (uid pod-a) on n1 in phase Running.
// podHold and nodeHold add a finalizer, so a delete first sets deletionTimestamp.
func newScenario(t *testing.T, podHold, nodeHold bool) *scenario {
	t.Helper()
	pod := testPod("pod-a", "Running")
	node := testNode("node-a")
	if podHold {
		pod.Finalizers = []string{"test/hold"}
	}
	if nodeHold {
		node.Finalizers = []string{"test/hold"}
	}
	s := &scenario{t: t, pod: pod, node: node}
	s.c = fake.NewClientBuilder().WithObjects(pod, node).WithStatusSubresource(pod, node).Build()
	s.pods = NewPodReconciler(s.c, ledger.New(), captureLogger(&s.lines))
	s.nodes = NewNodeReconciler(s.c, ledger.New(), captureLogger(&s.lines))
	return s
}

func (s *scenario) reconcilePod()  { s.t.Helper(); reconcilePod(s.t, s.pods) }
func (s *scenario) reconcileNode() { s.t.Helper(); reconcileNode(s.t, s.nodes) }

func (s *scenario) delete(obj client.Object) {
	s.t.Helper()
	if err := s.c.Delete(context.Background(), obj); err != nil {
		s.t.Fatal(err)
	}
}

// expectStoresEmpty fails the test when a store still holds the Pod or the Node.
func (s *scenario) expectStoresEmpty() {
	s.t.Helper()
	if _, ok := s.pods.known.get(podReq.NamespacedName); ok {
		s.t.Error("Pod store is not empty")
	}
	if _, ok := s.nodes.known.get(nodeReq.NamespacedName); ok {
		s.t.Error("Node store is not empty")
	}
}

func TestScenarioN5Drain(t *testing.T) {
	s := newScenario(t, true, true)
	s.reconcileNode()
	s.reconcilePod()

	s.delete(s.pod)
	s.reconcilePod()
	removeFinalizers(t, s.c, s.pod)
	s.reconcilePod()

	s.delete(s.node)
	s.reconcileNode()
	removeFinalizers(t, s.c, s.node)
	s.reconcileNode()

	s.reconcilePod()
	s.reconcileNode()

	expectLines(t, s.lines,
		[]string{`"node record"`, `"change"="added"`},
		[]string{`"pod record"`, `"change"="added"`, `"node_name"="n1"`},
		[]string{`"pod record"`, `"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"pod record"`, `"change"="removed"`, `"uid"="pod-a"`},
		[]string{`"node record"`, `"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"node record"`, `"change"="removed"`, `"uid"="node-a"`},
	)
	s.expectStoresEmpty()
}

func TestScenarioN6NodeDeletedNoDrain(t *testing.T) {
	// The sequence follows a real kind run: podgc first sets the orphan Pod to Failed,
	// then deletes it. The Pod gets deleted_at and is removed after the Node.
	s := newScenario(t, true, false)
	s.reconcileNode()
	s.reconcilePod()

	s.delete(s.node)
	s.reconcileNode()
	s.reconcilePod()
	if rec, ok := s.pods.known.get(podReq.NamespacedName); !ok || rec.NodeName != "n1" {
		t.Fatalf("Pod store = %+v, %v; want the Pod on n1 after the Node is removed", rec, ok)
	}

	s.pod.Status.Phase = corev1.PodFailed
	if err := s.c.Status().Update(context.Background(), s.pod); err != nil {
		t.Fatal(err)
	}
	s.reconcilePod()
	s.delete(s.pod)
	s.reconcilePod()
	removeFinalizers(t, s.c, s.pod)
	s.reconcilePod()

	expectLines(t, s.lines,
		[]string{`"node record"`, `"change"="added"`},
		[]string{`"pod record"`, `"change"="added"`},
		[]string{`"node record"`, `"change"="removed"`, `"uid"="node-a"`},
		[]string{`"pod record"`, `"change"="updated"`, `"changed"=["phase"]`, `"phase"="Failed"`},
		[]string{`"pod record"`, `"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"pod record"`, `"change"="removed"`, `"node_name"="n1"`, `"phase"="Failed"`},
	)
	s.expectStoresEmpty()
}

func TestScenarioN7NodeLost(t *testing.T) {
	s := newScenario(t, true, false)
	s.reconcileNode()
	s.reconcilePod()

	// The Node goes NotReady. The predicate drops this status update, so nothing reconciles.
	s.node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}
	if err := s.c.Status().Update(context.Background(), s.node); err != nil {
		t.Fatal(err)
	}

	s.delete(s.pod)
	s.reconcilePod()
	s.delete(s.node)
	s.reconcileNode()
	removeFinalizers(t, s.c, s.pod)
	s.reconcilePod()

	expectLines(t, s.lines,
		[]string{`"node record"`, `"change"="added"`},
		[]string{`"pod record"`, `"change"="added"`},
		[]string{`"pod record"`, `"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"node record"`, `"change"="removed"`},
		[]string{`"pod record"`, `"change"="removed"`, `"node_name"="n1"`},
	)
	if got := s.lines[4]; !strings.Contains(got, `"deleted_at"="2`) {
		t.Errorf("Pod removed line = %s, want deleted_at set", got)
	}
	s.expectStoresEmpty()
}
