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
	return NewHandler(HandlerConfig{Analytics: &Mount{Verifier: newFake()}, Data: &Mount{Verifier: newFake()}})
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
	for _, path := range []string{"/api/v1/analytics/whoami", "/api/v1/data/whoami"} {
		var h http.Handler
		if path == "/api/v1/analytics/whoami" {
			h = NewHandler(HandlerConfig{Analytics: &Mount{Verifier: f}})
		} else {
			h = NewHandler(HandlerConfig{Data: &Mount{Verifier: f}})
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
	for _, path := range []string{"/api/v1/analytics/whoami", "/api/v1/data/whoami"} {
		if rec := get(newTestHandler(), path, ""); rec.Code != 401 {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
	}
}

// TestMountsUseTheirOwnVerifier checks that each API accepts only the tokens of its own verifier.
func TestMountsUseTheirOwnVerifier(t *testing.T) {
	ext, pub := newFake(), &fakeVerifier{tokens: map[string]identity.Principal{"ui": {Subject: "bob", TenantIDs: []string{"acme"}}}}
	h := NewHandler(HandlerConfig{Analytics: &Mount{Verifier: ext}, Data: &Mount{Verifier: pub}})
	tests := []struct {
		path, token string
		want        int
	}{
		{"/api/v1/analytics/whoami", "good", 200},
		{"/api/v1/analytics/whoami", "ui", 401},
		{"/api/v1/data/whoami", "ui", 200},
		{"/api/v1/data/whoami", "good", 401},
	}
	for _, tt := range tests {
		if rec := get(h, tt.path, tt.token); rec.Code != tt.want {
			t.Errorf("%s with %s: status %d, want %d", tt.path, tt.token, rec.Code, tt.want)
		}
	}
}

// TestDisabledMountAnswers404 checks that an API without a Mount has no routes.
func TestDisabledMountAnswers404(t *testing.T) {
	h := NewHandler(HandlerConfig{Analytics: &Mount{Verifier: newFake()}})
	if rec := get(h, "/api/v1/data/whoami", "good"); rec.Code != 404 {
		t.Fatalf("data whoami without a data Mount: status %d, want 404", rec.Code)
	}
	if rec := get(h, "/api/v1/whoami", "good"); rec.Code != 404 {
		t.Fatalf("old whoami path: status %d, want 404", rec.Code)
	}
}

// TestBasePath checks that BasePath moves both APIs and the basePath of the Swagger document, and that the
// default paths then answer 404.
func TestBasePath(t *testing.T) {
	h := NewHandler(HandlerConfig{BasePath: "/cost-collector/v1", Analytics: &Mount{Verifier: newFake()}, Data: &Mount{Verifier: newFake()}})
	for path, want := range map[string]int{
		"/cost-collector/v1/analytics/whoami": 200,
		"/cost-collector/v1/data/whoami":      200,
		"/api/v1/analytics/whoami":            404,
		"/cost-collector/v1/nope":             404,
	} {
		if rec := get(h, path, "good"); rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
	if rec := get(h, "/cost-collector/v1/nope", "good"); strings.TrimSpace(rec.Body.String()) != `{"error":"not found"}` {
		t.Errorf("unknown path under the base: body %s", rec.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(get(h, "/api/docs/swagger.json", "").Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["basePath"] != "/cost-collector/v1" {
		t.Fatalf("basePath = %v, want /cost-collector/v1", doc["basePath"])
	}
	// Another handler with the default keeps /api/v1: the base path is per handler, not global.
	if err := json.Unmarshal(get(newTestHandler(), "/api/docs/swagger.json", "").Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["basePath"] != DefaultBasePath {
		t.Fatalf("default basePath = %v, want %s", doc["basePath"], DefaultBasePath)
	}
}

// TestDocsDisabled checks that DisableDocs removes the Swagger UI and document, and keeps the APIs.
func TestDocsDisabled(t *testing.T) {
	h := NewHandler(HandlerConfig{DisableDocs: true, Analytics: &Mount{Verifier: newFake()}})
	for _, path := range []string{"/api/docs", "/api/docs?ref=docs", "/api/docs/", "/api/docs/index.html", "/api/docs/swagger.json", "/api/docs/swagger-ui.css"} {
		rec := get(h, path, "")
		if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"not found"}` {
			t.Errorf("%s: status %d body %s, want the JSON 404", path, rec.Code, rec.Body)
		}
	}
	if rec := get(h, "/api/v1/analytics/whoami", "good"); rec.Code != 200 {
		t.Fatalf("analytics whoami with docs off: status %d", rec.Code)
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
	for _, path := range []string{"/analytics/whoami", "/data/whoami"} {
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
	// The page is at /api/docs. A query string, for example ?ref=docs, is ignored.
	for _, target := range []string{"/api/docs", "/api/docs?ref=docs"} {
		rec := get(newTestHandler(), target, "")
		if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: status %d type %q", target, rec.Code, rec.Header().Get("Content-Type"))
		}
		body := rec.Body.String()
		// The page has no trailing slash, so its assets must be docs/... to resolve under /api/docs/.
		for _, want := range []string{`href="docs/swagger-ui.css"`, `src="docs/swagger-ui-bundle.js"`, `src="docs/swagger-ui-standalone-preset.js"`,
			// html/template escapes the slashes of the spec URL in the script.
			`\/api\/docs\/swagger.json`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: body has no %s", target, want)
			}
		}
		if strings.Contains(body, `"./`) {
			t.Errorf("%s: body still has a ./ asset path", target)
		}
	}
}

func TestSwaggerUIOldPathsRedirect(t *testing.T) {
	for target, want := range map[string]string{
		"/api/docs/":               "/api/docs",
		"/api/docs/index.html":     "/api/docs",
		"/api/docs/?ref=x":         "/api/docs?ref=x",
		"/api/docs/index.html?a=b": "/api/docs?a=b",
	} {
		rec := get(newTestHandler(), target, "")
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != want {
			t.Errorf("%s: status %d location %q, want 301 %q", target, rec.Code, rec.Header().Get("Location"), want)
		}
	}
}

func TestSwaggerUIAssets(t *testing.T) {
	rec := get(newTestHandler(), "/api/docs/swagger-ui.css", "")
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("status %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestNotFound(t *testing.T) {
	rec := get(newTestHandler(), "/api/nope", "")
	if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"not found"}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}
