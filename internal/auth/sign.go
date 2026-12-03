package auth

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"
)

// rsaKeyBits is the size of the RSA keys that GenerateKey makes.
const rsaKeyBits = 2048

// GenerateKey returns a new private key with the kid, the alg and use=sig.
// The alg must be ES256, EdDSA or RS256.
func GenerateKey(alg, kid string) (jwk.Key, error) {
	if kid == "" {
		return nil, errors.New("kid must not be empty")
	}
	var raw any
	var err error
	switch alg {
	case "ES256":
		raw, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "EdDSA":
		_, raw, err = ed25519.GenerateKey(rand.Reader)
	case "RS256":
		raw, err = rsa.GenerateKey(rand.Reader, rsaKeyBits)
	default:
		return nil, fmt.Errorf("algorithm %q is not supported: use ES256, EdDSA or RS256", alg)
	}
	if err != nil {
		return nil, fmt.Errorf("generate %s key: %w", alg, err)
	}
	key, err := jwk.Import(raw)
	if err != nil {
		return nil, fmt.Errorf("import %s key: %w", alg, err)
	}
	sigAlg, _ := jwa.LookupSignatureAlgorithm(alg)
	for name, value := range map[string]any{jwk.KeyIDKey: kid, jwk.AlgorithmKey: sigAlg, jwk.KeyUsageKey: jwk.ForSignature} {
		if err := key.Set(name, value); err != nil {
			return nil, fmt.Errorf("set %s: %w", name, err)
		}
	}
	return key, nil
}

// PublicSet returns a set with the public keys of the private keys in set.
func PublicSet(set jwk.Set) (jwk.Set, error) {
	return jwk.PublicSetOf(set)
}

// Sign signs claims with key, uses the alg of the key and puts the kid of the key in the header.
func Sign(key jwk.Key, claims map[string]any) (string, error) {
	kalg, ok := key.Algorithm()
	if !ok {
		return "", errors.New("key has no alg")
	}
	alg, ok := jwa.LookupSignatureAlgorithm(kalg.String())
	if !ok {
		return "", fmt.Errorf("key alg %q is not a signature algorithm", kalg.String())
	}
	kid, ok := key.KeyID()
	if !ok || kid == "" {
		return "", errors.New("key has no kid")
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("encode claims: %w", err)
	}
	hdr := jws.NewHeaders()
	if err := hdr.Set(jws.KeyIDKey, kid); err != nil {
		return "", fmt.Errorf("set kid: %w", err)
	}
	if err := hdr.Set(jws.TypeKey, "JWT"); err != nil {
		return "", fmt.Errorf("set typ: %w", err)
	}
	out, err := jws.Sign(payload, jws.WithKey(alg, key, jws.WithProtectedHeaders(hdr)))
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return string(out), nil
}
