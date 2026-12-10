package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lablabs/cost-collector/internal/identity"
)

type fakeVerifier struct {
	tokens map[string]identity.Principal
	calls  int
}

func (f *fakeVerifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	f.calls++
	if p, ok := f.tokens[token]; ok {
		return p, nil
	}
	return identity.Principal{}, errors.New("unknown token")
}

func newFake() *fakeVerifier {
	return &fakeVerifier{tokens: map[string]identity.Principal{
		"good": {Subject: "alice", TenantIDs: []string{"acme", "globex"}},
	}}
}

func okHandler(got *identity.Principal) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := PrincipalFrom(r.Context()); ok && got != nil {
			*got = p
		}
		w.WriteHeader(http.StatusOK)
	})
}

func do(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestAuthenticateRejects(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*http.Request)
		status    int
		www, body string
	}{
		{"no header", func(r *http.Request) {}, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"basic", func(r *http.Request) { r.Header.Set("Authorization", "Basic x") }, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"empty bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"unknown", func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, 401, `Bearer error="invalid_token"`, `{"error":"invalid token"}`},
		{"query token", func(r *http.Request) { r.URL.RawQuery = "access_token=good" }, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"subprotocol without upgrade", func(r *http.Request) { r.Header.Set("Sec-WebSocket-Protocol", "cost.v1, bearer.good") }, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"upgrade without connection", func(r *http.Request) {
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Sec-WebSocket-Protocol", "bearer.good")
		}, 401, "Bearer", `{"error":"missing bearer token"}`},
		{"connection upgrade with h2c", func(r *http.Request) {
			r.Header.Set("Connection", "upgrade")
			r.Header.Set("Upgrade", "h2c")
			r.Header.Set("Sec-WebSocket-Protocol", "bearer.good")
		}, 401, "Bearer", `{"error":"missing bearer token"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/x", nil)
			tc.mutate(r)
			rec := do(Authenticate(newFake(), nil)(okHandler(nil)), r)
			if rec.Code != tc.status || rec.Header().Get("WWW-Authenticate") != tc.www {
				t.Fatalf("got %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
			}
			if strings.TrimSpace(rec.Body.String()) != tc.body {
				t.Fatalf("body %q", rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("content type %q", ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("cache control %q", cc)
			}
		})
	}
}

func TestAuthenticateAccepts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"Bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer good") }},
		{"lower", func(r *http.Request) { r.Header.Set("Authorization", "bearer good") }},
		{"spaces", func(r *http.Request) { r.Header.Set("Authorization", "Bearer   good") }},
		{"ws one line", func(r *http.Request) {
			r.Header.Set("Connection", "keep-alive, Upgrade")
			r.Header.Set("Upgrade", "WebSocket")
			r.Header.Set("Sec-WebSocket-Protocol", "cost.v1, bearer.good")
		}},
		{"ws two lines", func(r *http.Request) {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			r.Header.Add("Sec-WebSocket-Protocol", "cost.v1")
			r.Header.Add("Sec-WebSocket-Protocol", "bearer.good")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/x", nil)
			tc.mutate(r)
			var got identity.Principal
			rec := do(Authenticate(newFake(), nil)(okHandler(&got)), r)
			if rec.Code != 200 || got.Subject != "alice" {
				t.Fatalf("got %d %+v", rec.Code, got)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("cache control %q", cc)
			}
		})
	}
}

func TestAuthenticateNotReady(t *testing.T) {
	v := newFake()
	r := httptest.NewRequest("GET", "/x", nil)
	r.Header.Set("Authorization", "Bearer good")
	rec := do(Authenticate(v, func() bool { return false })(okHandler(nil)), r)
	if rec.Code != 503 || strings.TrimSpace(rec.Body.String()) != `{"error":"auth keys not loaded"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if v.calls != 0 {
		t.Fatal("verifier called")
	}
}

func TestAuthenticateMissingTokenBeforeReady(t *testing.T) {
	r := httptest.NewRequest("GET", "/x", nil)
	rec := do(Authenticate(newFake(), func() bool { return false })(okHandler(nil)), r)
	if rec.Code != 401 || strings.TrimSpace(rec.Body.String()) != `{"error":"missing bearer token"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestAuthenticateReadyAccepts(t *testing.T) {
	r := httptest.NewRequest("GET", "/x", nil)
	r.Header.Set("Authorization", "Bearer good")
	rec := do(Authenticate(newFake(), func() bool { return true })(okHandler(nil)), r)
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
}

func tenantMux(p identity.Principal) *http.ServeMux {
	mux := http.NewServeMux()
	inject := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		})
	}
	mux.Handle("GET /api/v1/tenants/{tenant}/x", inject(RequireTenant(okHandler(nil))))
	mux.Handle("GET /api/v1/plain", inject(RequireTenant(okHandler(nil))))
	return mux
}

func TestRequireTenant(t *testing.T) {
	mux := tenantMux(identity.Principal{TenantIDs: []string{"acme", "globex"}})
	for path, want := range map[string]int{
		"/api/v1/tenants/acme/x":   200,
		"/api/v1/tenants/globex/x": 200,
		"/api/v1/tenants/other/x":  403,
		"/api/v1/tenants/a.b/x":    403,
		"/api/v1/plain":            404,
	} {
		rec := do(mux, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: got %d want %d", path, rec.Code, want)
		}
		if want == 403 && strings.TrimSpace(rec.Body.String()) != `{"error":"tenant not allowed"}` {
			t.Errorf("%s: body %q", path, rec.Body.String())
		}
	}
}

func TestRequireTenantNoPrincipal(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /t/{tenant}", RequireTenant(okHandler(nil)))
	if rec := do(mux, httptest.NewRequest("GET", "/t/acme", nil)); rec.Code != 403 {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestAuthenticateMiddlewareUnavailable(t *testing.T) {
	v := errVerifier{fmt.Errorf("x: %w", identity.ErrUnavailable)}
	r := httptest.NewRequest("GET", "/x", nil)
	r.Header.Set("Authorization", "Bearer good")
	rec := do(Authenticate(v, nil)(okHandler(nil)), r)
	if rec.Code != 503 || strings.TrimSpace(rec.Body.String()) != `{"error":"auth service unavailable"}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("WWW-Authenticate"); h != "" {
		t.Fatalf("WWW-Authenticate = %q", h)
	}
}

// errVerifier is a verifier that always returns err.
type errVerifier struct{ err error }

// Verify returns the stored error.
func (e errVerifier) Verify(context.Context, string) (identity.Principal, error) {
	return identity.Principal{}, e.err
}
