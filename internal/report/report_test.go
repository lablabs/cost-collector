package report_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/report"
)

var (
	ws = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	we = ws.Add(900 * time.Second)
)

func valid() *costv1.ReportRequest {
	return &costv1.ReportRequest{
		ClusterId:   "c1",
		WindowStart: timestamppb.New(ws),
		WindowEnd:   timestamppb.New(we),
		ObservedTo:  timestamppb.New(we),
		ComputedAt:  timestamppb.New(we.Add(time.Second)),
		ChunkCount:  3,
	}
}

func TestValidateClusterFields(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(r *costv1.ReportRequest)
		wantErr string
	}{
		{"missing cluster_id", func(r *costv1.ReportRequest) { r.ClusterId = "" }, "cluster_id must not be empty"},
		{"dotted cluster_id", func(r *costv1.ReportRequest) { r.ClusterId = "a.b" }, "cluster_id"},
		{"cluster_name 129 runes", func(r *costv1.ReportRequest) { r.ClusterName = strings.Repeat("é", 129) }, "cluster_name"},
		{"cluster_name 128 runes", func(r *costv1.ReportRequest) { r.ClusterName = strings.Repeat("é", 128) }, ""},
		{"cluster_name empty", func(r *costv1.ReportRequest) { r.ClusterName = "" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := valid()
			tt.mutate(r)
			err := report.Validate(r)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate = %v, want error with %q", err, tt.wantErr)
			}
		})
	}
}

func TestID(t *testing.T) {
	r := &costv1.ReportRequest{
		WindowStart: timestamppb.New(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)),
		ComputedAt:  timestamppb.New(time.Unix(1796292907, 412000000)),
		ChunkIndex:  2,
	}
	if got, want := report.ID("c1", r), "c1-1796292000-1796292907412000000-2"; got != want {
		t.Errorf("ID = %q, want %q", got, want)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(r *costv1.ReportRequest)
		want   []string
	}{
		{"valid", func(r *costv1.ReportRequest) {}, nil},
		{"window_start unset", func(r *costv1.ReportRequest) { r.WindowStart = nil }, []string{"window_start"}},
		{"window_end unset", func(r *costv1.ReportRequest) { r.WindowEnd = nil }, []string{"window_end", "window_end is not set"}},
		{"both window times unset", func(r *costv1.ReportRequest) { r.WindowStart = nil; r.WindowEnd = nil; r.ObservedTo = nil }, []string{"window_start", "window_end", "observed_to"}},
		{"window_end before start", func(r *costv1.ReportRequest) { r.WindowEnd = timestamppb.New(ws) }, []string{"window_end"}},
		{"chunk_count 0", func(r *costv1.ReportRequest) { r.ChunkCount = 0 }, []string{"chunk_count"}},
		{"chunk_index too big", func(r *costv1.ReportRequest) { r.ChunkIndex = 3 }, []string{"chunk_index"}},
		{"observed_to unset", func(r *costv1.ReportRequest) { r.ObservedTo = nil }, []string{"observed_to"}},
		{"computed_at unset", func(r *costv1.ReportRequest) { r.ComputedAt = nil }, []string{"computed_at"}},
		{"pod run_seconds", func(r *costv1.ReportRequest) { r.Pods = []*costv1.PodUsage{{RunSeconds: 901}} }, []string{"run_seconds"}},
		{"node run_seconds", func(r *costv1.ReportRequest) { r.Nodes = []*costv1.NodeUsage{{RunSeconds: 901}} }, []string{"run_seconds"}},
		{"two problems", func(r *costv1.ReportRequest) { r.ObservedTo = nil; r.ComputedAt = nil }, []string{"observed_to", "computed_at"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := valid()
			tt.mutate(r)
			err := report.Validate(r)
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate = nil, want error with %v", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestKeysAndValues(t *testing.T) {
	of := ws.Add(5 * time.Minute)
	r := valid()
	r.ObservedFrom = timestamppb.New(of)
	r.ChunkIndex = 0
	r.Pods = []*costv1.PodUsage{{}, {}}
	r.Nodes = []*costv1.NodeUsage{{}}
	r.Namespaces = []*costv1.NamespaceInfo{{}, {}, {}, {}}
	got := report.KeysAndValues(r)
	want := []any{"windowStart", ws, "windowEnd", we, "observedFrom", of, "observedTo", we, "chunk", "1/3", "pods", 2, "nodes", 1, "namespaces", 4}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("KeysAndValues = %v, want %v", got, want)
	}
}
