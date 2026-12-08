package api

import (
	"net/http"

	"github.com/go-logr/logr"
	httpSwagger "github.com/swaggo/http-swagger/v2"

	"github.com/lablabs/cost-collector/internal/collector/api/docs"
	"github.com/lablabs/cost-collector/internal/identity"
)

// ExternalBasePath is the base path of the external API for Grafana and other services.
const ExternalBasePath = "/api/v1/external"

// PublicBasePath is the base path of the public API for the UI.
const PublicBasePath = "/api/v1/public"

// Mount holds the token verifier of one API.
type Mount struct {
	Verifier identity.Verifier
	Ready    func() bool
}

// HandlerConfig holds the APIs to serve. A nil Mount turns its API off: its paths answer 404.
type HandlerConfig struct {
	External *Mount
	Public   *Mount
	// Costs reads the allocation data. Nil: the cost routes answer 503 "storage not configured".
	Costs CostReader
	// Log receives the store errors of the handlers. The zero value discards them.
	Log logr.Logger
}

// NewHandler returns the API router. The caller mounts it with mux.Handle("/api/", h).
// Each API checks the tokens with its own verifier, so a token of one API never passes on the other API.
func NewHandler(cfg HandlerConfig) http.Handler {
	mux := http.NewServeMux()
	if m := cfg.External; m != nil {
		externalRoutes(mux, ExternalBasePath, Authenticate(m.Verifier, m.Ready), cfg.Costs, cfg.Log)
	}
	if m := cfg.Public; m != nil {
		publicRoutes(mux, PublicBasePath, Authenticate(m.Verifier, m.Ready))
	}
	mux.HandleFunc("GET /api/docs/swagger.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(docs.SwaggerInfo.ReadDoc()))
	})
	mux.Handle("GET /api/docs/", httpSwagger.Handler(httpSwagger.URL("/api/docs/swagger.json")))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return mux
}

// externalRoutes registers the routes of the external API under base. Each route uses auth.
func externalRoutes(mux *http.ServeMux, base string, auth func(http.Handler) http.Handler, costs CostReader, log logr.Logger) {
	h := costHandlers{costs: costs, log: log}
	mux.Handle("GET "+base+"/whoami", auth(http.HandlerFunc(whoami)))
	mux.Handle("GET "+base+"/allocation", auth(http.HandlerFunc(h.allocation)))
	mux.Handle("GET "+base+"/allocation/values", auth(http.HandlerFunc(h.values)))
	mux.Handle("GET "+base+"/allocation/label-keys", auth(http.HandlerFunc(h.labelKeys)))
}

// publicRoutes registers the routes of the public API under base. Each route uses auth.
func publicRoutes(mux *http.ServeMux, base string, auth func(http.Handler) http.Handler) {
	mux.Handle("GET "+base+"/whoami", auth(http.HandlerFunc(whoami)))
}
