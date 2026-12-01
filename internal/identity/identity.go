// Package identity holds the tenant and cluster identity shared by the collector and the agent.
package identity

import (
	"context"
	"fmt"
	"strings"
	"unicode"
)

// Identity names the tenant and the cluster that sent a request.
type Identity struct {
	TenantID    string
	ClusterID   string
	ClusterName string
}

type ctxKey struct{}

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

// Verifier checks a bearer token and returns the tenant ID it names.
type Verifier interface {
	Verify(ctx context.Context, token string) (tenantID string, err error)
}
