package auth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"

	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/lablabs/cost-collector/internal/auth"
)

func setOf(t *testing.T, keys ...jwk.Key) jwk.Set {
	t.Helper()
	set := jwk.NewSet()
	for _, k := range keys {
		if err := set.AddKey(k); err != nil {
			t.Fatal(err)
		}
	}
	return set
}

func TestCheckPublicSet(t *testing.T) {
	private, err := auth.GenerateKey("ES256", "p1")
	if err != nil {
		t.Fatal(err)
	}
	public, err := private.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	oct, err := jwk.Import([]byte("secret-secret-secret-secret-1234"))
	if err != nil {
		t.Fatal(err)
	}
	if err := oct.Set(jwk.KeyIDKey, "o1"); err != nil {
		t.Fatal(err)
	}
	raw, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	noKid, err := jwk.Import(&raw.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	withAttr := func(name string, value any) jwk.Key {
		k, err := public.Clone()
		if err != nil {
			t.Fatal(err)
		}
		if err := k.Set(name, value); err != nil {
			t.Fatal(err)
		}
		return k
	}
	encKey := withAttr(jwk.KeyUsageKey, "enc")
	signOnly := withAttr(jwk.KeyOpsKey, jwk.KeyOperationList{jwk.KeyOpSign})
	verifyOps := withAttr(jwk.KeyOpsKey, jwk.KeyOperationList{jwk.KeyOpVerify})
	if err := auth.CheckPublicSet(setOf(t, verifyOps)); err != nil {
		t.Fatalf("key_ops with verify: %v", err)
	}

	if err := auth.CheckPublicSet(setOf(t, public)); err != nil {
		t.Fatalf("public set: %v", err)
	}
	cases := map[string]jwk.Set{
		"private key":   setOf(t, private),
		"oct key":       setOf(t, oct),
		"no kid":        setOf(t, noKid),
		"empty set":     jwk.NewSet(),
		"use enc":       setOf(t, encKey),
		"ops no verify": setOf(t, signOnly),
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			err := auth.CheckPublicSet(set)
			if err == nil {
				t.Fatal("expected an error")
			}
			_, srcErr := auth.NewStaticSource(set)
			if srcErr == nil || srcErr.Error() != err.Error() {
				t.Fatalf("NewStaticSource error = %v, want %v", srcErr, err)
			}
		})
	}
}

func TestStaticSource(t *testing.T) {
	private, err := auth.GenerateKey("EdDSA", "e1")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := auth.PublicSet(setOf(t, private))
	if err != nil {
		t.Fatal(err)
	}
	src, err := auth.NewStaticSource(pub)
	if err != nil {
		t.Fatal(err)
	}
	if !src.Ready() {
		t.Fatal("static source is not ready")
	}
	src.Refresh(t.Context())
	got, err := src.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.LookupKeyID("e1"); !ok {
		t.Fatal("key e1 not found")
	}
}
