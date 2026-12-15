package api

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-logr/logr"
	httpSwagger "github.com/swaggo/http-swagger/v2"

	"github.com/lablabs/cost-collector/internal/collector/api/docs"
	"github.com/lablabs/cost-collector/internal/identity"
)

// DefaultBasePath is the default base path of the APIs: the analytics API is under <base>/analytics, the data API
// under <base>/data.
const DefaultBasePath = "/api/v1"

// DocsPath is the Swagger UI page of the HTTP API, with no trailing slash.
// Its assets and swagger.json are under DocsPath + "/".
const DocsPath = "/api/docs"

// Mount holds the token verifier of one API.
type Mount struct {
	Verifier identity.Verifier
	Ready    func() bool
}

// HandlerConfig holds the APIs to serve. A nil Mount turns its API off: its paths answer 404.
type HandlerConfig struct {
	// BasePath of both APIs and the basePath of the Swagger document. Empty means DefaultBasePath.
	BasePath string
	// DisableDocs turns off the Swagger UI and document under DocsPath: their paths answer 404.
	DisableDocs bool
	Analytics   *Mount
	Data        *Mount
	// Costs reads the allocation data. Nil: the cost routes answer 503 "storage not configured".
	Costs CostReader
	// Log receives the store errors of the handlers. The zero value discards them.
	Log logr.Logger
}

// NewHandler returns the API router. The caller mounts it on the prefixes of MountPrefixes(cfg.BasePath).
// Each API checks the tokens with its own verifier, so a token of one API never passes on the other API.
func NewHandler(cfg HandlerConfig) http.Handler {
	base := cfg.BasePath
	if base == "" {
		base = DefaultBasePath
	}
	mux := http.NewServeMux()
	if m := cfg.Analytics; m != nil {
		analyticsRoutes(mux, base+"/analytics", Authenticate(m.Verifier, m.Ready), cfg.Costs, cfg.Log)
	}
	if m := cfg.Data; m != nil {
		dataRoutes(mux, base+"/data", Authenticate(m.Verifier, m.Ready))
	}
	if !cfg.DisableDocs {
		// A copy of the generated spec with this handler's base path, so two handlers never share it.
		spec := *docs.SwaggerInfo
		spec.BasePath = base
		doc := []byte(spec.ReadDoc())
		mux.HandleFunc("GET "+DocsPath+"/swagger.json", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(doc)
		})
		swagger := httpSwagger.Handler(httpSwagger.URL(DocsPath + "/swagger.json"))
		page := docsPage(swagger)
		mux.HandleFunc("GET "+DocsPath, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(page)
		})
		// The old page paths of http-swagger (/api/docs/ redirected to /api/docs/index.html) keep working.
		mux.HandleFunc("GET "+DocsPath+"/{$}", redirectToDocs)
		mux.HandleFunc("GET "+DocsPath+"/index.html", redirectToDocs)
		mux.Handle("GET "+DocsPath+"/", swagger)
	}
	for _, prefix := range MountPrefixes(base) {
		mux.HandleFunc(prefix, func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, http.StatusNotFound, "not found")
		})
	}
	return mux
}

// MountPrefixes returns the path prefixes to mount the handler of NewHandler on: /api/ (the documents), and the
// base path when it is outside /api/.
func MountPrefixes(base string) []string {
	if base == "" {
		base = DefaultBasePath
	}
	if strings.HasPrefix(base+"/", "/api/") {
		return []string{"/api/"}
	}
	return []string{"/api/", base + "/"}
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

// docsPage renders the Swagger UI index of http-swagger once, for DocsPath. The index loads its assets as
// "./swagger-ui.css" and so on, which from DocsPath (no trailing slash) would resolve to /api/; "docs/" makes
// them resolve under DocsPath + "/". It stays relative, so the page also works behind a path prefix
// (for example the API server proxy).
func docsPage(swagger http.Handler) []byte {
	r, _ := http.NewRequest(http.MethodGet, DocsPath+"/index.html", nil)
	r.RequestURI = DocsPath + "/index.html"
	var w bufferWriter
	swagger.ServeHTTP(&w, r)
	return bytes.ReplaceAll(w.body.Bytes(), []byte(`"./`), []byte(`"docs/`))
}

// redirectToDocs sends an old page path of the Swagger UI to DocsPath, with the query. The target is always the
// fixed local path DocsPath, so the query cannot make it an open redirect.
func redirectToDocs(w http.ResponseWriter, r *http.Request) {
	target := url.URL{Path: DocsPath, RawQuery: r.URL.Query().Encode()}
	w.Header().Set("Location", target.String())
	w.WriteHeader(http.StatusMovedPermanently)
}

// bufferWriter is a minimal http.ResponseWriter that keeps the body, to render a page once.
type bufferWriter struct {
	header http.Header
	body   bytes.Buffer
}

// Header returns the header map, made on first use.
func (b *bufferWriter) Header() http.Header {
	if b.header == nil {
		b.header = http.Header{}
	}
	return b.header
}

// Write appends to the body.
func (b *bufferWriter) Write(p []byte) (int, error) { return b.body.Write(p) }

// WriteHeader ignores the status: the page is served with 200.
func (b *bufferWriter) WriteHeader(int) {}
