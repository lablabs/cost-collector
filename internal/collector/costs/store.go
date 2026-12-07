package costs

import (
	"context"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

// Store computes and reads node costs in ClickHouse.
// The goose migrations of internal/collector/store create its tables; the store runs no DDL.
type Store struct {
	cfg  store.Config
	lazy *store.LazyConn
}

// New returns a store that connects at the first call. It uses the --clickhouse-* settings of the collector.
func New(cfg store.Config, log logr.Logger) *Store {
	return &Store{cfg: cfg, lazy: store.NewLazyConn(cfg, log, "ClickHouse cost store ready")}
}

// Close closes the connection, if the store opened one.
func (s *Store) Close() error { return s.lazy.Close() }

// ready returns the connection; it connects at the first call.
func (s *Store) ready(ctx context.Context) (driver.Conn, error) { return s.lazy.Ready(ctx) }
