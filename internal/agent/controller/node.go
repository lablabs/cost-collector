package controller

import (
	"context"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// NodeReconciler logs a record when a cost-relevant field of a Node changes.
type NodeReconciler struct {
	Client client.Reader
	Log    logr.Logger
	known  *store[NodeRecord]
}

// NewNodeReconciler returns a NodeReconciler with an empty store.
func NewNodeReconciler(c client.Reader, log logr.Logger) *NodeReconciler {
	return &NodeReconciler{Client: c, Log: log, known: newStore[NodeRecord]()}
}

// Reconcile compares the Node with the stored record and logs added, updated or removed.
func (r *NodeReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var node corev1.Node
	if err := r.Client.Get(ctx, req.NamespacedName, &node); err != nil {
		if !apierrors.IsNotFound(err) {
			return reconcile.Result{}, err
		}
		if old, ok := r.known.get(req.NamespacedName); ok {
			r.log("removed", nil, old)
			r.known.delete(req.NamespacedName)
		}
		return reconcile.Result{}, nil
	}
	rec := NewNodeRecord(&node)
	old, ok := r.known.get(req.NamespacedName)
	switch {
	case !ok:
		r.log("added", nil, rec)
	case old.UID != rec.UID:
		r.log("removed", nil, old)
		r.log("added", nil, rec)
	default:
		if changed := rec.Diff(old); len(changed) > 0 {
			r.log("updated", changed, rec)
		}
	}
	r.known.set(req.NamespacedName, rec)
	return reconcile.Result{}, nil
}

// log writes one node record line. An empty changed list is logged as an empty list.
func (r *NodeReconciler) log(change string, changed []string, rec NodeRecord) {
	if changed == nil {
		changed = []string{}
	}
	r.Log.Info("node record", append([]any{"change", change, "changed", changed}, rec.KeysAndValues()...)...)
}

// SetupWithManager registers the NodeReconciler with the manager.
func (r *NodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("node-records").
		For(&corev1.Node{}, builder.WithPredicates(nodeTrigger())).
		Complete(r)
}
