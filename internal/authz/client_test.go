package authz

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	apiIngest    = authzv1.Api_API_INGEST
	apiAnalytics = authzv1.Api_API_ANALYTICS
	apiData      = authzv1.Api_API_DATA
	trGRPC       = authzv1.Transport_TRANSPORT_GRPC
	trNATS       = authzv1.Transport_TRANSPORT_NATS
	trHTTP       = authzv1.Transport_TRANSPORT_HTTP
)

func TestClientAllow(t *testing.T) {
	clk := newFakeClock()
	exp := clk.Now().Add(time.Hour)
	f := &fakeAuthz{secret: testSecret}
	f.setHandler(answer(allow(0, exp, "t1")))
	c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: 5 * time.Minute, Clock: clk.Now}, logr.Discard())

	p, err := c.Authorize(context.Background(), "tok-1", apiIngest, trGRPC)
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "t1" || !slices.Equal(p.TenantIDs, []string{"t1"}) || p.Subject != "u" || p.TokenID != "k1" || p.KeyID != "" || !p.ExpiresAt.Equal(exp) {
		t.Fatalf("principal %+v", p)
	}
	req, auth := f.last()
	if auth != "Bearer "+testSecret {
		t.Fatalf("authorization %q", auth)
	}
	if req.GetToken() != "tok-1" || req.GetApi() != apiIngest || req.GetTransport() != trGRPC {
		t.Fatalf("request %+v", req)
	}
}

func TestClientDeny(t *testing.T) {
	for _, d := range []authzv1.Decision{authzv1.Decision_DECISION_DENY, authzv1.Decision_DECISION_UNSPECIFIED} {
		t.Run(d.String(), func(t *testing.T) {
			f := &fakeAuthz{}
			f.setHandler(answer(&authzv1.AuthorizeResponse{Decision: d, TenantIds: []string{"t1"}}))
			c := startFake(t, f, Config{Timeout: time.Second}, logr.Discard())
			_, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC)
			if !errors.Is(err, ErrDenied) || errors.Is(err, identity.ErrUnavailable) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

func TestClientAllowChecks(t *testing.T) {
	clk := newFakeClock()
	tests := []struct {
		name string
		api  authzv1.Api
		resp *authzv1.AuthorizeResponse
	}{
		{"no tenants", apiIngest, allow(0, time.Time{})},
		{"tenant with dot", apiIngest, allow(0, time.Time{}, "a.b")},
		{"empty tenant", apiIngest, allow(0, time.Time{}, "")},
		{"ingest two tenants", apiIngest, allow(0, time.Time{}, "t1", "t2")},
		{"expired", apiIngest, allow(0, clk.Now().Add(-time.Second), "t1")},
		{"expires now", apiData, allow(0, clk.Now(), "t1")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeAuthz{}
			f.setHandler(answer(tt.resp))
			c := startFake(t, f, Config{Timeout: time.Second, Clock: clk.Now}, logr.Discard())
			_, err := c.Authorize(context.Background(), "tok", tt.api, trGRPC)
			if !errors.Is(err, ErrDenied) || errors.Is(err, identity.ErrUnavailable) {
				t.Fatalf("err %v", err)
			}
		})
	}
	t.Run("analytics two tenants", func(t *testing.T) {
		f := &fakeAuthz{}
		f.setHandler(answer(allow(0, time.Time{}, "t1", "t2")))
		c := startFake(t, f, Config{Timeout: time.Second, Clock: clk.Now}, logr.Discard())
		p, err := c.Authorize(context.Background(), "tok", apiAnalytics, trHTTP)
		if err != nil {
			t.Fatal(err)
		}
		if p.TenantID != "" || !slices.Equal(p.TenantIDs, []string{"t1", "t2"}) || !p.ExpiresAt.IsZero() {
			t.Fatalf("principal %+v", p)
		}
	})
}

func TestClientErrors(t *testing.T) {
	fail := func(code codes.Code) func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
		return func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
			return nil, status.Error(code, "boom")
		}
	}
	slow := func(ctx context.Context, _ *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
			return allow(0, time.Time{}, "t1"), nil
		}
	}
	tests := []struct {
		name    string
		secret  string // fake expects this secret
		file    string // "" uses the default file; "missing" points to no file
		handler func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error)
	}{
		{"unavailable", "", "", fail(codes.Unavailable)},
		{"bad secret", "other", "", answer(allow(0, time.Time{}, "t1"))},
		{"internal", "", "", fail(codes.Internal)},
		{"timeout", "", "", slow},
		{"token file missing", "", "missing", answer(allow(0, time.Time{}, "t1"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeAuthz{secret: tt.secret}
			f.setHandler(tt.handler)
			cfg := Config{Timeout: 50 * time.Millisecond, MaxCacheTTL: time.Minute}
			if tt.file == "missing" {
				cfg.TokenFile = t.TempDir() + "/nope"
			}
			c := startFake(t, f, cfg, logr.Discard())
			start := time.Now()
			_, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC)
			if !errors.Is(err, identity.ErrUnavailable) || errors.Is(err, ErrDenied) {
				t.Fatalf("err %v", err)
			}
			if time.Since(start) > time.Second {
				t.Fatalf("call took %v; Timeout not applied", time.Since(start))
			}
		})
	}
}

func TestClientCallerDeadlineWins(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(func(ctx context.Context, _ *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	c := startFake(t, f, Config{Timeout: 10 * time.Second}, logr.Discard())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Authorize(ctx, "tok", apiIngest, trNATS)
	if !errors.Is(err, identity.ErrUnavailable) || time.Since(start) > 2*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}

func TestClientErrorNotCached(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
		return nil, status.Error(codes.Unavailable, "down")
	})
	c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: time.Minute}, logr.Discard())
	if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); !errors.Is(err, identity.ErrUnavailable) {
		t.Fatalf("first: %v", err)
	}
	f.setHandler(answer(allow(time.Minute, time.Time{}, "t1")))
	if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
		t.Fatalf("second: %v", err)
	}
	if n := f.calls(); n != 2 {
		t.Fatalf("calls %d, want 2", n)
	}
}

func TestNewClientConfig(t *testing.T) {
	if _, err := NewClient(Config{TokenFile: "x", Insecure: true}, logr.Discard()); err == nil {
		t.Fatal("want error for empty Address")
	}
	if _, err := NewClient(Config{Address: "dns:///a:1", Insecure: true}, logr.Discard()); err == nil {
		t.Fatal("want error for empty TokenFile")
	}
	if _, err := NewClient(Config{Address: "dns:///a:1", TokenFile: "x", CAFile: t.TempDir() + "/none"}, logr.Discard()); err == nil {
		t.Fatal("want error for missing CA file")
	}
	bad := writeSecret(t, "not a pem")
	if _, err := NewClient(Config{Address: "dns:///a:1", TokenFile: "x", CAFile: bad}, logr.Discard()); err == nil {
		t.Fatal("want error for CA file without certificates")
	}
	c, err := NewClient(Config{Address: "dns:///a:1", TokenFile: "x"}, logr.Discard())
	if err != nil {
		t.Fatalf("system roots: %v", err)
	}
	_ = c.Close()
	_ = os.Remove(bad)
}
