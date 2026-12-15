package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// captureLogger returns a logger that appends each line to lines.
func captureLogger(lines *[]string) logr.Logger {
	return funcr.New(func(prefix, args string) {
		*lines = append(*lines, prefix+" "+args)
	}, funcr.Options{})
}

func testPod(uid, phase string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "web", UID: types.UID(uid)},
		Spec:       corev1.PodSpec{NodeName: "n1"},
		Status:     corev1.PodStatus{Phase: corev1.PodPhase(phase)},
	}
}

var podReq = reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "app", Name: "web"}}

func reconcilePod(t *testing.T, r *PodReconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), podReq); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

func TestPodReconcileAdded(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Pending")).Build()
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines)))
	if len(lines) != 1 || !strings.Contains(lines[0], `"change"="added"`) || !strings.Contains(lines[0], `"node_name"="n1"`) ||
		!strings.Contains(lines[0], `"changed"=[]`) {
		t.Fatalf("lines = %v, want one added line", lines)
	}
}

func TestPodReconcileNoChange(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Pending")).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)
	reconcilePod(t, r)
	if len(lines) != 1 {
		t.Fatalf("lines = %v, want one line", lines)
	}
}

func TestPodReconcileUpdated(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodRunning
	pod.Status.StartTime = &metav1.Time{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="updated"`) ||
		!strings.Contains(lines[1], `"changed"=["phase" "started_at"]`) {
		t.Fatalf("lines = %v, want updated line with phase and started_at", lines)
	}
}

func TestPodReconcilePendingToFailed(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	pod.Spec.NodeName = ""
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodFailed
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="updated"`) || !strings.Contains(lines[1], `"changed"=["phase"]`) {
		t.Fatalf("lines = %v, want updated line with phase only", lines)
	}
}

func TestPodReconcileRemoved(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 2 || !strings.Contains(lines[1], `"change"="removed"`) || !strings.Contains(lines[1], `"uid"="a"`) ||
		!strings.Contains(lines[1], `"changed"=[]`) {
		t.Fatalf("lines = %v, want removed line with uid a", lines)
	}
	if _, ok := r.known.get(podReq.NamespacedName); ok {
		t.Fatal("store still holds the removed Pod")
	}
}

func TestPodReconcileRecreatedSameName(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), testPod("b", "Running")); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if len(lines) != 3 ||
		!strings.Contains(lines[1], `"change"="removed"`) || !strings.Contains(lines[1], `"uid"="a"`) ||
		!strings.Contains(lines[2], `"change"="added"`) || !strings.Contains(lines[2], `"uid"="b"`) {
		t.Fatalf("lines = %v, want removed a then added b", lines)
	}
}

func TestPodReconcileUnknownNotFound(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().Build()
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines)))
	if len(lines) != 0 {
		t.Fatalf("lines = %v, want none", lines)
	}
}

type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return context.DeadlineExceeded
}

func TestPodReconcileGetError(t *testing.T) {
	r := NewPodReconciler(failingReader{}, ledger.New(), logr.Discard())
	if _, err := r.Reconcile(context.Background(), podReq); err == nil {
		t.Fatal("Reconcile() error = nil, want error")
	}
}

// expectLines fails the test when lines does not have one entry for each want, or when line i misses a substring of want[i].
func expectLines(t *testing.T, lines []string, want ...[]string) {
	t.Helper()
	if len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(want), strings.Join(lines, "\n"))
	}
	for i, subs := range want {
		for _, s := range subs {
			if !strings.Contains(lines[i], s) {
				t.Errorf("line %d = %s\nwant substring %s", i, lines[i], s)
			}
		}
	}
}

// removeFinalizers clears the finalizers of obj, so the fake client removes an object that is marked for delete.
func removeFinalizers(t *testing.T, c client.Client, obj client.Object) {
	t.Helper()
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(obj), obj); err != nil {
		t.Fatal(err)
	}
	obj.SetFinalizers(nil)
	if err := c.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

func TestPodReconcileP2Bound(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	pod.Spec.NodeName = ""
	c := fake.NewClientBuilder().WithObjects(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	pod.Spec.NodeName = "n1"
	if err := c.Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	expectLines(t, lines,
		[]string{`"change"="added"`, `"node_name"=""`},
		[]string{`"change"="updated"`, `"changed"=["node_name"]`, `"node_name"="n1"`},
	)
}

func TestPodReconcileP3CreatedBound(t *testing.T) {
	var lines []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Running")).Build()
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines)))
	expectLines(t, lines, []string{`"change"="added"`, `"node_name"="n1"`, `"phase"="Running"`})
}

func TestPodReconcileP4Unschedulable(t *testing.T) {
	var lines []string
	pod := testPod("a", "Pending")
	pod.Spec.NodeName = ""
	c := fake.NewClientBuilder().WithObjects(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	for range 3 {
		reconcilePod(t, r)
	}
	expectLines(t, lines, []string{`"change"="added"`, `"node_name"=""`})
}

func TestPodReconcileP8JobSucceeded(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodSucceeded
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	expectLines(t, lines,
		[]string{`"change"="added"`},
		[]string{`"change"="updated"`, `"changed"=["phase"]`, `"phase"="Succeeded"`},
		[]string{`"change"="removed"`, `"phase"="Succeeded"`},
	)
}

func TestPodReconcileP9Evicted(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	pod.Status.Phase = corev1.PodFailed
	pod.Status.Reason = "Evicted"
	if err := c.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	expectLines(t, lines,
		[]string{`"change"="added"`},
		[]string{`"change"="updated"`, `"changed"=["phase"]`, `"phase"="Failed"`},
	)
}

func TestPodReconcileP10DeleteStarts(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	pod.Finalizers = []string{"test/hold"}
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	if rec, ok := r.known.get(podReq.NamespacedName); !ok || rec.DeletedAt == "" {
		t.Fatalf("store = %+v, %v; want the Pod with deleted_at", rec, ok)
	}
	removeFinalizers(t, c, pod)
	reconcilePod(t, r)
	if _, ok := r.known.get(podReq.NamespacedName); ok {
		t.Fatal("store still holds the removed Pod")
	}
	expectLines(t, lines,
		[]string{`"change"="added"`, `"deleted_at"=""`},
		[]string{`"change"="updated"`, `"changed"=["deleted_at"]`},
		[]string{`"change"="removed"`},
	)
	if strings.Contains(lines[1], `"deleted_at"=""`) || strings.Contains(lines[2], `"deleted_at"=""`) {
		t.Errorf("lines = %v, want deleted_at set after the delete starts", lines)
	}
}

func TestPodReconcileP12ForceDelete(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	c := fake.NewClientBuilder().WithObjects(pod).WithStatusSubresource(pod).Build()
	r := NewPodReconciler(c, ledger.New(), captureLogger(&lines))
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	expectLines(t, lines,
		[]string{`"change"="added"`},
		[]string{`"change"="removed"`, `"deleted_at"=""`, `"node_name"="n1"`},
	)
}

func TestPodReconcileN9UnknownNode(t *testing.T) {
	var lines []string
	pod := testPod("a", "Running")
	pod.Spec.NodeName = "ghost"
	c := fake.NewClientBuilder().WithObjects(pod).Build()
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines)))
	expectLines(t, lines, []string{`"change"="added"`, `"node_name"="ghost"`})
}

func TestPodReconcileA1Restart(t *testing.T) {
	var lines1, lines2 []string
	c := fake.NewClientBuilder().WithObjects(testPod("a", "Running")).Build()
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines1)))
	reconcilePod(t, NewPodReconciler(c, ledger.New(), captureLogger(&lines2)))
	expectLines(t, lines1, []string{`"change"="added"`, `"uid"="a"`})
	expectLines(t, lines2, []string{`"change"="added"`, `"uid"="a"`})
}

// ledgerPods returns the Pods of a wide report window of l.
func ledgerPods(l *ledger.Ledger) []*costv1.PodUsage {
	var pods []*costv1.PodUsage
	for _, r := range l.Build(wideWindow()) {
		pods = append(pods, r.Pods...)
	}
	return pods
}

// wideWindow returns build parameters that cover the test times.
func wideWindow() ledger.BuildParams {
	return ledger.BuildParams{
		WindowStart:  time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		WindowEnd:    time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC),
		ObservedFrom: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		ObservedTo:   time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC),
	}
}

func scheduledPod(uid string, at time.Time) *corev1.Pod {
	p := testPod(uid, "Running")
	p.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at)},
	}
	return p
}

func TestPodReconcilerFeedsLedger(t *testing.T) {
	sched := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 3, 10, 7, 46, 0, time.UTC)
	pod := scheduledPod("a", sched)
	c := fake.NewClientBuilder().WithObjects(pod).Build()
	l := ledger.New()
	r := NewPodReconciler(c, l, logr.Discard())
	r.now = func() time.Time { return end }
	reconcilePod(t, r)

	pods := ledgerPods(l)
	if len(pods) != 1 || pods[0].Uid != "a" || pods[0].EndedAt != nil {
		t.Fatalf("pods = %v, want one running Pod a", pods)
	}
	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)
	pods = ledgerPods(l)
	if len(pods) != 1 || !pods[0].EndedAt.AsTime().Equal(end) || pods[0].EndReason != costv1.EndReason_END_REASON_DELETED {
		t.Fatalf("pods = %v, want Pod a ended at %v as DELETED", pods, end)
	}
}

func TestPodReconcilerUIDChangeEndsOldPod(t *testing.T) {
	sched := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	old := scheduledPod("a", sched)
	c := fake.NewClientBuilder().WithObjects(old).Build()
	l := ledger.New()
	r := NewPodReconciler(c, l, logr.Discard())
	r.now = func() time.Time { return now }
	reconcilePod(t, r)

	if err := c.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), scheduledPod("b", now)); err != nil {
		t.Fatal(err)
	}
	reconcilePod(t, r)

	byUID := map[string]*costv1.PodUsage{}
	for _, p := range ledgerPods(l) {
		byUID[p.Uid] = p
	}
	if a := byUID["a"]; a == nil || a.EndedAt == nil || a.EndReason != costv1.EndReason_END_REASON_DELETED {
		t.Fatalf("old Pod = %v, want ended DELETED", a)
	}
	if b := byUID["b"]; b == nil || b.EndedAt != nil {
		t.Fatalf("new Pod = %v, want running", b)
	}
}
