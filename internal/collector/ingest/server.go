package ingest

import (
	"errors"
	"io"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// Server implements the IngestService. For now it logs each message and counts them.
type Server struct {
	costv1.UnimplementedIngestServiceServer
	log logr.Logger
}

// NewServer returns a Server that writes to log.
func NewServer(log logr.Logger) *Server { return &Server{log: log} }

// Send receives a stream of messages, logs each one and returns how many it got.
func (s *Server) Send(stream costv1.IngestService_SendServer) error {
	ctx := stream.Context()
	id, ok := identity.FromContext(ctx)
	if !ok {
		return status.Error(codes.Internal, "missing identity")
	}
	// Send the headers first. A client then knows that the call passed the checks.
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	listener := listenerName(ctx)
	var received uint64
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&costv1.SendResponse{Received: received})
		}
		if err != nil {
			return err
		}
		received++
		ex := req.GetExample()
		s.log.Info("received", "transport", "grpc",
			"tenantID", id.TenantID, "clusterID", id.ClusterID, "clusterName", id.ClusterName,
			"listener", listener, "id", ex.GetId(), "text", ex.GetText(), "sentAt", ex.GetSentAt().AsTime())
	}
}
