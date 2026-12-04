package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/lablabs/cost-collector/internal/auth"
)

// readSet reads a JWK set file and fails the test on error.
func readSet(t *testing.T, path string) jwk.Set {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	set, err := jwk.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// kids returns the key IDs of set in order.
func kids(t *testing.T, set jwk.Set) []string {
	t.Helper()
	var out []string
	for i := 0; i < set.Len(); i++ {
		k, _ := set.Key(i)
		kid, _ := k.KeyID()
		out = append(out, kid)
	}
	return out
}

// generate runs jwks generate in dir and returns the private and public paths.
func generate(t *testing.T, dir string, extra ...string) (string, string) {
	t.Helper()
	priv, pub := filepath.Join(dir, "p.json"), filepath.Join(dir, "q.json")
	args := append([]string{"jwks", "generate", "--private-out", priv, "--public-out", pub}, extra...)
	if _, err := execute(context.Background(), t, args...); err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

func TestJWKSGenerateWritesFiles(t *testing.T) {
	for _, alg := range []string{"ES256", "EdDSA", "RS256"} {
		t.Run(alg, func(t *testing.T) {
			priv, pub := generate(t, t.TempDir(), "--alg", alg, "--kid", "k1")
			st, err := os.Stat(priv)
			if err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("private file: %v, %v", st, err)
			}
			if st, err := os.Stat(pub); err != nil || st.Mode().Perm() != 0o644 {
				t.Fatalf("public file: %v, %v", st, err)
			}
			ps, qs := readSet(t, priv), readSet(t, pub)
			k, _ := ps.Key(0)
			if isPriv, _ := jwk.IsPrivateKey(k); !isPriv {
				t.Error("private file has no private key")
			}
			q, _ := qs.Key(0)
			if isPriv, _ := jwk.IsPrivateKey(q); isPriv {
				t.Error("public file has a private key")
			}
			if got := kids(t, qs); len(got) != 1 || got[0] != "k1" {
				t.Errorf("public kids = %v", got)
			}
			if err := auth.CheckPublicSet(qs); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestJWKSGenerateRandomKid(t *testing.T) {
	priv, _ := generate(t, t.TempDir())
	got := kids(t, readSet(t, priv))
	if len(got) != 1 || len(got[0]) != 16 {
		t.Fatalf("kids = %v, want one 16 char kid", got)
	}
}

func TestJWKSGenerateAppend(t *testing.T) {
	dir := t.TempDir()
	priv, pub := generate(t, dir, "--kid", "first")
	if err := os.Chmod(priv, 0o644); err != nil {
		t.Fatal(err)
	}
	generate(t, dir, "--kid", "second", "--append")
	for _, p := range []string{priv, pub} {
		got := kids(t, readSet(t, p))
		if len(got) != 2 || got[0] != "first" || got[1] != "second" {
			t.Errorf("%s kids = %v", p, got)
		}
	}
	if st, _ := os.Stat(priv); st.Mode().Perm() != 0o600 {
		t.Errorf("private mode after append = %v", st.Mode().Perm())
	}
}

func TestJWKSGenerateRejects(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "p"), filepath.Join(dir, "q")
	for _, args := range [][]string{
		{"jwks", "generate", "--private-out", priv, "--public-out", pub, "--alg", "HS256"},
		{"jwks", "generate", "--public-out", pub},
		{"jwks", "generate", "--private-out", priv},
	} {
		if _, err := execute(context.Background(), t, args...); err == nil {
			t.Errorf("%v: want error", args)
		}
	}
	generate(t, dir, "--kid", "dup")
	if _, err := execute(context.Background(), t, "jwks", "generate", "--private-out", filepath.Join(dir, "p.json"),
		"--public-out", filepath.Join(dir, "q.json"), "--kid", "dup", "--append"); err == nil {
		t.Error("duplicate kid with --append: want error")
	}
}

func TestJWKSGenerateHelp(t *testing.T) {
	out, err := execute(context.Background(), t, "jwks", "generate", "--help")
	if err != nil || !strings.Contains(out, "For development and tests only.") {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

// decodeSegment decodes the JWT segment with the index i.
func decodeSegment(t *testing.T, token string, i int) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[i])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decodeHeader returns the JSON header of token.
func decodeHeader(t *testing.T, token string) string { return string(decodeSegment(t, token, 0)) }

// decodePayload returns the claims of token.
func decodePayload(t *testing.T, token string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(decodeSegment(t, token, 1), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTokenSign(t *testing.T) {
	priv, _ := generate(t, t.TempDir(), "--kid", "k1")
	pubSet, err := auth.PublicSet(readSet(t, priv))
	if err != nil {
		t.Fatal(err)
	}
	src, err := auth.NewStaticSource(pubSet)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewJWTVerifier(auth.DefaultConfig(), src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	out, err := execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout = %q, want token and newline only", out)
	}
	p, err := v.Verify(context.Background(), strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "acme" || p.TokenID == "" || p.KeyID != "k1" {
		t.Errorf("principal = %+v", p)
	}
	if d := time.Until(p.ExpiresAt) - 8760*time.Hour; d > time.Minute || d < -time.Minute {
		t.Errorf("exp = %v, want about now+8760h", p.ExpiresAt)
	}

	out, err = execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme", "--role", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), strings.TrimSpace(out)); err == nil {
		t.Error("token with role admin: want rejection")
	}
}

func TestTokenSignClaims(t *testing.T) {
	priv, _ := generate(t, t.TempDir(), "--kid", "k1", "--alg", "EdDSA")
	pubSet, _ := auth.PublicSet(readSet(t, priv))
	src, _ := auth.NewStaticSource(pubSet)
	cfg := auth.DefaultConfig()
	cfg.TenantClaim, cfg.RoleClaim, cfg.Issuer, cfg.Audience = "org", "r", "i", "a"
	v, err := auth.NewJWTVerifier(cfg, src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	out, err := execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme",
		"--tenant-claim", "org", "--role-claim", "r", "--issuer", "i", "--audience", "a", "--subject", "s",
		"--claim", "team=x", "--claim", "k=v=w", "--ttl", "1h")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(out)
	p, err := v.Verify(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "s" || p.TenantID != "acme" {
		t.Errorf("principal = %+v", p)
	}
	payload := decodePayload(t, token)
	if payload["team"] != "x" || payload["k"] != "v=w" {
		t.Errorf("claims = %v", payload)
	}
}

func TestTokenSignKid(t *testing.T) {
	dir := t.TempDir()
	priv, _ := generate(t, dir, "--kid", "a")
	generate(t, dir, "--kid", "b", "--append")
	out, err := execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme", "--kid", "b")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(decodeHeader(t, strings.TrimSpace(out)), `"kid":"b"`) {
		t.Errorf("header = %s", decodeHeader(t, strings.TrimSpace(out)))
	}
	out, err = execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme")
	if err != nil || !strings.Contains(decodeHeader(t, strings.TrimSpace(out)), `"kid":"a"`) {
		t.Errorf("default kid is not the first key: %v", err)
	}
}

func TestTokenSignRejects(t *testing.T) {
	priv, _ := generate(t, t.TempDir(), "--kid", "k1")
	base := []string{"token", "sign", "--jwks", priv}
	for name, extra := range map[string][]string{
		"bad tenant":       {"--tenant-id", "a.b"},
		"missing tenant":   {},
		"zero ttl":         {"--tenant-id", "acme", "--ttl", "0"},
		"unknown kid":      {"--tenant-id", "acme", "--kid", "unknown"},
		"claim no value":   {"--tenant-id", "acme", "--claim", "novalue"},
		"claim empty key":  {"--tenant-id", "acme", "--claim", "=v"},
		"empty tenant clm": {"--tenant-id", "acme", "--tenant-claim", ""},
		"same claim names": {"--tenant-id", "acme", "--tenant-claim", "x", "--role-claim", "x"},
	} {
		if _, err := execute(context.Background(), t, append(append([]string{}, base...), extra...)...); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := execute(context.Background(), t, "token", "sign", "--tenant-id", "acme"); err == nil {
		t.Error("missing --jwks: want error")
	}
}

func TestTokenSignHelp(t *testing.T) {
	out, err := execute(context.Background(), t, "token", "sign", "--help")
	if err != nil || !strings.Contains(out, "For development and tests only.") {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

func TestWriteSetFileReplacesWiderMode(t *testing.T) {
	dir := t.TempDir()
	priv := filepath.Join(dir, "priv.json")
	if err := os.WriteFile(priv, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeSetFile(priv, jwk.NewSet(), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(priv); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
}

func TestTokenSignOneTenantIsString(t *testing.T) {
	priv, _ := generate(t, t.TempDir(), "--kid", "k1")
	out, err := execute(context.Background(), t, "token", "sign", "--jwks", priv, "--tenant-id", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if got := decodePayload(t, strings.TrimSpace(out))["tenant_id"]; got != "acme" {
		t.Errorf("tenant_id = %#v, want the string acme", got)
	}
}

func TestTokenSignManyTenantsIsArray(t *testing.T) {
	priv, _ := generate(t, t.TempDir(), "--kid", "k1")
	out, err := execute(context.Background(), t, "token", "sign", "--jwks", priv,
		"--tenant-id", "acme", "--tenant-id", "globex")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decodePayload(t, strings.TrimSpace(out))["tenant_id"].([]any)
	if !ok || len(got) != 2 || got[0] != "acme" || got[1] != "globex" {
		t.Errorf("tenant_id = %#v, want [acme globex]", got)
	}
}

func TestTokenSignValidateTenants(t *testing.T) {
	o := &TokenSignOptions{JWKS: "x", Role: "r", TTL: time.Hour, TenantClaim: "t", RoleClaim: "r2"}
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "--tenant-id is required") {
		t.Errorf("no tenants: err = %v", err)
	}
	o.TenantIDs = []string{"acme", "a.b"}
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "invalid --tenant-id") {
		t.Errorf("bad tenant: err = %v", err)
	}
}
