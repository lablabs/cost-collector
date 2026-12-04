package api

import (
	"net/http"

	httpSwagger "github.com/swaggo/http-swagger/v2"

	"github.com/lablabs/cost-collector/internal/collector/api/docs"
	"github.com/lablabs/cost-collector/internal/identity"
)

// HandlerConfig holds the dependencies of the API handler.
type HandlerConfig struct {
	Verifier identity.Verifier
	Ready    func() bool
}

// NewHandler returns the API router. The caller mounts it with mux.Handle("/api/", h).
func NewHandler(cfg HandlerConfig) http.Handler {
	auth := Authenticate(cfg.Verifier, cfg.Ready)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/whoami", auth(http.HandlerFunc(whoami)))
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
