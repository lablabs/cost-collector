package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// NamespaceReconciler keeps the Namespace entries of the ledger up to date.
type NamespaceReconciler struct {
	Client client.Reader
	ledger *ledger.Ledger
}

// NewNamespaceReconciler returns a NamespaceReconciler that feeds the ledger l. A nil l means no ledger.
func NewNamespaceReconciler(c client.Reader, l *ledger.Ledger) *NamespaceReconciler {
	return &NamespaceReconciler{Client: c, ledger: l}
}

// Reconcile stores the Namespace in the ledger, or removes it when it is gone. Without a ledger, it does nothing.
func (r *NamespaceReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	if r.ledger == nil {
		return reconcile.Result{}, nil
	}
	var ns corev1.Namespace
	if err := r.Client.Get(ctx, req.NamespacedName, &ns); err != nil {
		if !apierrors.IsNotFound(err) {
			return reconcile.Result{}, err
		}
		r.ledger.DeleteNamespace(req.Name)
		return reconcile.Result{}, nil
	}
	r.ledger.UpsertNamespace(ledger.NewNamespaceEntry(&ns))
	return reconcile.Result{}, nil
}

// SetupWithManager registers the NamespaceReconciler with the manager.
func (r *NamespaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("namespace-entries").
		For(&corev1.Namespace{}, builder.WithPredicates(namespaceTrigger())).
		Complete(r)
}
