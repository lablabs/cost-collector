// Package clickhouse implements pricing.PriceStore on ClickHouse.
package clickhouse

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/pricing"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

var _ pricing.PriceStore = (*Store)(nil)

type dialFunc func(ctx context.Context) (driver.Conn, error)

// Store keeps EC2 prices in ClickHouse.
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
	s.log.Info("ClickHouse store ready", "host", s.cfg.Host(), "database", s.cfg.Database)
	return conn, nil
}

// LatestSpotTime returns the newest stored spot timestamp of the region.
func (s *Store) LatestSpotTime(ctx context.Context, region string) (time.Time, bool, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	var ts time.Time
	var n uint64
	q := fmt.Sprintf("SELECT max(timestamp), count() FROM %s.ec2_spot_prices WHERE region = ?", s.cfg.Database)
	if err := conn.QueryRow(ctx, q, region).Scan(&ts, &n); err != nil {
		return time.Time{}, false, fmt.Errorf("query latest spot time: %w", err)
	}
	if n == 0 {
		return time.Time{}, false, nil
	}
	return ts, true, nil
}

// OnDemandPublication returns the newest stored publication ID of the region.
func (s *Store) OnDemandPublication(ctx context.Context, region string) (string, bool, error) {
	conn, err := s.ready(ctx)
	if err != nil {
		return "", false, err
	}
	var pub string
	var n uint64
	q := fmt.Sprintf("SELECT argMax(publication_id, effective_from), count() FROM %s.ec2_ondemand_prices FINAL WHERE region = ?", s.cfg.Database)
	if err := conn.QueryRow(ctx, q, region).Scan(&pub, &n); err != nil {
		return "", false, fmt.Errorf("query on-demand publication: %w", err)
	}
	if n == 0 {
		return "", false, nil
	}
	return pub, true, nil
}

// InsertSpotPrices stores spot price rows in one batch.
func (s *Store) InsertSpotPrices(ctx context.Context, rows []pricing.SpotPrice) error {
	if len(rows) == 0 {
		return nil
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return err
	}
	batch, err := conn.PrepareBatch(ctx, fmt.Sprintf("INSERT INTO %s.ec2_spot_prices", s.cfg.Database))
	if err != nil {
		return fmt.Errorf("prepare spot batch: %w", err)
	}
	for _, r := range rows {
		if err := batch.Append(r.Region, r.AZID, r.InstanceType, r.ProductDescription, r.Timestamp, r.PricePerHour, r.FetchedAt); err != nil {
			_ = batch.Abort()
			return fmt.Errorf("append spot row: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("send spot batch: %w", err)
	}
	return nil
}

// InsertOnDemandPrices stores on-demand price rows in one batch.
func (s *Store) InsertOnDemandPrices(ctx context.Context, rows []pricing.OnDemandPrice) error {
	if len(rows) == 0 {
		return nil
	}
	conn, err := s.ready(ctx)
	if err != nil {
		return err
	}
	batch, err := conn.PrepareBatch(ctx, fmt.Sprintf("INSERT INTO %s.ec2_ondemand_prices", s.cfg.Database))
	if err != nil {
		return fmt.Errorf("prepare on-demand batch: %w", err)
	}
	for _, r := range rows {
		if err := batch.Append(r.Region, r.InstanceType, r.OperatingSystem, r.Tenancy, r.PublicationID, r.EffectiveFrom, r.PricePerHour, r.SKU, r.FetchedAt); err != nil {
			_ = batch.Abort()
			return fmt.Errorf("append on-demand row: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("send on-demand batch: %w", err)
	}
	return nil
}
