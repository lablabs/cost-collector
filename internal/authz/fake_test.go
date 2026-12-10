package authz

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
)

const testSecret = "s3cr3t-shared"

// fakeAuthz is an in-memory authorizer that records each request and its metadata.
type fakeAuthz struct {
	authzv1.UnimplementedAuthorizerServiceServer

	mu      sync.Mutex
	secret  string // expected shared secret; empty accepts any
	reqs    []*authzv1.AuthorizeRequest
	auths   []string
	handler func(ctx context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error)
}

func (f *fakeAuthz) Authorize(ctx context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	auth := ""
	if v := md.Get("authorization"); len(v) > 0 {
		auth = v[0]
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.auths = append(f.auths, auth)
	secret, h := f.secret, f.handler
	f.mu.Unlock()
	if secret != "" && auth != "Bearer "+secret {
		return nil, status.Error(codes.Unauthenticated, "bad secret")
	}
	return h(ctx, req)
}

func (f *fakeAuthz) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeAuthz) last() (*authzv1.AuthorizeRequest, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1], f.auths[len(f.auths)-1]
}

func (f *fakeAuthz) setHandler(h func(ctx context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = h
}

// answer returns a handler that always sends resp.
func answer(resp *authzv1.AuthorizeResponse) func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
	return func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) { return resp, nil }
}

func allow(ttl time.Duration, expires time.Time, tenants ...string) *authzv1.AuthorizeResponse {
	r := &authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_ALLOW, TenantIds: tenants, Subject: "u", TokenId: "k1"}
	if ttl != 0 {
		r.CacheTtl = durationpb.New(ttl)
	}
	if !expires.IsZero() {
		r.ExpiresAt = timestamppb.New(expires)
	}
	return r
}

// fakeClock is a settable clock for cache tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// writeSecret writes secret to a new file in a temp dir and returns its path.
func writeSecret(t *testing.T, secret string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// startFake serves f on a bufconn listener and returns a client for it built from cfg.
func startFake(t *testing.T, f *fakeAuthz, cfg Config, log logr.Logger) *Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	authzv1.RegisterAuthorizerServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	if cfg.Address == "" {
		cfg.Address = "passthrough:///bufnet"
	}
	if cfg.TokenFile == "" {
		cfg.TokenFile = writeSecret(t, testSecret+"\n")
	}
	cfg.Insecure = true
	c, err := NewClient(cfg, log,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}
