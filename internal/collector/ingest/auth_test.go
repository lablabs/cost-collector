package ingest

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lablabs/cost-collector/internal/auth/authtest"
	"github.com/lablabs/cost-collector/internal/identity"
)

func runAuth(t *testing.T, mode AuthMode, md map[string]string) (identity.Identity, bool, error) {
	t.Helper()
	pairs := metadata.New(md)
	ctx := metadata.NewIncomingContext(context.Background(), pairs)
	var got identity.Identity
	called := false
	h := func(ctx context.Context, _ any) (any, error) {
		called = true
		got, _ = identity.FromContext(ctx)
		return nil, nil
	}
	v := sharedIssuer(t).Verifier(t)
	_, err := UnaryAuthInterceptor(mode, v)(ctx, nil, &grpc.UnaryServerInfo{FullMethod: ingestMethodPrefix + "Report"}, h)
	return got, called, err
}

var (
	issuerOnce   sync.Once
	issuerShared *authtest.Issuer
)

// sharedIssuer returns one test issuer for all tests of the package, so a token and a verifier from different helpers match.
func sharedIssuer(t testing.TB) *authtest.Issuer {
	t.Helper()
	issuerOnce.Do(func() { issuerShared = authtest.NewIssuer(t, "ES256") })
	return issuerShared
}

// signedToken returns a signed agent token for the tenant "acme" that is valid for one hour.
func signedToken(t *testing.T) string {
	t.Helper()
	return sharedIssuer(t).AgentToken(t, "acme", time.Now().Add(time.Hour))
}

func TestAuthInterceptorRejects(t *testing.T) {
	tok := signedToken(t)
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
		"authorization": "Bearer " + signedToken(t), MDClusterID: "c1", MDClusterName: "prod"})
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
