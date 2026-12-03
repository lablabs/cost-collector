package identity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/go-logr/logr"
)

// DevWarning is the log message that warns about unverified token signatures.
const DevWarning = "token signatures are not verified. Use this only for development, not for production."

type devVerifier struct {
	log logr.Logger
	now func() time.Time
}

// NewDevVerifier returns a Verifier that reads the tenant from the token and does not check the signature.
// It logs DevWarning at start through log.Error, so a log level of warn or error does not hide it.
func NewDevVerifier(log logr.Logger) Verifier {
	log.Error(nil, DevWarning, "severity", "warning")
	return &devVerifier{log: log, now: time.Now}
}

// Verify returns the principal of token and logs DevWarning.
// The principal has the tenant ID and, when the token has one, the exp claim.
// It rejects a token with an exp claim that is malformed or not after the current time.
func (v *devVerifier) Verify(_ context.Context, token string) (Principal, error) {
	tenant, err := TenantFromToken(token)
	if err != nil {
		return Principal{}, err
	}
	claims, err := payload(token)
	if err != nil {
		return Principal{}, err
	}
	exp, present, err := expiry(claims)
	if err != nil {
		return Principal{}, err
	}
	if present && !v.now().Before(exp) {
		return Principal{}, fmt.Errorf("token expired at %s", exp.UTC().Format(time.RFC3339))
	}
	v.log.Info(DevWarning, "severity", "warning", "tenantID", tenant)
	p := Principal{TenantID: tenant}
	if present {
		p.ExpiresAt = exp
	}
	return p, nil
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
	exp, present, err := expiry(claims)
	if err != nil || !present {
		return time.Time{}, false
	}
	return exp, true
}

// expiry returns the exp claim. present is false when the claim is missing.
// It returns an error when exp is not a number or is out of the int64 range of Unix seconds.
func expiry(claims map[string]any) (exp time.Time, present bool, err error) {
	raw, ok := claims["exp"]
	if !ok {
		return time.Time{}, false, nil
	}
	f, ok := raw.(float64)
	// float64(math.MaxInt64) rounds up to 2^63, so ">=" excludes it.
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < math.MinInt64 || f >= math.MaxInt64 {
		return time.Time{}, true, errors.New("token claim exp must be a number of Unix seconds")
	}
	return time.Unix(int64(f), 0), true, nil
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
