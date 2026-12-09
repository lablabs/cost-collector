package api

import (
	"net/http"

	"github.com/go-logr/logr"
	httpSwagger "github.com/swaggo/http-swagger/v2"

	"github.com/lablabs/cost-collector/internal/collector/api/docs"
	"github.com/lablabs/cost-collector/internal/identity"
)

// AnalyticsBasePath is the base path of the analytics API for Grafana and other services.
const AnalyticsBasePath = "/api/v1/analytics"

// DataBasePath is the base path of the data API for the UI.
const DataBasePath = "/api/v1/data"

// Mount holds the token verifier of one API.
type Mount struct {
	Verifier identity.Verifier
	Ready    func() bool
}

// HandlerConfig holds the APIs to serve. A nil Mount turns its API off: its paths answer 404.
type HandlerConfig struct {
	Analytics *Mount
	Data      *Mount
	// Costs reads the allocation data. Nil: the cost routes answer 503 "storage not configured".
	Costs CostReader
	// Log receives the store errors of the handlers. The zero value discards them.
	Log logr.Logger
}

// NewHandler returns the API router. The caller mounts it with mux.Handle("/api/", h).
// Each API checks the tokens with its own verifier, so a token of one API never passes on the other API.
func NewHandler(cfg HandlerConfig) http.Handler {
	mux := http.NewServeMux()
	if m := cfg.Analytics; m != nil {
		analyticsRoutes(mux, AnalyticsBasePath, Authenticate(m.Verifier, m.Ready), cfg.Costs, cfg.Log)
	}
	if m := cfg.Data; m != nil {
		dataRoutes(mux, DataBasePath, Authenticate(m.Verifier, m.Ready))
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

// analyticsRoutes registers the routes of the analytics API under base. Each route uses auth.
func analyticsRoutes(mux *http.ServeMux, base string, auth func(http.Handler) http.Handler, costs CostReader, log logr.Logger) {
	h := costHandlers{costs: costs, log: log}
	mux.Handle("GET "+base+"/whoami", auth(http.HandlerFunc(whoami)))
	mux.Handle("GET "+base+"/allocation", auth(http.HandlerFunc(h.allocation)))
	mux.Handle("GET "+base+"/allocation/values", auth(http.HandlerFunc(h.values)))
	mux.Handle("GET "+base+"/allocation/label-keys", auth(http.HandlerFunc(h.labelKeys)))
}

// dataRoutes registers the routes of the data API under base. Each route uses auth.
func dataRoutes(mux *http.ServeMux, base string, auth func(http.Handler) http.Handler) {
	mux.Handle("GET "+base+"/whoami", auth(http.HandlerFunc(whoami)))
}
