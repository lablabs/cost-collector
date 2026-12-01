package controller

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PodRecord holds the cost-relevant fields of a Pod as strings.
type PodRecord struct {
	UID, Namespace, Name, NodeName, Phase, CreatedAt, StartedAt, DeletedAt string
}

// NodeRecord holds the cost-relevant fields of a Node as strings.
type NodeRecord struct {
	UID, Name, ProviderID, CreatedAt, DeletedAt string
}

// NewPodRecord builds a PodRecord from a Pod.
func NewPodRecord(p *corev1.Pod) PodRecord {
	return PodRecord{
		UID:       string(p.UID),
		Namespace: p.Namespace,
		Name:      p.Name,
		NodeName:  p.Spec.NodeName,
		Phase:     string(p.Status.Phase),
		CreatedAt: formatTime(&p.CreationTimestamp),
		StartedAt: formatTime(p.Status.StartTime),
		DeletedAt: formatTime(p.DeletionTimestamp),
	}
}

// NewNodeRecord builds a NodeRecord from a Node.
func NewNodeRecord(n *corev1.Node) NodeRecord {
	return NodeRecord{
		UID:        string(n.UID),
		Name:       n.Name,
		ProviderID: n.Spec.ProviderID,
		CreatedAt:  formatTime(&n.CreationTimestamp),
		DeletedAt:  formatTime(n.DeletionTimestamp),
	}
}

// Diff returns the log key names of the fields that differ from old, in field order.
func (r PodRecord) Diff(old PodRecord) []string {
	var d []string
	add := func(name, a, b string) {
		if a != b {
			d = append(d, name)
		}
	}
	add("uid", r.UID, old.UID)
	add("namespace", r.Namespace, old.Namespace)
	add("name", r.Name, old.Name)
	add("node_name", r.NodeName, old.NodeName)
	add("phase", r.Phase, old.Phase)
	add("created_at", r.CreatedAt, old.CreatedAt)
	add("started_at", r.StartedAt, old.StartedAt)
	add("deleted_at", r.DeletedAt, old.DeletedAt)
	return d
}

// Diff returns the log key names of the fields that differ from old, in field order.
func (r NodeRecord) Diff(old NodeRecord) []string {
	var d []string
	add := func(name, a, b string) {
		if a != b {
			d = append(d, name)
		}
	}
	add("uid", r.UID, old.UID)
	add("name", r.Name, old.Name)
	add("provider_id", r.ProviderID, old.ProviderID)
	add("created_at", r.CreatedAt, old.CreatedAt)
	add("deleted_at", r.DeletedAt, old.DeletedAt)
	return d
}

// KeysAndValues returns the log key and value pairs in field order.
func (r PodRecord) KeysAndValues() []any {
	return []any{
		"uid", r.UID, "namespace", r.Namespace, "name", r.Name,
		"node_name", r.NodeName, "phase", r.Phase,
		"created_at", r.CreatedAt, "started_at", r.StartedAt, "deleted_at", r.DeletedAt,
	}
}

// KeysAndValues returns the log key and value pairs in field order.
func (r NodeRecord) KeysAndValues() []any {
	return []any{
		"uid", r.UID, "name", r.Name, "provider_id", r.ProviderID,
		"created_at", r.CreatedAt, "deleted_at", r.DeletedAt,
	}
}

// formatTime returns t as RFC 3339 in UTC, or an empty string for nil or zero.
func formatTime(t *metav1.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
