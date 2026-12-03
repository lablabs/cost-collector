package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
)

// KeySource returns the current public JWK set.
type KeySource interface {
	// Keys returns the current key set.
	Keys(ctx context.Context) (jwk.Set, error)
	// Refresh loads the key set again, if the source supports it.
	Refresh(ctx context.Context)
	// Ready reports whether the source has a key set.
	Ready() bool
}

// CheckPublicSet returns an error unless set is a non-empty set of public asymmetric keys, each with a kid.
func CheckPublicSet(set jwk.Set) error {
	if set == nil || set.Len() == 0 {
		return errors.New("JWK set is empty")
	}
	for i := range set.Len() {
		key, _ := set.Key(i)
		kid, _ := key.KeyID()
		if key.KeyType() == jwa.OctetSeq() {
			return fmt.Errorf("JWK set key %d (kid %q): symmetric keys (kty oct) are not allowed", i, kid)
		}
		private, err := jwk.IsPrivateKey(key)
		if err != nil {
			return fmt.Errorf("JWK set key %d (kid %q): %w", i, kid, err)
		}
		if private {
			return fmt.Errorf("JWK set key %d (kid %q): private keys are not allowed", i, kid)
		}
		if kid == "" {
			return fmt.Errorf("JWK set key %d: kid is missing", i)
		}
		if use, ok := key.KeyUsage(); ok && use != jwk.ForSignature.String() {
			return fmt.Errorf("JWK set key %d (kid %q): use %q is not allowed: use sig", i, kid, use)
		}
		if ops, ok := key.KeyOps(); ok && len(ops) > 0 && !slices.Contains(ops, jwk.KeyOpVerify) {
			return fmt.Errorf("JWK set key %d (kid %q): key_ops has no verify", i, kid)
		}
	}
	return nil
}
