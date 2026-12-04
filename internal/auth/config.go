package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// supportedAlgorithms maps each accepted signature algorithm to a description of its key type.
var supportedAlgorithms = map[string]string{
	"ES256": "EC P-256",
	"EdDSA": "OKP Ed25519",
	"RS256": "RSA",
}

// Config holds the claim and algorithm rules of the verifier.
type Config struct {
	// Issuer is the required iss claim. Empty means no check.
	Issuer string
	// Audience must be in the aud claim. Empty means no check.
	Audience string
	// TenantClaim is the name of the top-level claim with the tenant ID.
	TenantClaim string
	// MultiTenant allows an array of tenant IDs in the tenant claim.
	MultiTenant bool
	// RoleClaim is the name of the top-level claim with the role or the roles.
	RoleClaim string
	// RequiredRole must be in the role claim.
	RequiredRole string
	// Algorithms lists the allowed alg header values.
	Algorithms []string
	// ClockSkew is the tolerance for exp and nbf.
	ClockSkew time.Duration
}

// DefaultConfig returns the default verifier rules.
func DefaultConfig() Config {
	return Config{
		TenantClaim:  "tenant_id",
		RoleClaim:    "role",
		RequiredRole: "cost-agent",
		Algorithms:   []string{"ES256", "EdDSA", "RS256"},
		ClockSkew:    time.Minute,
	}
}

// Validate returns all problems of the config joined into one error.
func (c Config) Validate() error {
	var errs []error
	if c.TenantClaim == "" {
		errs = append(errs, errors.New("tenant claim must not be empty"))
	}
	if c.RoleClaim == "" {
		errs = append(errs, errors.New("role claim must not be empty"))
	}
	if c.TenantClaim != "" && c.TenantClaim == c.RoleClaim {
		errs = append(errs, errors.New("tenant claim and role claim must have different names"))
	}
	if c.RequiredRole == "" {
		errs = append(errs, errors.New("required role must not be empty"))
	}
	if c.ClockSkew < 0 {
		errs = append(errs, fmt.Errorf("clock skew %s must not be negative", c.ClockSkew))
	}
	if len(c.Algorithms) == 0 {
		errs = append(errs, errors.New("algorithms must not be empty"))
	}
	for _, alg := range c.Algorithms {
		switch {
		case strings.EqualFold(alg, "none"), strings.HasPrefix(strings.ToUpper(alg), "HS"):
			errs = append(errs, fmt.Errorf("algorithm %q is not allowed: use an asymmetric algorithm", alg))
		case supportedAlgorithms[alg] == "":
			errs = append(errs, fmt.Errorf("algorithm %q is not supported: use ES256, EdDSA or RS256", alg))
		}
	}
	return errors.Join(errs...)
}

// allows reports whether alg is in the allowed list.
func (c Config) allows(alg string) bool {
	for _, a := range c.Algorithms {
		if a == alg {
			return true
		}
	}
	return false
}
