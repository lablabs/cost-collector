package controller

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/conversion"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// entryEquality compares ledger entries; it also compares time.Time values with Equal.
var entryEquality = func() conversion.Equalities {
	eq := equality.Semantic.Copy()
	if err := eq.AddFunc(func(a, b time.Time) bool { return a.Equal(b) }); err != nil {
		panic(err)
	}
	return eq
}()

// podTrigger passes events that change a PodRecord field or a PodEntry of the ledger.
func podTrigger() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldPod, ok1 := e.ObjectOld.(*corev1.Pod)
			newPod, ok2 := e.ObjectNew.(*corev1.Pod)
			if !ok1 || !ok2 {
				return false
			}
			return oldPod.Spec.NodeName != newPod.Spec.NodeName ||
				oldPod.Status.Phase != newPod.Status.Phase ||
				(oldPod.DeletionTimestamp == nil) != (newPod.DeletionTimestamp == nil) ||
				!entryEquality.DeepEqual(ledger.NewPodEntry(oldPod), ledger.NewPodEntry(newPod))
		},
	}
}

// nodeTrigger passes events that change a NodeRecord field or a NodeEntry of the ledger.
func nodeTrigger() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode, ok1 := e.ObjectOld.(*corev1.Node)
			newNode, ok2 := e.ObjectNew.(*corev1.Node)
			if !ok1 || !ok2 {
				return false
			}
			return oldNode.Spec.ProviderID != newNode.Spec.ProviderID ||
				(oldNode.DeletionTimestamp == nil) != (newNode.DeletionTimestamp == nil) ||
				!entryEquality.DeepEqual(ledger.NewNodeEntry(oldNode), ledger.NewNodeEntry(newNode))
		},
	}
}

// namespaceTrigger passes Namespace create, delete and label change events.
func namespaceTrigger() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			return !equality.Semantic.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels())
		},
	}
}
