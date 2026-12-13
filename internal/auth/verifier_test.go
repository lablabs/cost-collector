package auth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"

	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/auth/authtest"
	"github.com/lablabs/cost-collector/internal/identity"
)

// logBuffer collects log lines in a form that is safe for concurrent use.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.b.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{})
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newVerifier(t *testing.T, set jwk.Set, mutate func(*auth.Config), log logr.Logger) identity.Verifier {
	t.Helper()
	cfg := auth.DefaultConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	src, err := auth.NewStaticSource(set)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewJWTVerifier(cfg, src, log)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// signRaw signs claims with a raw key and puts hdr into the protected header.
func signRaw(t *testing.T, alg jwa.SignatureAlgorithm, key any, hdr, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	h := jws.NewHeaders()
	for k, v := range hdr {
		if err := h.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	out, err := jws.Sign(payload, jws.WithKey(alg, key, jws.WithProtectedHeaders(h)))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// unsignedToken returns a compact token with the given header and an empty signature.
func unsignedToken(t *testing.T, hdr, claims map[string]any) string {
	t.Helper()
	h, err := json.Marshal(hdr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c) + "."
}

func agentClaims(exp time.Time) map[string]any {
	return map[string]any{
		"tenant_id": "acme",
		"role":      "cost-agent",
		"exp":       exp.Unix(),
		"iat":       time.Now().Unix(),
	}
}

func with(claims map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range claims {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func without(claims map[string]any, keys ...string) map[string]any {
	out := with(claims)
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

func TestVerifyAcceptsAgentToken(t *testing.T) {
	for _, alg := range []string{"ES256", "EdDSA", "RS256"} {
		t.Run(alg, func(t *testing.T) {
			iss := authtest.NewIssuer(t, alg)
			exp := time.Now().Add(time.Hour).Truncate(time.Second)
			tok := iss.Token(t, with(agentClaims(exp), "sub", "agent-1", "jti", "id-1"))
			p, err := iss.Verifier(t).Verify(context.Background(), tok)
			if err != nil {
				t.Fatal(err)
			}
			want := identity.Principal{TenantID: "acme", Subject: "agent-1", TokenID: "id-1", KeyID: iss.KeyID, ExpiresAt: exp}
			if p.TenantID != want.TenantID || p.Subject != want.Subject || p.TokenID != want.TokenID ||
				p.KeyID != want.KeyID || !p.ExpiresAt.Equal(want.ExpiresAt) {
				t.Fatalf("principal = %+v, want %+v", p, want)
			}
		})
	}
}

func TestVerifyAcceptsAgentTokenHelper(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	p, err := iss.Verifier(t).Verify(context.Background(), iss.AgentToken(t, "acme", exp))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "acme" || !p.ExpiresAt.Equal(exp) || p.TokenID == "" {
		t.Fatalf("principal = %+v", p)
	}
}

func TestVerifyAcceptsVariants(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	base := agentClaims(time.Now().Add(time.Hour))
	cases := []struct {
		name   string
		mutate func(*auth.Config)
		claims map[string]any
	}{
		{"role array", nil, with(base, "role", []string{"x", "cost-agent"})},
		{"custom claim names", func(c *auth.Config) { c.TenantClaim, c.RoleClaim = "org", "roles" },
			with(without(base, "tenant_id", "role"), "org", "acme", "roles", []string{"cost-agent"})},
		{"issuer", func(c *auth.Config) { c.Issuer = "https://other-issuer" }, with(base, "iss", "https://other-issuer")},
		{"audience string", func(c *auth.Config) { c.Audience = "cost" }, with(base, "aud", "cost")},
		{"audience array", func(c *auth.Config) { c.Audience = "cost" }, with(base, "aud", []string{"other", "cost"})},
		{"exp within skew", nil, with(base, "exp", time.Now().Add(-30*time.Second).Unix())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newVerifier(t, iss.Public, tc.mutate, logr.Discard())
			p, err := v.Verify(context.Background(), iss.Token(t, tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if p.TenantID != "acme" {
				t.Fatalf("tenant = %q", p.TenantID)
			}
		})
	}
}

func TestVerifyRejects(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	exp := time.Now().Add(time.Hour)
	base := with(agentClaims(exp), "sub", authtest.SubjectEmail)

	// The other issuer has a different key with the same kid.
	other := authtest.NewIssuer(t, "ES256")
	otherKey, _ := other.Private.Key(0)
	if err := otherKey.Set(jwk.KeyIDKey, iss.KeyID); err != nil {
		t.Fatal(err)
	}
	badSig, err := auth.Sign(otherKey, base)
	if err != nil {
		t.Fatal(err)
	}

	// The public key bytes used as an HMAC secret.
	pubKey, _ := iss.Public.Key(0)
	var rawPub ecdsa.PublicKey
	if err := jwk.Export(pubKey, &rawPub); err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&rawPub)
	if err != nil {
		t.Fatal(err)
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		reason string // part of the logged reason, with the quotes escaped as in the log
		set    jwk.Set
		mutate func(*auth.Config)
		token  string
	}{
		{name: "bad signature", reason: "signature verification failed", token: badSig},
		{name: "unknown kid", reason: "no key with this kid", token: signRaw(t, jwa.ES256(), ecKey, map[string]any{"kid": "nope"}, base)},
		{name: "no kid", reason: "kid header is missing", token: signRaw(t, jwa.ES256(), ecKey, nil, base)},
		{name: "alg none", reason: `none\" is not allowed`, token: unsignedToken(t, map[string]any{"alg": "none", "kid": iss.KeyID}, base)},
		{name: "HS256 with public key", reason: `HS256\" is not allowed`, token: signRaw(t, jwa.HS256(), pubDER, map[string]any{"kid": iss.KeyID}, base)},
		{name: "alg not allowed", reason: `ES256\" is not allowed`, mutate: func(c *auth.Config) { c.Algorithms = []string{"RS256"} }, token: iss.Token(t, base)},
		{name: "key alg ES256, header RS256", reason: "does not match key alg", token: signRaw(t, jwa.RS256(), rsaKey, map[string]any{"kid": iss.KeyID}, base)},
		{name: "key without alg, ES256 header on RSA key", reason: "key type does not fit", set: rsaSetWithoutAlg(t, rsaKey, "r1"),
			token: signRaw(t, jwa.ES256(), ecKey, map[string]any{"kid": "r1"}, base)},
		{name: "missing exp", reason: "exp claim is missing", token: iss.Token(t, without(base, "exp"))},
		{name: "expired", reason: "token is expired", token: iss.Token(t, with(base, "exp", time.Now().Add(-2*time.Minute).Unix()))},
		{name: "not yet valid", reason: "token is not yet valid", token: iss.Token(t, with(base, "nbf", time.Now().Add(2*time.Minute).Unix()))},
		{name: "wrong iss", reason: "does not have the expected value", mutate: func(c *auth.Config) { c.Issuer = "https://other-issuer" }, token: iss.Token(t, with(base, "iss", "https://evil"))},
		{name: "wrong aud", reason: `aud\" not satisfied`, mutate: func(c *auth.Config) { c.Audience = "cost" }, token: iss.Token(t, with(base, "aud", "other"))},
		{name: "missing tenant", reason: "is missing", token: iss.Token(t, without(base, "tenant_id"))},
		{name: "tenant number", reason: "is not a string", token: iss.Token(t, with(base, "tenant_id", 42))},
		{name: "tenant empty", reason: "must not be empty", token: iss.Token(t, with(base, "tenant_id", ""))},
		{name: "tenant with dot", reason: "must not contain", token: iss.Token(t, with(base, "tenant_id", "a.b"))},
		{name: "tenant with wildcard", reason: "must not contain", token: iss.Token(t, with(base, "tenant_id", "a>b"))},
		{name: "missing role", reason: "is missing", token: iss.Token(t, without(base, "role"))},
		{name: "wrong role", reason: "does not contain", token: iss.Token(t, with(base, "role", "admin"))},
		{name: "role number", reason: "is not a string or an array of strings", token: iss.Token(t, with(base, "role", 7))},
		{name: "role number array", reason: "is not a string or an array of strings", token: iss.Token(t, with(base, "role", []int{1, 2}))},
		{name: "garbage", reason: "malformed token", token: "not-a-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := tc.set
			if set == nil {
				set = iss.Public
			}
			var logs logBuffer
			v := newVerifier(t, set, tc.mutate, logs.logger())
			_, err := v.Verify(context.Background(), tc.token)
			if err == nil {
				t.Fatal("expected an error")
			}
			if strings.Contains(err.Error(), tc.token) {
				t.Fatalf("error contains the token: %v", err)
			}
			if !strings.Contains(logs.String(), "token rejected") || !strings.Contains(logs.String(), tc.reason) {
				t.Fatalf("log %q does not have the reason %q", logs.String(), tc.reason)
			}
			if strings.Contains(logs.String(), tc.token) {
				t.Fatalf("log contains the token: %q", logs.String())
			}
			if strings.Contains(logs.String(), `"sub"`) || strings.Contains(logs.String(), authtest.SubjectEmail) {
				t.Fatalf("log contains the token subject: %q", logs.String())
			}
		})
	}
}

func rsaSetWithoutAlg(t *testing.T, key *rsa.PrivateKey, kid string) jwk.Set {
	t.Helper()
	k, err := jwk.Import(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Set(jwk.KeyIDKey, kid); err != nil {
		t.Fatal(err)
	}
	set := jwk.NewSet()
	if err := set.AddKey(k); err != nil {
		t.Fatal(err)
	}
	return set
}

// countingSource is a static key source that counts calls to Refresh.
type countingSource struct {
	auth.KeySource
	refreshes int
}

func (c *countingSource) Refresh(ctx context.Context) {
	c.refreshes++
	c.KeySource.Refresh(ctx)
}

func TestVerifyRefreshesOnceOnUnknownKid(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	static, err := auth.NewStaticSource(iss.Public)
	if err != nil {
		t.Fatal(err)
	}
	src := &countingSource{KeySource: static}
	v, err := auth.NewJWTVerifier(auth.DefaultConfig(), src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	other := authtest.NewIssuer(t, "ES256")
	if _, err := v.Verify(context.Background(), other.AgentToken(t, "acme", time.Now().Add(time.Hour))); err == nil {
		t.Fatal("expected an error")
	}
	if src.refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", src.refreshes)
	}
}

func TestNewJWTVerifierRejectsBadConfig(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	src, err := auth.NewStaticSource(iss.Public)
	if err != nil {
		t.Fatal(err)
	}
	cfg := auth.DefaultConfig()
	cfg.Algorithms = []string{"none"}
	if _, err := auth.NewJWTVerifier(cfg, src, logr.Discard()); err == nil {
		t.Fatal("expected an error")
	}
}

func TestConfigValidate(t *testing.T) {
	if err := auth.DefaultConfig().Validate(); err != nil {
		t.Fatalf("default config: %v", err)
	}
	cases := map[string]func(*auth.Config){
		"empty tenant claim": func(c *auth.Config) { c.TenantClaim = "" },
		"empty role claim":   func(c *auth.Config) { c.RoleClaim = "" },
		"empty role":         func(c *auth.Config) { c.RequiredRole = "" },
		"same claim names":   func(c *auth.Config) { c.RoleClaim = c.TenantClaim },
		"alg none":           func(c *auth.Config) { c.Algorithms = []string{"none"} },
		"alg HS256":          func(c *auth.Config) { c.Algorithms = []string{"HS256"} },
		"alg unknown":        func(c *auth.Config) { c.Algorithms = []string{"XX"} },
		"no algs":            func(c *auth.Config) { c.Algorithms = []string{} },
		"negative skew":      func(c *auth.Config) { c.ClockSkew = -time.Second },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := auth.DefaultConfig()
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func tenantPrincipal(t *testing.T, multi bool, claim any) (identity.Principal, error) {
	t.Helper()
	iss := authtest.NewIssuer(t, "ES256")
	v := newVerifier(t, iss.Public, func(c *auth.Config) { c.MultiTenant = multi }, logr.Discard())
	claims := with(agentClaims(time.Now().Add(time.Hour)), "tenant_id", claim)
	return v.Verify(context.Background(), iss.Token(t, claims))
}

func TestVerifyTenantString(t *testing.T) {
	for _, multi := range []bool{false, true} {
		p, err := tenantPrincipal(t, multi, "acme")
		if err != nil {
			t.Fatal(err)
		}
		if p.TenantID != "acme" || !reflect.DeepEqual(p.TenantIDs, []string{"acme"}) {
			t.Fatalf("multi=%v principal = %+v", multi, p)
		}
	}
}

func TestVerifyTenantArrayMulti(t *testing.T) {
	p, err := tenantPrincipal(t, true, []string{"acme", "globex", "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "" || !reflect.DeepEqual(p.TenantIDs, []string{"acme", "globex"}) {
		t.Fatalf("principal = %+v", p)
	}
	p, err = tenantPrincipal(t, true, []string{"acme"})
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "acme" || !reflect.DeepEqual(p.TenantIDs, []string{"acme"}) {
		t.Fatalf("principal = %+v", p)
	}
}

func TestVerifyTenantArrayRejectedSingle(t *testing.T) {
	if _, err := tenantPrincipal(t, false, []string{"acme"}); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyTenantArrayInvalid(t *testing.T) {
	for _, claim := range []any{[]any{}, []any{"acme", 1}, []string{"a.b"}, []string{""}} {
		if _, err := tenantPrincipal(t, true, claim); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("claim %v: err = %v, want ErrInvalidToken", claim, err)
		}
	}
}
