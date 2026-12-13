// Package authtest gives tests a JWT issuer with a fresh key pair and a matching verifier.
package authtest

import (
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/identity"
)

// Issuer holds one signing key in a private set and its public key in a public set.
type Issuer struct {
	Private jwk.Set
	Public  jwk.Set
	KeyID   string
}

// NewIssuer returns an issuer with a new key for alg (ES256, EdDSA or RS256).
func NewIssuer(t testing.TB, alg string) *Issuer {
	t.Helper()
	kid := "test-" + alg + "-" + randomID(t)
	key, err := auth.GenerateKey(alg, kid)
	if err != nil {
		t.Fatal(err)
	}
	private := jwk.NewSet()
	if err := private.AddKey(key); err != nil {
		t.Fatal(err)
	}
	public, err := auth.PublicSet(private)
	if err != nil {
		t.Fatal(err)
	}
	return &Issuer{Private: private, Public: public, KeyID: kid}
}

// Verifier returns a verifier with auth.DefaultConfig and a static source of the public set.
func (i *Issuer) Verifier(t testing.TB) identity.Verifier {
	t.Helper()
	src, err := auth.NewStaticSource(i.Public)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewJWTVerifier(auth.DefaultConfig(), src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Token signs claims as they are with the key KeyID.
func (i *Issuer) Token(t testing.TB, claims map[string]any) string {
	t.Helper()
	key, ok := i.Private.LookupKeyID(i.KeyID)
	if !ok {
		t.Fatalf("issuer has no key %q", i.KeyID)
	}
	tok, err := auth.Sign(key, claims)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// AgentToken returns a token for tenant with the role cost-agent, the expiry exp, iat and a random jti.
func (i *Issuer) AgentToken(t testing.TB, tenant string, exp time.Time) string {
	t.Helper()
	return i.Token(t, map[string]any{
		"tenant_id": tenant,
		"role":      "cost-agent",
		"sub":       SubjectEmail,
		"exp":       exp.Unix(),
		"iat":       time.Now().Unix(),
		"jti":       randomID(t),
	})
}

// SubjectEmail is the sub claim of AgentToken. It is personal data, so tests check that no log contains it.
const SubjectEmail = "agent.owner@example.com"

// randomID returns 16 random hex characters.
func randomID(t testing.TB) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}
