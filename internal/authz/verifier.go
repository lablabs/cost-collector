package authz

import (
	"context"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// verifier binds a Client to one API and one transport.
type verifier struct {
	c   *Client
	api authzv1.Api
	tr  authzv1.Transport
}

// NewVerifier returns an identity.Verifier that asks c for the given API and transport.
func NewVerifier(c *Client, api authzv1.Api, tr authzv1.Transport) identity.Verifier {
	return &verifier{c: c, api: api, tr: tr}
}

// Verify asks the authorizer about token.
func (v *verifier) Verify(ctx context.Context, token string) (identity.Principal, error) {
	return v.c.Authorize(ctx, token, v.api, v.tr)
}
