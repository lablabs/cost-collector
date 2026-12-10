package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/lablabs/cost-collector/internal/identity"
)

type principalKey struct{}

const subprotocolPrefix = "bearer."

// Authenticate returns a middleware that verifies the bearer token of each request and stores the Principal in the request context.
// The token comes from the Authorization header. On a WebSocket upgrade request it can also
// come from a Sec-WebSocket-Protocol value with the prefix "bearer.". The query string is never read.
// When ready is not nil and returns false, the middleware answers 503 and does not call the verifier.
// A nil ready means always ready. Every response gets the header "Cache-Control: no-store".
// WebSocket rules for a future endpoint: the handler must echo only the non-token
// subprotocol (for example "cost.v1"), never the "bearer." value. It must close the
// connection at Principal.ExpiresAt, so a socket does not outlive its token.
func Authenticate(v identity.Verifier, ready func() bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			token := bearerToken(r)
			if token == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeError(w, http.StatusUnauthorized, "missing bearer token")
				return
			}
			if ready != nil && !ready() {
				writeError(w, http.StatusServiceUnavailable, "auth keys not loaded")
				return
			}
			p, err := v.Verify(r.Context(), token)
			if err != nil {
				if errors.Is(err, identity.ErrUnavailable) {
					writeError(w, http.StatusServiceUnavailable, "auth service unavailable")
					return
				}
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				writeError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		})
	}
}

// PrincipalFrom returns the Principal that Authenticate stored in ctx.
func PrincipalFrom(ctx context.Context) (identity.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(identity.Principal)
	return p, ok
}

// RequireTenant answers 403 unless the path value "tenant" is one of the tenants of the Principal.
func RequireTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant := r.PathValue("tenant")
		if tenant == "" {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		p, ok := PrincipalFrom(r.Context())
		if !ok || !slices.Contains(p.TenantIDs, tenant) {
			writeError(w, http.StatusForbidden, "tenant not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bearerToken finds the token in the request, or returns an empty string.
func bearerToken(r *http.Request) string {
	if scheme, rest, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		if t := strings.TrimSpace(rest); t != "" {
			return t
		}
	}
	if !isWebSocketUpgrade(r) {
		return ""
	}
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			if t, ok := strings.CutPrefix(part, subprotocolPrefix); ok && t != "" {
				return t
			}
		}
	}
	return ""
}

// isWebSocketUpgrade reports whether r asks for a WebSocket upgrade.
func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, line := range r.Header.Values("Connection") {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "upgrade") {
				return true
			}
		}
	}
	return false
}
