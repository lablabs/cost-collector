package costs

import (
	"context"
	"fmt"
	"regexp"
	"sync"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

type dialFunc func(ctx context.Context) (driver.Conn, error)

// Store computes and reads node costs in ClickHouse.
// The goose migrations of internal/collector/store create its tables; the store runs no DDL.
type Store struct {
	cfg  store.Config
	log  logr.Logger
	dial dialFunc

	mu   sync.Mutex
	conn driver.Conn
}

// New returns a store that connects at the first call. It uses the --clickhouse-* settings of the collector.
func New(cfg store.Config, log logr.Logger) *Store {
	s := &Store{cfg: cfg, log: log}
	s.dial = s.dialClickHouse
	return s
}

// Close closes the connection, if the store opened one.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return nil
	}
	err := s.conn.Close()
	s.conn = nil
	return err
}

// dialClickHouse makes the connection from the config with the shared client options of the store package.
func (s *Store) dialClickHouse(context.Context) (driver.Conn, error) {
	return store.Dial(s.cfg)
}

// ready connects and pings the server when this did not succeed before.
func (s *Store) ready(ctx context.Context) (driver.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		return s.conn, nil
	}
	if err := validateIdentifier(s.cfg.Database); err != nil {
		return nil, err
	}
	conn, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := conn.Ping(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ping ClickHouse at %s: %w", s.cfg.Host(), err)
	}
	s.conn = conn
	s.log.Info("ClickHouse cost store ready", "host", s.cfg.Host(), "database", s.cfg.Database)
	return conn, nil
}

var identifierRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// validateIdentifier rejects a name that is not safe to put into SQL text.
func validateIdentifier(name string) error {
	if !identifierRe.MatchString(name) {
		return fmt.Errorf("invalid ClickHouse database name %q: use only A-Z, a-z, 0-9 and _", name)
	}
	return nil
}
