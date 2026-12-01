package sender

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

const (
	// MDClusterID is the metadata key that carries the cluster ID. It equals ingest.MDClusterID.
	MDClusterID = "cost-cluster-id"
	// MDClusterName is the metadata key that carries the cluster name. It equals ingest.MDClusterName.
	MDClusterName = "cost-cluster-name"

	defaultInitialBackoff = time.Second
	defaultMaxBackoff     = 30 * time.Second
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
	// ClusterID is sent in the metadata of each stream.
	ClusterID string
	// ClusterName is sent in the metadata of each stream when it is not empty.
	ClusterName string
	// InitialBackoff is the first wait after a send error. Zero means 1 s.
	InitialBackoff time.Duration
	// MaxBackoff is the longest wait after send errors. Zero means 30 s.
	MaxBackoff time.Duration
}

// grpcSender sends messages on one client stream that it opens when needed.
type grpcSender struct {
	cfg    GRPCConfig
	log    logr.Logger
	conn   *grpc.ClientConn
	client costv1.IngestServiceClient

	mu      sync.Mutex
	stream  costv1.IngestService_SendClient
	cancel  context.CancelFunc
	backoff time.Duration
}

// NewGRPCSender creates a Sender that connects to cfg.Endpoint. The connection opens on the first Send.
func NewGRPCSender(cfg GRPCConfig, log logr.Logger) (Sender, error) {
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	creds := insecure.NewCredentials()
	if cfg.TLS {
		c, err := tlsCredentials(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		creds = c
	}
	conn, err := grpc.NewClient(cfg.Endpoint, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, fmt.Errorf("create gRPC client for %q: %w", cfg.Endpoint, err)
	}
	return &grpcSender{
		cfg:     cfg,
		log:     log,
		conn:    conn,
		client:  costv1.NewIngestServiceClient(conn),
		backoff: cfg.InitialBackoff,
	}, nil
}

// tlsCredentials builds TLS credentials with the CA bundle in caFile, or with the system roots.
func tlsCredentials(caFile string) (credentials.TransportCredentials, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA file %q has no valid certificate", caFile)
		}
		tc.RootCAs = pool
	}
	return credentials.NewTLS(tc), nil
}

// openStream opens a stream with the identity metadata. The caller holds mu.
func (g *grpcSender) openStream() error {
	md := metadata.Pairs(MDClusterID, g.cfg.ClusterID)
	if g.cfg.ClusterName != "" {
		md.Set(MDClusterName, g.cfg.ClusterName)
	}
	if g.cfg.Token != "" {
		md.Set("authorization", "Bearer "+g.cfg.Token)
	}
	// The stream outlives one Send call, so it has its own context.
	sctx, cancel := context.WithCancel(metadata.NewOutgoingContext(context.Background(), md))
	st, err := g.client.Send(sctx)
	if err != nil {
		cancel()
		return err
	}
	g.stream, g.cancel = st, cancel
	return nil
}

// discardStream drops the open stream. The caller holds mu.
func (g *grpcSender) discardStream() {
	if g.cancel != nil {
		g.cancel()
	}
	g.stream, g.cancel = nil, nil
}

// Send sends m on the open stream. It opens a stream first when needed.
// On an error it drops the stream, waits for the backoff and returns the error.
func (g *grpcSender) Send(ctx context.Context, m *costv1.ExampleMessage) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	err := g.send(m)
	if err == nil {
		g.backoff = g.cfg.InitialBackoff
		return nil
	}
	g.discardStream()
	wait := g.backoff
	g.backoff = min(g.backoff*2, g.cfg.MaxBackoff)
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
	return err
}

// send writes m on the stream. The caller holds mu.
func (g *grpcSender) send(m *costv1.ExampleMessage) error {
	if g.stream == nil {
		if err := g.openStream(); err != nil {
			return err
		}
	}
	err := g.stream.Send(&costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: m}})
	if errors.Is(err, io.EOF) {
		// The real status comes from CloseAndRecv.
		_, err = g.stream.CloseAndRecv()
		if err == nil {
			err = io.EOF
		}
	}
	return err
}

// Close ends the open stream and closes the connection.
func (g *grpcSender) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var errs []error
	if g.stream != nil {
		if _, err := g.stream.CloseAndRecv(); err != nil && !errors.Is(err, io.EOF) {
			errs = append(errs, err)
		}
		g.discardStream()
	}
	if err := g.conn.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
