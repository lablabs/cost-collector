package sender

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

const (
	// MDClusterID is the metadata key that carries the cluster ID. It equals ingest.MDClusterID.
	MDClusterID = "cost-cluster-id"
	// MDClusterName is the metadata key that carries the cluster name. It equals ingest.MDClusterName.
	MDClusterName = "cost-cluster-name"

	defaultCallTimeout = 10 * time.Second

	// The collector allows a ping every 5 minutes by default. A shorter period makes it close the connection.
	keepaliveTime    = 6 * time.Minute
	keepaliveTimeout = 20 * time.Second
)

// GRPCConfig holds the settings of the gRPC sender.
type GRPCConfig struct {
	// Endpoint is the gRPC target of the collector.
	Endpoint string
	// TLS enables TLS on the connection.
	TLS bool
	// CAFile is a CA bundle that verifies the collector certificate. Empty means system roots.
	CAFile string
	// Token is the JWT sent as a Bearer token. Empty means no token.
	Token string
	// ClusterID is sent in the metadata of each call.
	ClusterID string
	// ClusterName is sent in the metadata of each call when it is not empty.
	ClusterName string
	// CallTimeout limits one Report call when the Send ctx has no deadline. Zero means 10 s.
	CallTimeout time.Duration
}

// grpcSender sends each report chunk with one unary Report call.
type grpcSender struct {
	cfg    GRPCConfig
	md     metadata.MD
	conn   *grpc.ClientConn
	client costv1.IngestServiceClient
}

// NewGRPCSender creates a Sender that connects to cfg.Endpoint. The connection opens on the first Send.
func NewGRPCSender(cfg GRPCConfig) (Sender, error) {
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = defaultCallTimeout
	}
	creds := insecure.NewCredentials()
	if cfg.TLS {
		c, err := tlsCredentials(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		creds = c
	}
	conn, err := grpc.NewClient(cfg.Endpoint,
		grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time: keepaliveTime, Timeout: keepaliveTimeout, PermitWithoutStream: false,
		}))
	if err != nil {
		return nil, fmt.Errorf("create gRPC client for %q: %w", cfg.Endpoint, err)
	}
	md := metadata.Pairs(MDClusterID, cfg.ClusterID)
	if cfg.ClusterName != "" {
		md.Set(MDClusterName, cfg.ClusterName)
	}
	if cfg.Token != "" {
		md.Set("authorization", "Bearer "+cfg.Token)
	}
	return &grpcSender{
		cfg:    cfg,
		md:     md,
		conn:   conn,
		client: costv1.NewIngestServiceClient(conn),
	}, nil
}

// tlsCredentials builds TLS credentials with the CA bundle in caFile, or with the system roots.
func tlsCredentials(caFile string) (credentials.TransportCredentials, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pool, err := loadCAPool(caFile)
		if err != nil {
			return nil, err
		}
		tc.RootCAs = pool
	}
	return credentials.NewTLS(tc), nil
}

// loadCAPool reads the PEM CA bundle in caFile into a certificate pool.
func loadCAPool(caFile string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA file %q has no valid certificate", caFile)
	}
	return pool, nil
}

// Send decodes c and sends it with one Report call. It returns the call error.
// The codes InvalidArgument and ResourceExhausted, and a chunk that does not decode, give a permanent error.
// Each call carries the identity metadata. Without a ctx deadline, CallTimeout limits the call.
func (g *grpcSender) Send(ctx context.Context, c Chunk) error {
	r := &costv1.ReportRequest{}
	if err := proto.Unmarshal(c.Data, r); err != nil {
		return permanent(fmt.Errorf("decode report chunk: %w", err))
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.cfg.CallTimeout)
		defer cancel()
	}
	_, err := g.client.Report(metadata.NewOutgoingContext(ctx, g.md), r)
	switch status.Code(err) {
	case codes.InvalidArgument, codes.ResourceExhausted:
		return permanent(err)
	default:
		return err
	}
}

// Close closes the connection.
func (g *grpcSender) Close() error {
	return g.conn.Close()
}
