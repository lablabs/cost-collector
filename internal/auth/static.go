package auth

import (
	"context"

	"github.com/lestrrat-go/jwx/v3/jwk"
)

type staticSource struct {
	set jwk.Set
}

// NewStaticSource returns a KeySource that always returns set.
func NewStaticSource(set jwk.Set) (KeySource, error) {
	if err := CheckPublicSet(set); err != nil {
		return nil, err
	}
	return staticSource{set: set}, nil
}

// Keys returns the fixed key set.
func (s staticSource) Keys(context.Context) (jwk.Set, error) { return s.set, nil }

// Refresh does nothing, because the key set is fixed.
func (staticSource) Refresh(context.Context) {}

// Ready always reports true.
func (staticSource) Ready() bool { return true }
