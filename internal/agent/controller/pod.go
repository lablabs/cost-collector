package controller

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// PodReconciler logs a record when a cost-relevant field of a Pod changes.
type PodReconciler struct {
	Client client.Reader
	Log    logr.Logger
	known  *store[PodRecord]
	ledger *ledger.Ledger
	now    func() time.Time
}

// NewPodReconciler returns a PodReconciler with an empty store that feeds the ledger l. A nil l means no ledger.
func NewPodReconciler(c client.Reader, l *ledger.Ledger, log logr.Logger) *PodReconciler {
	return &PodReconciler{Client: c, Log: log, known: newStore[PodRecord](), ledger: l, now: time.Now}
}

// Reconcile compares the Pod with the stored record and logs added, updated or removed.
func (r *PodReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var pod corev1.Pod
	if err := r.Client.Get(ctx, req.NamespacedName, &pod); err != nil {
		if !apierrors.IsNotFound(err) {
			return reconcile.Result{}, err
		}
		if old, ok := r.known.get(req.NamespacedName); ok {
			r.log("removed", nil, old)
			r.endPod(old.UID)
			r.known.delete(req.NamespacedName)
		}
		return reconcile.Result{}, nil
	}
	rec := NewPodRecord(&pod)
	old, ok := r.known.get(req.NamespacedName)
	switch {
	case !ok:
		r.log("added", nil, rec)
	case old.UID != rec.UID:
		r.log("removed", nil, old)
		r.endPod(old.UID)
		r.log("added", nil, rec)
	default:
		if changed := rec.Diff(old); len(changed) > 0 {
			r.log("updated", changed, rec)
		}
	}
	r.known.set(req.NamespacedName, rec)
	if r.ledger != nil {
		r.ledger.UpsertPod(ledger.NewPodEntry(&pod))
	}
	return reconcile.Result{}, nil
}

// endPod ends the Pod uid in the ledger at the current time. It does nothing without a ledger.
func (r *PodReconciler) endPod(uid string) {
	if r.ledger != nil {
		r.ledger.EndPod(uid, r.now(), costv1.EndReason_END_REASON_DELETED)
	}
}

// log writes one pod record line. An empty changed list is logged as an empty list.
func (r *PodReconciler) log(change string, changed []string, rec PodRecord) {
	if changed == nil {
		changed = []string{}
	}
	r.Log.Info("pod record", append([]any{"change", change, "changed", changed}, rec.KeysAndValues()...)...)
}

// SetupWithManager registers the PodReconciler with the manager.
func (r *PodReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("pod-records").
		For(&corev1.Pod{}, builder.WithPredicates(podTrigger())).
		Complete(r)
}
