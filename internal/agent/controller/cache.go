package controller

import (
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// CacheOptions returns cache options that strip Pods, Nodes and Namespaces to the fields the agent needs.
func CacheOptions() cache.Options {
	return cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Pod{}:       {Transform: stripPod},
			&corev1.Node{}:      {Transform: stripNode},
			&corev1.Namespace{}: {Transform: stripNamespace},
		},
	}
}

// stripPod keeps only the Pod fields that the agent records or puts in the ledger, and returns other types unchanged.
func stripPod(obj any) (any, error) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil
	}
	p.ManagedFields = nil
	p.Annotations = nil
	spec := corev1.PodSpec{NodeName: p.Spec.NodeName, Overhead: p.Spec.Overhead, Resources: p.Spec.Resources}
	for _, c := range p.Spec.Containers {
		spec.Containers = append(spec.Containers, corev1.Container{Name: c.Name, Resources: c.Resources})
	}
	for _, c := range p.Spec.InitContainers {
		spec.InitContainers = append(spec.InitContainers,
			corev1.Container{Name: c.Name, Resources: c.Resources, RestartPolicy: c.RestartPolicy})
	}
	status := corev1.PodStatus{Phase: p.Status.Phase, StartTime: p.Status.StartTime, QOSClass: p.Status.QOSClass}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled || c.Type == corev1.PodReady {
			status.Conditions = append(status.Conditions,
				corev1.PodCondition{Type: c.Type, Status: c.Status, LastTransitionTime: c.LastTransitionTime})
		}
	}
	status.InitContainerStatuses = stripContainerStatuses(p.Status.InitContainerStatuses)
	status.ContainerStatuses = stripContainerStatuses(p.Status.ContainerStatuses)
	p.Spec, p.Status = spec, status
	return p, nil
}

// stripContainerStatuses keeps only the name and the finishedAt of a terminated container.
func stripContainerStatuses(in []corev1.ContainerStatus) []corev1.ContainerStatus {
	var out []corev1.ContainerStatus
	for _, cs := range in {
		kept := corev1.ContainerStatus{Name: cs.Name}
		if t := cs.State.Terminated; t != nil {
			kept.State.Terminated = &corev1.ContainerStateTerminated{FinishedAt: t.FinishedAt}
		}
		out = append(out, kept)
	}
	return out
}

// stripNode keeps only the Node fields that the agent records or puts in the ledger, and returns other types unchanged.
func stripNode(obj any) (any, error) {
	n, ok := obj.(*corev1.Node)
	if !ok {
		return obj, nil
	}
	n.ManagedFields = nil
	n.Annotations = nil
	n.Status = corev1.NodeStatus{Capacity: n.Status.Capacity, Allocatable: n.Status.Allocatable}
	return n, nil
}

// stripNamespace keeps only the Namespace name, uid and labels and returns other types unchanged.
func stripNamespace(obj any) (any, error) {
	ns, ok := obj.(*corev1.Namespace)
	if !ok {
		return obj, nil
	}
	ns.ManagedFields = nil
	ns.Annotations = nil
	ns.Spec = corev1.NamespaceSpec{}
	ns.Status = corev1.NamespaceStatus{}
	return ns, nil
}
