package authz

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lablabs/cost-collector/internal/identity"
)

// secretFile reads the shared secret and reads it again when the file changes.
type secretFile struct {
	path string

	mu    sync.Mutex
	mtime time.Time
	size  int64
	value string
}

// read returns the current secret; it re-reads the file when its mtime or size changed.
func (s *secretFile) read() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fi, err := os.Stat(s.path) // follows symlinks, so a Secret volume update is seen
	if err != nil {
		return "", fmt.Errorf("%w: read authorizer token file: %w", identity.ErrUnavailable, err)
	}
	if s.value != "" && fi.ModTime().Equal(s.mtime) && fi.Size() == s.size {
		return s.value, nil
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return "", fmt.Errorf("%w: read authorizer token file: %w", identity.ErrUnavailable, err)
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", fmt.Errorf("%w: %w", identity.ErrUnavailable, errors.New("authorizer token file is empty"))
	}
	s.value, s.mtime, s.size = v, fi.ModTime(), fi.Size()
	return v, nil
}
