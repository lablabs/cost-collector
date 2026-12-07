// Package clickhouse implements pricing.PriceStore on ClickHouse.
package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/pricing"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

var _ pricing.PriceStore = (*Store)(nil)

// Store keeps EC2 prices in ClickHouse.
// The goose migrations of internal/collector/store create its tables; the store runs no DDL.
type Store struct {
	cfg  store.Config
	lazy *store.LazyConn
}

// New returns a store that connects at the first call. It uses the --clickhouse-* settings of the collector.
func New(cfg store.Config, log logr.Logger) *Store {
	return &Store{cfg: cfg, lazy: store.NewLazyConn(cfg, log, "ClickHouse store ready")}
}

// Close closes the connection, if the store opened one.
func (s *Store) Close() error { return s.lazy.Close() }

// ready returns the connection; it connects at the first call.
func (s *Store) ready(ctx context.Context) (driver.Conn, error) { return s.lazy.Ready(ctx) }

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
