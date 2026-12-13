package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/lablabs/cost-collector/internal/identity"
)

// ErrInvalidToken is the error that Verify returns for each rejected token.
// The real reason goes to the log only.
var ErrInvalidToken = errors.New("invalid token")

type jwtVerifier struct {
	cfg Config
	src KeySource
	log logr.Logger
}

// NewJWTVerifier returns a Verifier that checks signed JWTs with the keys of src and the rules of cfg.
func NewJWTVerifier(cfg Config, src KeySource, log logr.Logger) (identity.Verifier, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("auth config: %w", err)
	}
	if src == nil {
		return nil, errors.New("auth key source must not be nil")
	}
	return &jwtVerifier{cfg: cfg, src: src, log: log}, nil
}

// rejection holds the reason of a rejected token and the token fields that are known at that point.
type rejection struct {
	reason   string
	kid, jti string
}

// Verify checks the header, the signature, the time claims, the tenant claim and the role claim of token.
// It returns ErrInvalidToken and logs the reason when a check fails. It never logs the token.
func (v *jwtVerifier) Verify(ctx context.Context, token string) (identity.Principal, error) {
	p, rej := v.verify(ctx, token)
	if rej != nil {
		// The sub claim can be personal data (an email address), so the log never contains it.
		v.log.Info("token rejected", "reason", rej.reason, "kid", rej.kid, "jti", rej.jti)
		return identity.Principal{}, ErrInvalidToken
	}
	return p, nil
}

func (v *jwtVerifier) verify(ctx context.Context, token string) (identity.Principal, *rejection) {
	alg, kid, rej := v.header(token)
	if rej != nil {
		return identity.Principal{}, rej
	}
	key, rej := v.key(ctx, alg, kid)
	if rej != nil {
		return identity.Principal{}, rej
	}

	opts := []jwt.ParseOption{
		jwt.WithKey(alg, key),
		jwt.WithValidate(true),
		jwt.WithAcceptableSkew(v.cfg.ClockSkew),
	}
	if v.cfg.Issuer != "" {
		opts = append(opts, jwt.WithIssuer(v.cfg.Issuer))
	}
	if v.cfg.Audience != "" {
		opts = append(opts, jwt.WithAudience(v.cfg.Audience))
	}
	tok, err := jwt.ParseString(token, opts...)
	if err != nil {
		return identity.Principal{}, &rejection{reason: err.Error(), kid: kid}
	}

	sub, _ := tok.Subject()
	jti, _ := tok.JwtID()
	reject := func(format string, args ...any) *rejection {
		return &rejection{reason: fmt.Sprintf(format, args...), kid: kid, jti: jti}
	}
	exp, ok := tok.Expiration()
	if !ok {
		return identity.Principal{}, reject("exp claim is missing")
	}
	tenants, err := v.tenant(tok)
	if err != nil {
		return identity.Principal{}, reject("%v", err)
	}
	if err := v.role(tok); err != nil {
		return identity.Principal{}, reject("%v", err)
	}
	p := identity.Principal{TenantIDs: tenants, Subject: sub, TokenID: jti, KeyID: kid, ExpiresAt: exp}
	if len(tenants) == 1 {
		p.TenantID = tenants[0]
	}
	return p, nil
}

// header reads alg and kid from the unverified compact header and checks them.
func (v *jwtVerifier) header(token string) (jwa.SignatureAlgorithm, string, *rejection) {
	var none jwa.SignatureAlgorithm
	msg, err := jws.ParseString(token, jws.WithCompact())
	if err != nil {
		return none, "", &rejection{reason: "malformed token: " + err.Error()}
	}
	sigs := msg.Signatures()
	if len(sigs) != 1 {
		return none, "", &rejection{reason: fmt.Sprintf("token has %d signatures, want 1", len(sigs))}
	}
	hdr := sigs[0].ProtectedHeaders()
	kid, _ := hdr.KeyID()
	if kid == "" {
		return none, "", &rejection{reason: "kid header is missing"}
	}
	alg, ok := hdr.Algorithm()
	if !ok || !v.cfg.allows(alg.String()) {
		return none, "", &rejection{reason: fmt.Sprintf("alg %q is not allowed", alg.String()), kid: kid}
	}
	return alg, kid, nil
}

// key finds the key with kid, refreshes the source once on a miss and checks that the key fits alg.
func (v *jwtVerifier) key(ctx context.Context, alg jwa.SignatureAlgorithm, kid string) (jwk.Key, *rejection) {
	key, err := v.lookup(ctx, kid)
	if err != nil {
		return nil, &rejection{reason: err.Error(), kid: kid}
	}
	if key == nil {
		v.src.Refresh(ctx)
		if key, err = v.lookup(ctx, kid); err != nil {
			return nil, &rejection{reason: err.Error(), kid: kid}
		}
		if key == nil {
			return nil, &rejection{reason: "no key with this kid", kid: kid}
		}
	}
	if kalg, ok := key.Algorithm(); ok && kalg.String() != alg.String() {
		return nil, &rejection{reason: fmt.Sprintf("header alg %q does not match key alg %q", alg.String(), kalg.String()), kid: kid}
	}
	if !keyFits(alg.String(), key) {
		return nil, &rejection{reason: fmt.Sprintf("key type does not fit alg %q (need %s)", alg.String(), supportedAlgorithms[alg.String()]), kid: kid}
	}
	return key, nil
}

// lookup returns the key with kid from the source, or nil when the set has no such key.
func (v *jwtVerifier) lookup(ctx context.Context, kid string) (jwk.Key, error) {
	set, err := v.src.Keys(ctx)
	if err != nil {
		return nil, fmt.Errorf("key set not available: %w", err)
	}
	key, ok := set.LookupKeyID(kid)
	if !ok {
		return nil, nil
	}
	return key, nil
}

// curveKey is a key with a crv parameter.
type curveKey interface {
	Crv() (jwa.EllipticCurveAlgorithm, bool)
}

// keyFits reports whether the key type and curve of key fit alg.
func keyFits(alg string, key jwk.Key) bool {
	crv := func() string {
		ck, ok := key.(curveKey)
		if !ok {
			return ""
		}
		c, _ := ck.Crv()
		return c.String()
	}
	switch alg {
	case "ES256":
		return key.KeyType() == jwa.EC() && crv() == jwa.P256().String()
	case "EdDSA":
		return key.KeyType() == jwa.OKP() && crv() == jwa.Ed25519().String()
	case "RS256":
		return key.KeyType() == jwa.RSA()
	}
	return false
}

// tenant returns the tenant IDs of the tenant claim, each safe as a subject token.
// The claim is a string. With MultiTenant it can also be a non-empty array of strings; duplicates are dropped.
func (v *jwtVerifier) tenant(tok jwt.Token) ([]string, error) {
	var raw any
	if err := tok.Get(v.cfg.TenantClaim, &raw); err != nil {
		return nil, fmt.Errorf("tenant claim %q is missing", v.cfg.TenantClaim)
	}
	var list []string
	switch r := raw.(type) {
	case string:
		list = []string{r}
	case []string:
		if !v.cfg.MultiTenant {
			return nil, fmt.Errorf("tenant claim %q is not a string", v.cfg.TenantClaim)
		}
		list = r
	case []any:
		if !v.cfg.MultiTenant {
			return nil, fmt.Errorf("tenant claim %q is not a string", v.cfg.TenantClaim)
		}
		for _, e := range r {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("tenant claim %q is not a string or an array of strings", v.cfg.TenantClaim)
			}
			list = append(list, s)
		}
	default:
		return nil, fmt.Errorf("tenant claim %q is not a string", v.cfg.TenantClaim)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("tenant claim %q must not be empty", v.cfg.TenantClaim)
	}
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, s := range list {
		if err := identity.ValidSubjectToken("tenant claim", s); err != nil {
			return nil, err
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// role returns an error unless the role claim is a string or an array of strings that contains the required role.
func (v *jwtVerifier) role(tok jwt.Token) error {
	var raw any
	if err := tok.Get(v.cfg.RoleClaim, &raw); err != nil {
		return fmt.Errorf("role claim %q is missing", v.cfg.RoleClaim)
	}
	var roles []string
	switch r := raw.(type) {
	case string:
		roles = []string{r}
	case []string:
		roles = r
	case []any:
		for _, e := range r {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("role claim %q is not a string or an array of strings", v.cfg.RoleClaim)
			}
			roles = append(roles, s)
		}
	default:
		return fmt.Errorf("role claim %q is not a string or an array of strings", v.cfg.RoleClaim)
	}
	for _, r := range roles {
		if r == v.cfg.RequiredRole {
			return nil
		}
	}
	return fmt.Errorf("role claim %q does not contain %q", v.cfg.RoleClaim, v.cfg.RequiredRole)
}
