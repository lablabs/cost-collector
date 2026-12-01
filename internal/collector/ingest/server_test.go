package ingest

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// logRecorder collects the log lines of a logr.Logger for tests.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRecorder) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (r *logRecorder) count(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, l := range r.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func TestServerCountsMessages(t *testing.T) {
	rec := &logRecorder{}
	lis := bufconn.Listen(1 << 20)
	withID := func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		return h(srv, &ctxStream{ServerStream: ss, ctx: identity.WithIdentity(ss.Context(),
			identity.Identity{TenantID: "acme", ClusterID: "c1", ClusterName: "prod"})})
	}
	gs := grpc.NewServer(grpc.StreamInterceptor(withID))
	costv1.RegisterIngestServiceServer(gs, NewServer(rec.logger()))
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	stream, err := costv1.NewIngestServiceClient(conn).Send(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		req := &costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: &costv1.ExampleMessage{Id: "m", Text: "hi"}}}
		if err := stream.Send(req); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		t.Fatal(err)
	}
	if resp.Received != 3 {
		t.Fatalf("Received = %d, want 3", resp.Received)
	}
	if n := rec.count(`"received"`); n != 3 {
		t.Fatalf("received log lines = %d, want 3: %v", n, rec.lines)
	}
	if n := rec.count(`"tenantID"="acme"`); n != 3 {
		t.Fatalf("lines with tenantID = %d, want 3", n)
	}
}
