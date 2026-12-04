package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestHandler() http.Handler {
	return NewHandler(HandlerConfig{Verifier: newFake()})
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
	h := NewHandler(HandlerConfig{Verifier: f})

	rec := get(h, "/api/v1/whoami", "good")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	want := `{"subject":"u1","tenants":["acme","globex"],"expires_at":"2030-01-02T03:04:05Z"}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestWhoamiNoToken(t *testing.T) {
	if rec := get(newTestHandler(), "/api/v1/whoami", ""); rec.Code != 401 {
		t.Fatalf("status %d", rec.Code)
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
	op := doc["paths"].(map[string]any)["/whoami"].(map[string]any)["get"].(map[string]any)
	sec := op["security"].([]any)
	if _, ok := sec[0].(map[string]any)["BearerAuth"]; !ok {
		t.Fatalf("no BearerAuth: %v", sec)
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
