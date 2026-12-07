package api

import (
	"encoding/json"
	"net/http"
	"time"
)

// WhoamiResponse is the JSON body of the whoami endpoint.
type WhoamiResponse struct {
	Subject   string    `json:"subject"`
	Tenants   []string  `json:"tenants"`
	ExpiresAt time.Time `json:"expires_at"`
}

// whoami returns the identity of the caller.
//
//	@Summary	Show the identity of the caller
//	@Security	BearerAuth
//	@Produce	json
//	@Success	200		{object}	WhoamiResponse
//	@Failure	401,503	{object}	ErrorResponse
//	@Router		/external/whoami [get]
//	@Router		/public/whoami [get]
func whoami(w http.ResponseWriter, r *http.Request) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing bearer token")
		return
	}
	tenants := p.TenantIDs
	if tenants == nil {
		tenants = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(WhoamiResponse{Subject: p.Subject, Tenants: tenants, ExpiresAt: p.ExpiresAt})
}
