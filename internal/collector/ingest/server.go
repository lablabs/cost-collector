package ingest

import (
	"context"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/report"
)

// Server implements the IngestService. For now it validates each report chunk and logs it.
type Server struct {
	costv1.UnimplementedIngestServiceServer
	log logr.Logger
}

// NewServer returns a Server that writes to log.
func NewServer(log logr.Logger) *Server { return &Server{log: log} }

// Report validates one report chunk, logs it and returns an empty response.
func (s *Server) Report(ctx context.Context, r *costv1.ReportRequest) (*costv1.ReportResponse, error) {
	id, ok := identity.FromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Internal, "missing identity")
	}
	if err := report.Validate(r); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	kv := []any{"transport", "grpc",
		"tenantID", id.TenantID, "clusterID", id.ClusterID, "clusterName", id.ClusterName,
		"listener", listenerName(ctx), "id", report.ID(id.ClusterID, r)}
	s.log.Info("received", append(kv, report.KeysAndValues(r)...)...)
	return &costv1.ReportResponse{}, nil
}
