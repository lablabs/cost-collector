package store

import (
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

// PodRow is one row of the table pod_usage.
type PodRow struct {
	TenantID     string            `ch:"tenant_id"`
	ClusterID    string            `ch:"cluster_id"`
	WindowStart  time.Time         `ch:"window_start"`
	WindowEnd    time.Time         `ch:"window_end"`
	PodUID       string            `ch:"pod_uid"`
	Namespace    string            `ch:"namespace"`
	PodName      string            `ch:"pod_name"`
	WorkloadKind string            `ch:"workload_kind"`
	WorkloadName string            `ch:"workload_name"`
	NodeName     string            `ch:"node_name"`
	NodeUID      string            `ch:"node_uid"`
	Labels       map[string]string `ch:"labels"`
	Requests     map[string]int64  `ch:"requests"`
	Limits       map[string]int64  `ch:"limits"`
	QOSClass     string            `ch:"qos_class"`
	ScheduledAt  time.Time         `ch:"scheduled_at"`
	EndedAt      *time.Time        `ch:"ended_at"`
	EndReason    string            `ch:"end_reason"`
	RunSeconds   uint32            `ch:"run_seconds"`
	ComputedAt   time.Time         `ch:"computed_at"`
	AgentVersion string            `ch:"agent_version"`
}

// NodeRow is one row of the table node_usage.
type NodeRow struct {
	TenantID     string            `ch:"tenant_id"`
	ClusterID    string            `ch:"cluster_id"`
	WindowStart  time.Time         `ch:"window_start"`
	WindowEnd    time.Time         `ch:"window_end"`
	NodeUID      string            `ch:"node_uid"`
	NodeName     string            `ch:"node_name"`
	ProviderID   string            `ch:"provider_id"`
	InstanceID   string            `ch:"instance_id"`
	Region       string            `ch:"region"`
	Zone         string            `ch:"zone"`
	InstanceType string            `ch:"instance_type"`
	CapacityType string            `ch:"capacity_type"`
	Labels       map[string]string `ch:"labels"`
	Capacity     map[string]int64  `ch:"capacity"`
	Allocatable  map[string]int64  `ch:"allocatable"`
	CreatedAt    time.Time         `ch:"created_at"`
	EndedAt      *time.Time        `ch:"ended_at"`
	RunSeconds   uint32            `ch:"run_seconds"`
	ComputedAt   time.Time         `ch:"computed_at"`
	AgentVersion string            `ch:"agent_version"`
}

// NamespaceRow is one row of the table namespace_info.
type NamespaceRow struct {
	TenantID     string            `ch:"tenant_id"`
	ClusterID    string            `ch:"cluster_id"`
	WindowStart  time.Time         `ch:"window_start"`
	NamespaceUID string            `ch:"namespace_uid"`
	Namespace    string            `ch:"namespace"`
	Labels       map[string]string `ch:"labels"`
	ComputedAt   time.Time         `ch:"computed_at"`
}

// ReportLogRow is one row of the table report_log.
type ReportLogRow struct {
	TenantID     string    `ch:"tenant_id"`
	ClusterID    string    `ch:"cluster_id"`
	ClusterName  string    `ch:"cluster_name"`
	ReportID     string    `ch:"report_id"`
	Transport    string    `ch:"transport"`
	WindowStart  time.Time `ch:"window_start"`
	WindowEnd    time.Time `ch:"window_end"`
	ObservedFrom time.Time `ch:"observed_from"`
	ObservedTo   time.Time `ch:"observed_to"`
	ComputedAt   time.Time `ch:"computed_at"`
	ChunkIndex   uint16    `ch:"chunk_index"`
	ChunkCount   uint16    `ch:"chunk_count"`
	AgentSession string    `ch:"agent_session"`
	AgentVersion string    `ch:"agent_version"`
	Pods         uint32    `ch:"pods"`
	Nodes        uint32    `ch:"nodes"`
	Namespaces   uint32    `ch:"namespaces"`
	ReceivedAt   time.Time `ch:"received_at"`
}

const (
	labelZone         = "topology.kubernetes.io/zone"
	labelRegion       = "topology.kubernetes.io/region"
	labelInstanceType = "node.kubernetes.io/instance-type"
	labelKarpenter    = "karpenter.sh/capacity-type"
	labelEKS          = "eks.amazonaws.com/capacityType"
	awsPrefix         = "aws:///"
)

// timeOrZero converts a proto timestamp to UTC time; nil gives the Unix epoch.
func timeOrZero(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Unix(0, 0).UTC()
	}
	return t.AsTime().UTC()
}

// timeOrNil converts a proto timestamp to UTC time; nil gives nil.
func timeOrNil(t *timestamppb.Timestamp) *time.Time {
	if t == nil {
		return nil
	}
	v := t.AsTime().UTC()
	return &v
}

// strMap copies a string map; nil gives an empty map.
func strMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// intMap copies an int64 map; nil gives an empty map.
func intMap(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// endReason maps the proto end reason to the stored string.
func endReason(r costv1.EndReason) string {
	switch r {
	case costv1.EndReason_END_REASON_SUCCEEDED:
		return "succeeded"
	case costv1.EndReason_END_REASON_FAILED:
		return "failed"
	case costv1.EndReason_END_REASON_DELETED:
		return "deleted"
	default:
		return ""
	}
}

// PodRows maps the Pods of the chunk to pod_usage rows.
func PodRows(b Batch) []PodRow {
	r := b.Report
	rows := make([]PodRow, 0, len(r.GetPods()))
	for _, p := range r.GetPods() {
		rows = append(rows, PodRow{
			TenantID:     b.Identity.TenantID,
			ClusterID:    b.Identity.ClusterID,
			WindowStart:  timeOrZero(r.GetWindowStart()),
			WindowEnd:    timeOrZero(r.GetWindowEnd()),
			PodUID:       p.GetUid(),
			Namespace:    p.GetNamespace(),
			PodName:      p.GetName(),
			WorkloadKind: p.GetWorkload().GetKind(),
			WorkloadName: p.GetWorkload().GetName(),
			NodeName:     p.GetNodeName(),
			NodeUID:      p.GetNodeUid(),
			Labels:       strMap(p.GetLabels()),
			Requests:     intMap(p.GetRequests()),
			Limits:       intMap(p.GetLimits()),
			QOSClass:     p.GetQosClass(),
			ScheduledAt:  timeOrZero(p.GetScheduledAt()),
			EndedAt:      timeOrNil(p.GetEndedAt()),
			EndReason:    endReason(p.GetEndReason()),
			RunSeconds:   p.GetRunSeconds(),
			ComputedAt:   timeOrZero(r.GetComputedAt()),
			AgentVersion: r.GetAgentVersion(),
		})
	}
	return rows
}

// NodeRows maps the Nodes of the chunk to node_usage rows.
func NodeRows(b Batch) []NodeRow {
	r := b.Report
	rows := make([]NodeRow, 0, len(r.GetNodes()))
	for _, n := range r.GetNodes() {
		labels := n.GetLabels()
		providerZone, instanceID := ParseProviderID(n.GetProviderId())
		zone := labels[labelZone]
		if zone == "" {
			zone = providerZone
		}
		rows = append(rows, NodeRow{
			TenantID:     b.Identity.TenantID,
			ClusterID:    b.Identity.ClusterID,
			WindowStart:  timeOrZero(r.GetWindowStart()),
			WindowEnd:    timeOrZero(r.GetWindowEnd()),
			NodeUID:      n.GetUid(),
			NodeName:     n.GetName(),
			ProviderID:   n.GetProviderId(),
			InstanceID:   instanceID,
			Region:       labels[labelRegion],
			Zone:         zone,
			InstanceType: labels[labelInstanceType],
			CapacityType: CapacityType(labels),
			Labels:       strMap(labels),
			Capacity:     intMap(n.GetCapacity()),
			Allocatable:  intMap(n.GetAllocatable()),
			CreatedAt:    timeOrZero(n.GetCreatedAt()),
			EndedAt:      timeOrNil(n.GetEndedAt()),
			RunSeconds:   n.GetRunSeconds(),
			ComputedAt:   timeOrZero(r.GetComputedAt()),
			AgentVersion: r.GetAgentVersion(),
		})
	}
	return rows
}

// NamespaceRows maps the Namespaces of the chunk to namespace_info rows.
func NamespaceRows(b Batch) []NamespaceRow {
	r := b.Report
	rows := make([]NamespaceRow, 0, len(r.GetNamespaces()))
	for _, n := range r.GetNamespaces() {
		rows = append(rows, NamespaceRow{
			TenantID:     b.Identity.TenantID,
			ClusterID:    b.Identity.ClusterID,
			WindowStart:  timeOrZero(r.GetWindowStart()),
			NamespaceUID: n.GetUid(),
			Namespace:    n.GetName(),
			Labels:       strMap(n.GetLabels()),
			ComputedAt:   timeOrZero(r.GetComputedAt()),
		})
	}
	return rows
}

// LogRow maps the chunk to one report_log row.
func LogRow(b Batch) ReportLogRow {
	r := b.Report
	return ReportLogRow{
		TenantID:     b.Identity.TenantID,
		ClusterID:    b.Identity.ClusterID,
		ClusterName:  b.Identity.ClusterName,
		ReportID:     b.ReportID,
		Transport:    b.Transport,
		WindowStart:  timeOrZero(r.GetWindowStart()),
		WindowEnd:    timeOrZero(r.GetWindowEnd()),
		ObservedFrom: timeOrZero(r.GetObservedFrom()),
		ObservedTo:   timeOrZero(r.GetObservedTo()),
		ComputedAt:   timeOrZero(r.GetComputedAt()),
		ChunkIndex:   uint16(r.GetChunkIndex()), //nolint:gosec // The report is validated; chunk counts are small.
		ChunkCount:   uint16(r.GetChunkCount()), //nolint:gosec // The report is validated; chunk counts are small.
		AgentSession: r.GetAgentSession(),
		AgentVersion: r.GetAgentVersion(),
		Pods:         uint32(len(r.GetPods())),       //nolint:gosec // A chunk holds at most 1,000 Pods.
		Nodes:        uint32(len(r.GetNodes())),      //nolint:gosec // The count is small.
		Namespaces:   uint32(len(r.GetNamespaces())), //nolint:gosec // The count is small.
		ReceivedAt:   b.ReceivedAt.UTC(),
	}
}

// ParseProviderID returns the zone and the instance ID of an aws:/// provider ID.
func ParseProviderID(id string) (zone, instanceID string) {
	rest, ok := strings.CutPrefix(id, awsPrefix)
	if !ok || rest == "" {
		return "", ""
	}
	parts := strings.Split(rest, "/")
	instanceID = parts[len(parts)-1]
	if len(parts) >= 2 {
		zone = parts[len(parts)-2]
	}
	return zone, instanceID
}

// CapacityType returns spot, on-demand or another lower case value from the Node labels, or "".
func CapacityType(labels map[string]string) string {
	v := labels[labelKarpenter]
	if v == "" {
		v = labels[labelEKS]
	}
	return strings.ToLower(strings.ReplaceAll(v, "_", "-"))
}
