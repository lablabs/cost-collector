package ingest

import (
	"context"
	"errors"
	"fmt"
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
		{"no token", AuthToken, map[string]string{}, codes.Unauthenticated},
		{"bad token", AuthToken, map[string]string{"authorization": "Bearer not-a-jwt"}, codes.Unauthenticated},
		{"no scheme", AuthToken, map[string]string{"authorization": tok}, codes.Unauthenticated},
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
		"authorization":   "Bearer " + signedToken(t),
		"cost-cluster-id": "c1", "cost-cluster-name": "prod"})
	if err != nil || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if want := (identity.Identity{TenantID: "acme"}); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}

func TestAuthInterceptorNone(t *testing.T) {
	got, called, err := runAuth(t, AuthNone, map[string]string{})
	if err != nil || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if want := (identity.Identity{TenantID: "local"}); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}

// errVerifier is a verifier that always returns err.
type errVerifier struct{ err error }

// Verify returns the stored error.
func (e errVerifier) Verify(context.Context, string) (identity.Principal, error) {
	return identity.Principal{}, e.err
}

func TestAuthenticateUnavailable(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.New(map[string]string{"authorization": "Bearer x"}))
	cases := []struct {
		err  error
		code codes.Code
		msg  string
	}{
		{fmt.Errorf("x: %w", identity.ErrUnavailable), codes.Unavailable, "auth service unavailable"},
		{errors.New("plain"), codes.Unauthenticated, "invalid token"},
	}
	for _, tc := range cases {
		_, err := authenticate(ctx, AuthToken, errVerifier{tc.err})
		if status.Code(err) != tc.code || status.Convert(err).Message() != tc.msg {
			t.Errorf("err %v: got %v", tc.err, err)
		}
	}
}
