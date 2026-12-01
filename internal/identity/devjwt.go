package identity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
)

// DevWarning is the log message that warns about unverified token signatures.
const DevWarning = "token signatures are not verified. Use this only for development, not for production."

type devVerifier struct {
	log logr.Logger
}

// NewDevVerifier returns a Verifier that reads the tenant from the token and does not check the signature.
func NewDevVerifier(log logr.Logger) Verifier {
	log.Info(DevWarning, "severity", "warning")
	return &devVerifier{log: log}
}

// Verify returns the tenant ID in token and logs DevWarning.
func (v *devVerifier) Verify(_ context.Context, token string) (string, error) {
	tenant, err := TenantFromToken(token)
	if err != nil {
		return "", err
	}
	v.log.Info(DevWarning, "severity", "warning", "tenantID", tenant)
	return tenant, nil
}

// payload decodes the payload segment of an unsigned or signed JWT.
func payload(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("token must have 3 segments")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode token payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, fmt.Errorf("parse token payload: %w", err)
	}
	return claims, nil
}

// TenantFromToken returns the tenant_id claim of token without a signature check.
func TenantFromToken(token string) (string, error) {
	claims, err := payload(token)
	if err != nil {
		return "", err
	}
	tenant, ok := claims["tenant_id"].(string)
	if !ok {
		return "", errors.New("token claim tenant_id must be a string")
	}
	if err := ValidSubjectToken("tenant_id", tenant); err != nil {
		return "", err
	}
	return tenant, nil
}

// ExpiryFromToken returns the exp claim of token, or false if it is missing or malformed.
func ExpiryFromToken(token string) (time.Time, bool) {
	claims, err := payload(token)
	if err != nil {
		return time.Time{}, false
	}
	exp, ok := claims["exp"].(float64)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(exp), 0), true
}

// NewDevToken returns an unsigned JWT for tenantID; it omits exp when expiresAt is zero.
func NewDevToken(tenantID string, expiresAt time.Time) (string, error) {
	if err := ValidSubjectToken("tenant_id", tenantID); err != nil {
		return "", err
	}
	claims := map[string]any{"tenant_id": tenantID}
	if !expiresAt.IsZero() {
		claims["exp"] = expiresAt.Unix()
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	return header + "." + enc.EncodeToString(body) + ".", nil
}
