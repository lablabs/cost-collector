package controller

import (
	"sync"

	"k8s.io/apimachinery/pkg/types"
)

// store keeps the last known record of each object, safe for concurrent use.
type store[R any] struct {
	mu      sync.Mutex
	records map[types.NamespacedName]R
}

// newStore returns an empty store.
func newStore[R any]() *store[R] {
	return &store[R]{records: map[types.NamespacedName]R{}}
}

// get returns the record for key and whether it exists.
func (s *store[R]) get(key types.NamespacedName) (R, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[key]
	return r, ok
}

// set saves the record for key.
func (s *store[R]) set(key types.NamespacedName, r R) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[key] = r
}

// delete removes the record for key.
func (s *store[R]) delete(key types.NamespacedName) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, key)
}
