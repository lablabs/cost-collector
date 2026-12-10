package authz

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/lablabs/cost-collector/internal/identity"
)

// secretFile reads the shared secret and reads it again when the file changes.
type secretFile struct {
	path string

	mu    sync.Mutex
	info  os.FileInfo // of the last read; nil before the first read
	value string
}

// read returns the current secret; it re-reads the file when its mtime, size or file identity changed.
func (s *secretFile) read() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fi, err := os.Stat(s.path) // follows symlinks, so a Secret volume update is seen
	if err != nil {
		return "", fmt.Errorf("%w: read authorizer token file: %w", identity.ErrUnavailable, err)
	}
	// os.SameFile catches a symlink swap to a new file with the same mtime and size.
	if s.value != "" && s.info != nil && os.SameFile(fi, s.info) && fi.ModTime().Equal(s.info.ModTime()) && fi.Size() == s.info.Size() {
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
	s.value, s.info = v, fi
	return v, nil
}
