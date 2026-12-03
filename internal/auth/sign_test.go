package auth_test

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/lablabs/cost-collector/internal/auth"
)

func TestGenerateKeySignRoundTrip(t *testing.T) {
	for _, alg := range []string{"ES256", "EdDSA", "RS256"} {
		t.Run(alg, func(t *testing.T) {
			key, err := auth.GenerateKey(alg, "k-"+alg)
			if err != nil {
				t.Fatal(err)
			}
			if a, ok := key.Algorithm(); !ok || a.String() != alg {
				t.Fatalf("alg = %v, %v", a, ok)
			}
			if kid, ok := key.KeyID(); !ok || kid != "k-"+alg {
				t.Fatalf("kid = %q, %v", kid, ok)
			}
			if use, ok := key.KeyUsage(); !ok || use != "sig" {
				t.Fatalf("use = %q, %v", use, ok)
			}
			priv := jwk.NewSet()
			if err := priv.AddKey(key); err != nil {
				t.Fatal(err)
			}
			pub, err := auth.PublicSet(priv)
			if err != nil {
				t.Fatal(err)
			}
			tok, err := auth.Sign(key, agentClaims(time.Now().Add(time.Hour)))
			if err != nil {
				t.Fatal(err)
			}
			p, err := newVerifier(t, pub, nil, logr.Discard()).Verify(t.Context(), tok)
			if err != nil {
				t.Fatal(err)
			}
			if p.TenantID != "acme" || p.KeyID != "k-"+alg {
				t.Fatalf("principal = %+v", p)
			}
		})
	}
}

func TestGenerateKeyRejects(t *testing.T) {
	if _, err := auth.GenerateKey("HS256", "k"); err == nil {
		t.Fatal("HS256: expected an error")
	}
	if _, err := auth.GenerateKey("ES256", ""); err == nil {
		t.Fatal("empty kid: expected an error")
	}
}
