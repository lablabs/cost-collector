// Package identity holds the tenant and cluster identity shared by the collector and the agent.
package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Identity names the tenant and the cluster that sent a request.
type Identity struct {
	TenantID    string
	ClusterID   string
	ClusterName string
}

type ctxKey struct{}

// ErrUnavailable marks a Verify error where the verifier could not decide.
var ErrUnavailable = errors.New("auth service unavailable")

// ValidSubjectToken returns an error unless s is safe to use as one subject token.
func ValidSubjectToken(field, s string) error {
	if s == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	unsafe := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }
	if strings.ContainsAny(s, ".*>") || strings.IndexFunc(s, unsafe) >= 0 {
		return fmt.Errorf("%s %q must not contain '.', '*', '>', whitespace or control characters", field, s)
	}
	return nil
}

// WithIdentity returns a copy of ctx that carries id.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the identity stored in ctx, if any.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// Principal is the verified identity of a token.
type Principal struct {
	TenantID  string    // the tenant when TenantIDs has one entry, else empty
	TenantIDs []string  // all tenants of the token; the JWT verifier always fills it
	Subject   string    // sub, may be empty
	TokenID   string    // jti, may be empty
	KeyID     string    // kid of the verifying key
	ExpiresAt time.Time // exp of the verified token; never zero for a JWT
}

// Verifier checks a bearer token and returns its principal.
type Verifier interface {
	Verify(ctx context.Context, token string) (Principal, error)
}
