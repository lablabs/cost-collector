package app

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

// wiringSecret is the shared secret between the collector and the fake authorizer.
const wiringSecret = "wiring-secret"

// fakeAuthorizer allows the token "good" for tenant t1, denies all other tokens and records each request.
type fakeAuthorizer struct {
	authzv1.UnimplementedAuthorizerServiceServer

	mu   sync.Mutex
	reqs []*authzv1.AuthorizeRequest
}

// last returns the last request that the fake received.
func (f *fakeAuthorizer) last() *authzv1.AuthorizeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		return nil
	}
	return f.reqs[len(f.reqs)-1]
}

func (f *fakeAuthorizer) Authorize(ctx context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("authorization"); len(v) == 0 || v[0] != "Bearer "+wiringSecret {
		return nil, status.Error(codes.Unauthenticated, "bad secret")
	}
	if req.GetToken() != "good" {
		return &authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_DENY, Reason: "unknown key"}, nil
	}
	return &authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_ALLOW, TenantIds: []string{"t1"}, Subject: "s"}, nil
}

// startFakeAuthorizer starts the fake authorizer on a local TCP port and returns its address and its stop function.
func startFakeAuthorizer(t *testing.T) (string, func()) {
	t.Helper()
	addr, _, stop := startAuthorizerServer(t)
	return addr, stop
}

// startRecordingAuthorizer starts the fake authorizer on a local TCP port and returns its address and the fake.
func startRecordingAuthorizer(t *testing.T) (string, *fakeAuthorizer) {
	t.Helper()
	addr, f, _ := startAuthorizerServer(t)
	return addr, f
}

// startAuthorizerServer starts the fake authorizer and returns its address, the fake and the stop function.
func startAuthorizerServer(t *testing.T) (string, *fakeAuthorizer, func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	f := &fakeAuthorizer{}
	authzv1.RegisterAuthorizerServiceServer(s, f)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return l.Addr().String(), f, s.Stop
}

// shortSocketPath returns a Unix socket path that is short enough for macOS.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "g.sock")
}

// wiringReport returns a valid report chunk.
func wiringReport() *costv1.ReportRequest {
	ws := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	we := ws.Add(15 * time.Minute)
	return &costv1.ReportRequest{
		ClusterId: "c1", ClusterName: "dev",
		WindowStart: timestamppb.New(ws), WindowEnd: timestamppb.New(we),
		ObservedTo: timestamppb.New(we), ComputedAt: timestamppb.New(we.Add(time.Second)),
		ChunkCount: 1,
	}
}

func TestServeCustomModeWiring(t *testing.T) {
	authzAddr, stopAuthz := startFakeAuthorizer(t)
	secretFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secretFile, []byte(wiringSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := shortSocketPath(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--ingest-grpc-listen", "unix://"+sock+"?auth=token", "--auth-ingest-mode", "custom",
		"--analytics-api-enabled", "--auth-analytics-api-mode", "custom",
		"--authorizer-address", authzAddr, "--authorizer-token-file", secretFile, "--authorizer-insecure",
		"--authorizer-timeout", "500ms", "--authorizer-max-cache-ttl", "0")
	waitReady(t, addr, errc)

	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := costv1.NewIngestServiceClient(conn)
	report := func(token string) codes.Code {
		cctx, ccancel := context.WithTimeout(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token), 5*time.Second)
		defer ccancel()
		_, err := client.Report(cctx, wiringReport())
		return status.Code(err)
	}

	if c := report("good"); c != codes.OK {
		t.Fatalf("Report with an allowed token = %s, want OK", c)
	}
	if c := report("bad"); c != codes.Unauthenticated {
		t.Fatalf("Report with a denied token = %s, want Unauthenticated", c)
	}
	if code, body := apiGet(t, addr, "/api/v1/analytics/whoami", "good"); code != http.StatusOK {
		t.Fatalf("whoami with an allowed token = %d %s, want 200", code, body)
	}
	if code, _ := apiGet(t, addr, "/api/v1/analytics/whoami", "bad"); code != http.StatusUnauthorized {
		t.Fatalf("whoami with a denied token = %d, want 401", code)
	}

	stopAuthz()
	if c := report("good"); c != codes.Unavailable {
		t.Fatalf("Report while the authorizer is down = %s, want Unavailable", c)
	}
	if code, body := apiGet(t, addr, "/api/v1/analytics/whoami", "good"); code != http.StatusServiceUnavailable {
		t.Fatalf("whoami while the authorizer is down = %d %s, want 503", code, body)
	}
	if code, _ := apiGet(t, addr, "/readyz", ""); code != http.StatusOK {
		t.Fatalf("/readyz while the authorizer is down = %d, want 200", code)
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}
