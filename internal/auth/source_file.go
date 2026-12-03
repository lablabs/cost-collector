package auth

import (
	"context"
	"os"

	"github.com/go-logr/logr"
)

// NewFileSource returns a source that reads the JWK set file at path.
// It opens the path again on each load, so a Kubernetes Secret or ConfigMap update is read.
func NewFileSource(path string, opts SourceOptions, log logr.Logger) *ReloadingSource {
	opts = opts.withDefaults()
	load := func(context.Context) ([]byte, error) {
		f, err := os.Open(path) //nolint:gosec // The operator sets the path with a flag.
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		return readLimited(f, opts.MaxBytes)
	}
	return newReloadingSource("file "+path, load, opts, log)
}
