// Package clickhouse implements pricing.PriceStore on ClickHouse.
package clickhouse

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/pricing"
)

var _ pricing.PriceStore = (*Store)(nil)

// Config holds the connection settings of the store.
type Config struct {
	URL, Database, Username, PasswordFile string
}

type dialFunc func(ctx context.Context) (driver.Conn, error)

// Store keeps EC2 prices in ClickHouse.
type Store struct {
	cfg  Config
	log  logr.Logger
	dial dialFunc

	mu   sync.Mutex
	conn driver.Conn
}

// New returns a store that connects and creates its tables at the first call.
func New(cfg Config, log logr.Logger) *Store {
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

// dialClickHouse opens a native-protocol connection from the config.
func (s *Store) dialClickHouse(ctx context.Context) (driver.Conn, error) {
	opts, err := ch.ParseDSN(s.cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse ClickHouse URL: %w", err)
	}
	password := ""
	if s.cfg.PasswordFile != "" {
		b, err := os.ReadFile(s.cfg.PasswordFile)
		if err != nil {
			return nil, fmt.Errorf("read ClickHouse password file: %w", err)
		}
		password = strings.TrimSpace(string(b))
	}
	opts.Auth = ch.Auth{Database: s.cfg.Database, Username: s.cfg.Username, Password: password}
	conn, err := ch.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("open ClickHouse connection: %w", err)
	}
	return conn, nil
}

// ready connects and creates the tables when this did not succeed before.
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
	if err := initSchema(ctx, conn, s.cfg.Database); err != nil {
		_ = conn.Close()
		return nil, err
	}
	s.conn = conn
	s.log.Info("ClickHouse store ready", "database", s.cfg.Database)
	return conn, nil
}

// initSchema pings the server and creates both tables.
func initSchema(ctx context.Context, conn driver.Conn, db string) error {
	if err := conn.Ping(ctx); err != nil {
		return fmt.Errorf("ping ClickHouse: %w", err)
	}
	for _, stmt := range schemaStatements(db) {
		if err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("create ClickHouse table: %w", err)
		}
	}
	return nil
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
