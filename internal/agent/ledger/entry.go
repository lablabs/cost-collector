// Package ledger holds the state entries that the agent builds from Kubernetes objects.
package ledger

import (
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/component-helpers/resource"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

// Workload is the controller owner of a Pod.
type Workload struct{ Kind, Name string }

// PodEntry is the ledger state of one Pod.
type PodEntry struct {
	UID, Namespace, Name, NodeName string
	Labels                         map[string]string
	Workload                       Workload
	Requests, Limits               map[string]int64
	QOSClass                       string
	ScheduledAt, EndedAt           time.Time // zero: not scheduled / still runs
	EndReason                      costv1.EndReason
}

// NodeEntry is the ledger state of one Node.
type NodeEntry struct {
	UID, Name, ProviderID string
	Labels                map[string]string
	Capacity, Allocatable map[string]int64
	CreatedAt, EndedAt    time.Time
}

// NamespaceEntry is the ledger state of one Namespace.
type NamespaceEntry struct {
	UID, Name string
	Labels    map[string]string
}

// NewPodEntry builds a PodEntry from a Pod. It takes the end time of a terminal Pod only from the Pod status.
func NewPodEntry(p *corev1.Pod) PodEntry {
	e := PodEntry{
		UID:       string(p.UID),
		Namespace: p.Namespace,
		Name:      p.Name,
		NodeName:  p.Spec.NodeName,
		Labels:    p.Labels,
		Workload:  workloadOf(p),
		Requests:  quantities(resource.PodRequests(p, resource.PodResourcesOptions{})),
		Limits:    quantities(resource.PodLimits(p, resource.PodResourcesOptions{})),
		QOSClass:  string(p.Status.QOSClass),
	}
	e.ScheduledAt = conditionTime(p, corev1.PodScheduled, true)
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		e.EndReason = costv1.EndReason_END_REASON_SUCCEEDED
	case corev1.PodFailed:
		e.EndReason = costv1.EndReason_END_REASON_FAILED
	default:
		return e
	}
	e.EndedAt = terminalEnd(p, e.ScheduledAt)
	return e
}

// terminalEnd returns the end time of a terminal Pod. It uses the first time that is set:
// the latest container finishedAt, the latest init container finishedAt, the Ready condition time, scheduledAt.
func terminalEnd(p *corev1.Pod, scheduledAt time.Time) time.Time {
	if t := latestFinish(p.Status.ContainerStatuses); !t.IsZero() {
		return t
	}
	if t := latestFinish(p.Status.InitContainerStatuses); !t.IsZero() {
		return t
	}
	if t := conditionTime(p, corev1.PodReady, false); !t.IsZero() {
		return t
	}
	return scheduledAt
}

// latestFinish returns the latest finishedAt of the terminated containers, or the zero time.
func latestFinish(statuses []corev1.ContainerStatus) time.Time {
	var latest time.Time
	for _, cs := range statuses {
		if t := cs.State.Terminated; t != nil && t.FinishedAt.After(latest) {
			latest = t.FinishedAt.Time
		}
	}
	return latest
}

// conditionTime returns the lastTransitionTime of the Pod condition of type ct, or the zero time.
// With onlyTrue, it uses the condition only when its status is True.
func conditionTime(p *corev1.Pod, ct corev1.PodConditionType, onlyTrue bool) time.Time {
	for _, c := range p.Status.Conditions {
		if c.Type == ct && (!onlyTrue || c.Status == corev1.ConditionTrue) {
			return c.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// NewNodeEntry builds a NodeEntry from a Node.
func NewNodeEntry(n *corev1.Node) NodeEntry {
	return NodeEntry{
		UID:         string(n.UID),
		Name:        n.Name,
		ProviderID:  n.Spec.ProviderID,
		Labels:      n.Labels,
		Capacity:    quantities(n.Status.Capacity),
		Allocatable: quantities(n.Status.Allocatable),
		CreatedAt:   n.CreationTimestamp.Time,
	}
}

// NewNamespaceEntry builds a NamespaceEntry from a Namespace.
func NewNamespaceEntry(ns *corev1.Namespace) NamespaceEntry {
	return NamespaceEntry{UID: string(ns.UID), Name: ns.Name, Labels: ns.Labels}
}

// workloadOf returns the controller owner of p, with a Deployment name for a ReplicaSet of a Deployment.
func workloadOf(p *corev1.Pod) Workload {
	for _, o := range p.OwnerReferences {
		if o.Controller == nil || !*o.Controller {
			continue
		}
		if o.Kind == "ReplicaSet" {
			if h := p.Labels["pod-template-hash"]; h != "" && strings.HasSuffix(o.Name, "-"+h) {
				return Workload{Kind: "Deployment", Name: strings.TrimSuffix(o.Name, "-"+h)}
			}
		}
		return Workload{Kind: o.Kind, Name: o.Name}
	}
	return Workload{}
}

// quantities converts a resource list to integers: milli units for cpu, base units for the rest.
func quantities(rl corev1.ResourceList) map[string]int64 {
	m := make(map[string]int64, len(rl))
	for name, q := range rl {
		if name == corev1.ResourceCPU {
			m[string(name)] = q.MilliValue()
		} else {
			m[string(name)] = q.Value()
		}
	}
	return m
}
