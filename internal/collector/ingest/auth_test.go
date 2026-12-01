package ingest

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lablabs/cost-collector/internal/identity"
)

// fakeStream is a grpc.ServerStream with a fixed context.
type fakeStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeStream) Context() context.Context { return f.ctx }

func runAuth(t *testing.T, mode AuthMode, md map[string]string) (identity.Identity, bool, error) {
	t.Helper()
	pairs := metadata.New(md)
	ctx := metadata.NewIncomingContext(context.Background(), pairs)
	var got identity.Identity
	called := false
	h := func(_ any, ss grpc.ServerStream) error {
		called = true
		got, _ = identity.FromContext(ss.Context())
		return nil
	}
	v := identity.NewDevVerifier(testLogger())
	err := StreamAuthInterceptor(mode, v)(nil, &fakeStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: ingestMethodPrefix + "Send"}, h)
	return got, called, err
}

func devToken(t *testing.T, tenant string) string {
	t.Helper()
	tok, err := identity.NewDevToken(tenant, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestAuthInterceptorRejects(t *testing.T) {
	tok := devToken(t, "acme")
	tests := []struct {
		name string
		mode AuthMode
		md   map[string]string
		code codes.Code
	}{
		{"no token", AuthToken, map[string]string{MDClusterID: "c1"}, codes.Unauthenticated},
		{"bad token", AuthToken, map[string]string{"authorization": "Bearer not-a-jwt", MDClusterID: "c1"}, codes.Unauthenticated},
		{"no scheme", AuthToken, map[string]string{"authorization": tok, MDClusterID: "c1"}, codes.Unauthenticated},
		{"no cluster id", AuthToken, map[string]string{"authorization": "Bearer " + tok}, codes.InvalidArgument},
		{"dotted cluster id", AuthToken, map[string]string{"authorization": "Bearer " + tok, MDClusterID: "a.b"}, codes.InvalidArgument},
		{"none, no cluster id", AuthNone, map[string]string{}, codes.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, called, err := runAuth(t, tt.mode, tt.md)
			if status.Code(err) != tt.code {
				t.Fatalf("code = %v, want %v (err %v)", status.Code(err), tt.code, err)
			}
			if called {
				t.Fatal("handler must not run")
			}
		})
	}
}

func TestAuthInterceptorToken(t *testing.T) {
	got, called, err := runAuth(t, AuthToken, map[string]string{
		"authorization": "Bearer " + devToken(t, "acme"), MDClusterID: "c1", MDClusterName: "prod"})
	if err != nil || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if want := (identity.Identity{TenantID: "acme", ClusterID: "c1", ClusterName: "prod"}); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}

func TestAuthInterceptorNone(t *testing.T) {
	got, called, err := runAuth(t, AuthNone, map[string]string{MDClusterID: "c1"})
	if err != nil || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if want := (identity.Identity{TenantID: "local", ClusterID: "c1"}); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}
