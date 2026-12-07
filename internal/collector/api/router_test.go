package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lablabs/cost-collector/internal/identity"
)

func newTestHandler() http.Handler {
	return NewHandler(HandlerConfig{External: &Mount{Verifier: newFake()}, Public: &Mount{Verifier: newFake()}})
}

func get(h http.Handler, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return do(h, r)
}

func TestWhoami(t *testing.T) {
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	f := newFake()
	p := f.tokens["good"]
	p.Subject = "u1"
	p.ExpiresAt = exp
	f.tokens["good"] = p
	for _, path := range []string{"/api/v1/external/whoami", "/api/v1/public/whoami"} {
		var h http.Handler
		if path == "/api/v1/external/whoami" {
			h = NewHandler(HandlerConfig{External: &Mount{Verifier: f}})
		} else {
			h = NewHandler(HandlerConfig{Public: &Mount{Verifier: f}})
		}
		rec := get(h, path, "good")
		if rec.Code != 200 {
			t.Fatalf("%s: status %d: %s", path, rec.Code, rec.Body)
		}
		want := `{"subject":"u1","tenants":["acme","globex"],"expires_at":"2030-01-02T03:04:05Z"}`
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("%s: got %s want %s", path, got, want)
		}
	}
}

func TestWhoamiNoToken(t *testing.T) {
	for _, path := range []string{"/api/v1/external/whoami", "/api/v1/public/whoami"} {
		if rec := get(newTestHandler(), path, ""); rec.Code != 401 {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
	}
}

// TestMountsUseTheirOwnVerifier checks that each API accepts only the tokens of its own verifier.
func TestMountsUseTheirOwnVerifier(t *testing.T) {
	ext, pub := newFake(), &fakeVerifier{tokens: map[string]identity.Principal{"ui": {Subject: "bob", TenantIDs: []string{"acme"}}}}
	h := NewHandler(HandlerConfig{External: &Mount{Verifier: ext}, Public: &Mount{Verifier: pub}})
	tests := []struct {
		path, token string
		want        int
	}{
		{"/api/v1/external/whoami", "good", 200},
		{"/api/v1/external/whoami", "ui", 401},
		{"/api/v1/public/whoami", "ui", 200},
		{"/api/v1/public/whoami", "good", 401},
	}
	for _, tt := range tests {
		if rec := get(h, tt.path, tt.token); rec.Code != tt.want {
			t.Errorf("%s with %s: status %d, want %d", tt.path, tt.token, rec.Code, tt.want)
		}
	}
}

// TestDisabledMountAnswers404 checks that an API without a Mount has no routes.
func TestDisabledMountAnswers404(t *testing.T) {
	h := NewHandler(HandlerConfig{External: &Mount{Verifier: newFake()}})
	if rec := get(h, "/api/v1/public/whoami", "good"); rec.Code != 404 {
		t.Fatalf("public whoami without a public Mount: status %d, want 404", rec.Code)
	}
	if rec := get(h, "/api/v1/whoami", "good"); rec.Code != 404 {
		t.Fatalf("old whoami path: status %d, want 404", rec.Code)
	}
}

func TestSwaggerJSON(t *testing.T) {
	rec := get(newTestHandler(), "/api/docs/swagger.json", "")
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["swagger"] != "2.0" || doc["basePath"] != "/api/v1" {
		t.Fatalf("bad header: %v %v", doc["swagger"], doc["basePath"])
	}
	for _, path := range []string{"/external/whoami", "/public/whoami"} {
		op := doc["paths"].(map[string]any)[path].(map[string]any)["get"].(map[string]any)
		sec := op["security"].([]any)
		if _, ok := sec[0].(map[string]any)["BearerAuth"]; !ok {
			t.Fatalf("%s: no BearerAuth: %v", path, sec)
		}
	}
	def := doc["securityDefinitions"].(map[string]any)["BearerAuth"].(map[string]any)
	if def["in"] != "header" {
		t.Fatalf("in = %v", def["in"])
	}
}

func TestSwaggerUI(t *testing.T) {
	rec := get(newTestHandler(), "/api/docs/index.html", "")
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("status %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestNotFound(t *testing.T) {
	rec := get(newTestHandler(), "/api/nope", "")
	if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"not found"}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}
