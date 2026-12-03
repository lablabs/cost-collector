package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwk"
)

// Default limits of a reloading key source.
const (
	DefaultRefreshInterval    = 15 * time.Minute
	DefaultMinRefreshInterval = time.Minute
	DefaultHTTPTimeout        = 10 * time.Second
	DefaultMaxBytes           = 1 << 20
)

// SourceOptions holds the timing and size limits of a reloading key source.
// A zero field gets its default value.
type SourceOptions struct {
	// RefreshInterval is the time between two scheduled loads. The default is 15m.
	RefreshInterval time.Duration
	// MinRefreshInterval is the minimum age of the last load before Refresh loads again. The default is 1m.
	MinRefreshInterval time.Duration
	// HTTPTimeout is the timeout of one fetch. It applies to the URL source only. The default is 10s.
	HTTPTimeout time.Duration
	// MaxBytes is the size limit of the JWK set. The default is 1 MiB.
	MaxBytes int64
	// Now returns the current time. Nil means time.Now. Tests set it.
	Now func() time.Time
}

// withDefaults returns a copy of o with the default value in each zero field.
func (o SourceOptions) withDefaults() SourceOptions {
	if o.RefreshInterval <= 0 {
		o.RefreshInterval = DefaultRefreshInterval
	}
	if o.MinRefreshInterval <= 0 {
		o.MinRefreshInterval = DefaultMinRefreshInterval
	}
	if o.HTTPTimeout <= 0 {
		o.HTTPTimeout = DefaultHTTPTimeout
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// loadFunc returns the raw JWK set.
type loadFunc func(ctx context.Context) ([]byte, error)

// flight is one running load. Callers wait on done and then read err.
type flight struct {
	done chan struct{}
	err  error
}

// ReloadingSource is a KeySource that loads a JWK set again on an interval.
// It keeps the last good set when a load fails.
type ReloadingSource struct {
	name string
	load loadFunc
	opts SourceOptions
	log  logr.Logger

	mu       sync.Mutex
	base     context.Context
	set      jwk.Set
	lastLoad time.Time
	running  *flight
}

// newReloadingSource returns a source that gets the raw set from load. The name identifies the source in errors and logs.
func newReloadingSource(name string, load loadFunc, opts SourceOptions, log logr.Logger) *ReloadingSource {
	return &ReloadingSource{name: name, load: load, opts: opts.withDefaults(), log: log}
}

// Start loads the set for the first time and returns the error of that load.
// It then starts a reload loop that runs until ctx is done, also when the first load failed.
// Each later load is bound to ctx, so the end of ctx also stops a running load.
func (s *ReloadingSource) Start(ctx context.Context) error {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	err := s.reload(ctx, true)
	go s.loop(ctx)
	return err
}

// Keys returns the last good set. It returns an error when no set was ever loaded.
func (s *ReloadingSource) Keys(context.Context) (jwk.Set, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.set == nil {
		return nil, fmt.Errorf("no JWK set loaded from %s", s.name)
	}
	return s.set, nil
}

// Refresh loads the set again and waits until the load ends or ctx is done.
// It skips the load when the last load is younger than MinRefreshInterval.
// Concurrent callers share one load.
func (s *ReloadingSource) Refresh(ctx context.Context) {
	_ = s.reload(ctx, false)
}

// Ready reports whether a set was loaded at least once.
func (s *ReloadingSource) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set != nil
}

// loop reloads the set on each interval until ctx is done.
// While no set is loaded, it uses MinRefreshInterval, so that the source gets ready soon after an outage.
func (s *ReloadingSource) loop(ctx context.Context) {
	timer := time.NewTimer(s.nextDelay())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_ = s.reload(ctx, true)
			timer.Reset(s.nextDelay())
		}
	}
}

// nextDelay returns the time until the next scheduled load.
func (s *ReloadingSource) nextDelay() time.Duration {
	if s.Ready() {
		return s.opts.RefreshInterval
	}
	return min(s.opts.MinRefreshInterval, s.opts.RefreshInterval)
}

// reload joins the running load or starts a new one, and waits until the load ends or ctx is done.
// Without force, it skips the load when the last load is younger than MinRefreshInterval.
// The load does not stop when ctx is done, because other callers can wait for it.
// The load stops when the Start context is done. Before Start, the load has no such bound.
func (s *ReloadingSource) reload(ctx context.Context, force bool) error {
	s.mu.Lock()
	f := s.running
	if f == nil {
		if !force && !s.lastLoad.IsZero() && s.opts.Now().Sub(s.lastLoad) < s.opts.MinRefreshInterval {
			s.mu.Unlock()
			return nil
		}
		f = &flight{done: make(chan struct{})}
		s.running = f
		base := s.base
		if base == nil {
			base = context.Background()
		}
		go s.run(base, f)
	}
	s.mu.Unlock()

	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run does one load, stores a good set, logs a failure and then releases the waiting callers.
// It does not log a failure that the end of ctx caused.
func (s *ReloadingSource) run(ctx context.Context, f *flight) {
	set, err := s.fetchSet(ctx)
	if err != nil {
		err = fmt.Errorf("load JWK set from %s: %w", s.name, err)
		if ctx.Err() == nil {
			s.log.Error(err, "JWK set load failed, the last good set stays in use", "source", s.name)
		}
	}
	s.mu.Lock()
	if err == nil {
		s.set = set
	}
	s.lastLoad = s.opts.Now()
	s.running = nil
	s.mu.Unlock()
	if err == nil {
		s.log.V(1).Info("JWK set loaded", "source", s.name, "keys", set.Len())
	}
	f.err = err
	close(f.done)
}

// fetchSet loads, parses and checks the set.
func (s *ReloadingSource) fetchSet(ctx context.Context) (jwk.Set, error) {
	raw, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	set, err := jwk.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if err := CheckPublicSet(set); err != nil {
		return nil, err
	}
	return set, nil
}

// errTooLarge is the error for a JWK set over the size limit.
var errTooLarge = errors.New("JWK set is larger than the size limit")

// readLimited reads r and fails when it has more than limit bytes.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w of %d bytes", errTooLarge, limit)
	}
	return b, nil
}
