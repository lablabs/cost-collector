package ingest

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/store"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/report"
)

// Server implements the IngestService. It validates each report chunk, stores it and logs it.
type Server struct {
	costv1.UnimplementedIngestServiceServer
	log logr.Logger
	w   store.Writer
}

// NewServer returns a Server that logs to log and stores each report with w.
func NewServer(log logr.Logger, w store.Writer) *Server { return &Server{log: log, w: w} }

// Report validates one report chunk, stores it, logs it and returns an empty response.
// It answers Unavailable when the store fails, so the agent sends the chunk again.
func (s *Server) Report(ctx context.Context, r *costv1.ReportRequest) (*costv1.ReportResponse, error) {
	id, ok := identity.FromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Internal, "missing identity")
	}
	if err := report.Validate(r); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	id.ClusterID, id.ClusterName = r.GetClusterId(), r.GetClusterName()
	rid := report.ID(id.ClusterID, r)
	b := store.Batch{Identity: id, ReportID: rid, Transport: "grpc", ReceivedAt: time.Now().UTC(), Report: r}
	if err := s.w.Write(ctx, b); err != nil {
		s.log.Error(err, "store failed", "transport", "grpc",
			"tenantID", id.TenantID, "clusterID", id.ClusterID, "id", rid)
		return nil, status.Error(codes.Unavailable, "store report")
	}
	kv := []any{"transport", "grpc",
		"tenantID", id.TenantID, "clusterID", id.ClusterID, "clusterName", id.ClusterName,
		"listener", listenerName(ctx), "id", rid}
	s.log.Info("received", append(kv, report.KeysAndValues(r)...)...)
	return &costv1.ReportResponse{}, nil
}
