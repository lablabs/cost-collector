package store

import (
	"reflect"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

func testBatch(r *costv1.ReportRequest) Batch {
	return Batch{
		Identity:   identity.Identity{TenantID: "t1", ClusterID: "c1", ClusterName: "prod"},
		ReportID:   "rep-1",
		Transport:  "grpc",
		ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Report:     r,
	}
}

func ts(sec int64) *timestamppb.Timestamp { return timestamppb.New(time.Unix(sec, 0)) }

func baseReport() *costv1.ReportRequest {
	return &costv1.ReportRequest{
		WindowStart:  ts(1000),
		WindowEnd:    ts(1900),
		ObservedFrom: ts(1100),
		ObservedTo:   ts(1800),
		ComputedAt:   ts(2000),
		AgentSession: "sess",
		AgentVersion: "v1.2.3",
		ChunkIndex:   1,
		ChunkCount:   3,
	}
}

func TestPodRows(t *testing.T) {
	r := baseReport()
	r.Pods = []*costv1.PodUsage{{
		Uid: "u1", Namespace: "ns", Name: "p", Labels: map[string]string{"a": "b"},
		NodeName: "n1", NodeUid: "nu1",
		Workload:    &costv1.Workload{Kind: "Deployment", Name: "web"},
		Requests:    map[string]int64{"cpu": 100},
		Limits:      map[string]int64{"cpu": 200},
		QosClass:    "Burstable",
		ScheduledAt: ts(1200), EndedAt: ts(1500),
		EndReason: costv1.EndReason_END_REASON_DELETED, RunSeconds: 300,
	}}
	rows := PodRows(testBatch(r))
	require.Len(t, rows, 1)
	got := rows[0]
	end := time.Unix(1500, 0).UTC()
	require.Equal(t, PodRow{
		TenantID: "t1", ClusterID: "c1",
		WindowStart: time.Unix(1000, 0).UTC(), WindowEnd: time.Unix(1900, 0).UTC(),
		PodUID: "u1", Namespace: "ns", PodName: "p",
		WorkloadKind: "Deployment", WorkloadName: "web",
		NodeName: "n1", NodeUID: "nu1",
		Labels: map[string]string{"a": "b"}, Requests: map[string]int64{"cpu": 100},
		Limits: map[string]int64{"cpu": 200}, QOSClass: "Burstable",
		ScheduledAt: time.Unix(1200, 0).UTC(), EndedAt: &end, EndReason: "deleted",
		RunSeconds: 300, ComputedAt: time.Unix(2000, 0).UTC(), AgentVersion: "v1.2.3",
	}, got)
	require.Equal(t, time.UTC, got.WindowStart.Location())
	require.Equal(t, time.UTC, got.EndedAt.Location())
}

func TestPodRows_EndReasons(t *testing.T) {
	r := baseReport()
	for _, e := range []costv1.EndReason{
		costv1.EndReason_END_REASON_UNSPECIFIED, costv1.EndReason_END_REASON_SUCCEEDED,
		costv1.EndReason_END_REASON_FAILED, costv1.EndReason_END_REASON_DELETED,
	} {
		r.Pods = append(r.Pods, &costv1.PodUsage{EndReason: e})
	}
	rows := PodRows(testBatch(r))
	var got []string
	for _, row := range rows {
		got = append(got, row.EndReason)
	}
	require.Equal(t, []string{"", "succeeded", "failed", "deleted"}, got)
}

func TestPodRows_NilFields(t *testing.T) {
	r := baseReport()
	r.Pods = []*costv1.PodUsage{{Uid: "u1"}}
	got := PodRows(testBatch(r))[0]
	require.Equal(t, "", got.WorkloadKind)
	require.Equal(t, "", got.WorkloadName)
	require.Nil(t, got.EndedAt)
	require.NotNil(t, got.Labels)
	require.Empty(t, got.Labels)
	require.NotNil(t, got.Requests)
	require.Empty(t, got.Requests)
	require.NotNil(t, got.Limits)
	require.Empty(t, got.Limits)
	require.Equal(t, time.Unix(0, 0).UTC(), got.ScheduledAt)
}

func TestParseProviderID(t *testing.T) {
	tests := []struct{ in, zone, id string }{
		{"aws:///eu-west-1a/i-0abc", "eu-west-1a", "i-0abc"},
		{"aws:///i-0abc", "", "i-0abc"},
		{"kind://docker/x/y", "", ""},
		{"", "", ""},
	}
	for _, tt := range tests {
		z, id := ParseProviderID(tt.in)
		require.Equal(t, tt.zone, z, tt.in)
		require.Equal(t, tt.id, id, tt.in)
	}
}

func TestCapacityType(t *testing.T) {
	const k, e = "karpenter.sh/capacity-type", "eks.amazonaws.com/capacityType"
	tests := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"karpenter spot", map[string]string{k: "spot"}, "spot"},
		{"karpenter on-demand", map[string]string{k: "on-demand"}, "on-demand"},
		{"eks spot", map[string]string{e: "SPOT"}, "spot"},
		{"eks on demand", map[string]string{e: "ON_DEMAND"}, "on-demand"},
		{"karpenter wins", map[string]string{k: "on-demand", e: "SPOT"}, "on-demand"},
		{"none", map[string]string{}, ""},
		{"nil", nil, ""},
		{"unknown", map[string]string{k: "Reserved"}, "reserved"},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, CapacityType(tt.labels), tt.name)
	}
}

func TestNodeRows(t *testing.T) {
	r := baseReport()
	r.Nodes = []*costv1.NodeUsage{
		{
			Uid: "nu1", Name: "n1", ProviderId: "aws:///eu-west-1b/i-0abc",
			Labels: map[string]string{
				"topology.kubernetes.io/zone":      "eu-west-1a",
				"topology.kubernetes.io/region":    "eu-west-1",
				"node.kubernetes.io/instance-type": "m5.large",
				"karpenter.sh/capacity-type":       "spot",
			},
			Capacity:    map[string]int64{"cpu": 2000},
			Allocatable: map[string]int64{"cpu": 1900},
			CreatedAt:   ts(900), RunSeconds: 900,
		},
		{Uid: "nu2", ProviderId: "aws:///eu-west-1b/i-0def"},
	}
	rows := NodeRows(testBatch(r))
	require.Len(t, rows, 2)
	a := rows[0]
	require.Equal(t, "t1", a.TenantID)
	require.Equal(t, "c1", a.ClusterID)
	require.Equal(t, "eu-west-1a", a.Zone)
	require.Equal(t, "eu-west-1", a.Region)
	require.Equal(t, "m5.large", a.InstanceType)
	require.Equal(t, "spot", a.CapacityType)
	require.Equal(t, "i-0abc", a.InstanceID)
	require.Equal(t, "aws:///eu-west-1b/i-0abc", a.ProviderID)
	require.Equal(t, time.Unix(900, 0).UTC(), a.CreatedAt)
	require.Nil(t, a.EndedAt)
	require.Equal(t, uint32(900), a.RunSeconds)
	require.Equal(t, map[string]int64{"cpu": 1900}, a.Allocatable)
	b := rows[1]
	require.Equal(t, "eu-west-1b", b.Zone)
	require.Equal(t, "", b.Region)
	require.NotNil(t, b.Labels)
	require.Equal(t, time.Unix(0, 0).UTC(), b.CreatedAt)
}

func TestNamespaceRows(t *testing.T) {
	r := baseReport()
	r.Namespaces = []*costv1.NamespaceInfo{{Uid: "x", Name: "ns", Labels: map[string]string{"a": "b"}}}
	rows := NamespaceRows(testBatch(r))
	require.Equal(t, []NamespaceRow{{
		TenantID: "t1", ClusterID: "c1", WindowStart: time.Unix(1000, 0).UTC(),
		NamespaceUID: "x", Namespace: "ns", Labels: map[string]string{"a": "b"},
		ComputedAt: time.Unix(2000, 0).UTC(),
	}}, rows)
}

func TestLogRow(t *testing.T) {
	r := baseReport()
	r.Pods = []*costv1.PodUsage{{}, {}, {}}
	r.Nodes = []*costv1.NodeUsage{{}}
	r.Namespaces = []*costv1.NamespaceInfo{{}, {}}
	b := testBatch(r)
	require.Equal(t, ReportLogRow{
		TenantID: "t1", ClusterID: "c1", ClusterName: "prod", ReportID: "rep-1", Transport: "grpc",
		WindowStart: time.Unix(1000, 0).UTC(), WindowEnd: time.Unix(1900, 0).UTC(),
		ObservedFrom: time.Unix(1100, 0).UTC(), ObservedTo: time.Unix(1800, 0).UTC(),
		ComputedAt: time.Unix(2000, 0).UTC(), ChunkIndex: 1, ChunkCount: 3,
		AgentSession: "sess", AgentVersion: "v1.2.3",
		Pods: 3, Nodes: 1, Namespaces: 2, ReceivedAt: b.ReceivedAt,
	}, LogRow(b))
}

// requireT holds small assertion helpers for the tests.
type requireT struct{}

var require requireT

func (requireT) Equal(t *testing.T, want, got any, msg ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%v: want %#v, got %#v", msg, want, got)
	}
}

func (requireT) Len(t *testing.T, v any, n int) {
	t.Helper()
	if l := reflect.ValueOf(v).Len(); l != n {
		t.Fatalf("want len %d, got %d", n, l)
	}
}

func (requireT) Nil(t *testing.T, v any) {
	t.Helper()
	if rv := reflect.ValueOf(v); v != nil && (rv.Kind() != reflect.Pointer || !rv.IsNil()) {
		t.Fatalf("want nil, got %#v", v)
	}
}

func (requireT) NotNil(t *testing.T, v any) {
	t.Helper()
	if rv := reflect.ValueOf(v); v == nil || (rv.Kind() == reflect.Map && rv.IsNil()) || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		t.Fatal("want not nil")
	}
}

func (requireT) Empty(t *testing.T, v any) {
	t.Helper()
	if reflect.ValueOf(v).Len() != 0 {
		t.Fatalf("want empty, got %#v", v)
	}
}
