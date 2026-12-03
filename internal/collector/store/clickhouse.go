package store

import (
	"context"
	"crypto/tls"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// ClickHouse stores report chunks in a ClickHouse database.
type ClickHouse struct {
	conn driver.Conn
	host string
}

// Open makes the ClickHouse client for the Config. It does not connect; the first call does.
func Open(_ context.Context, c Config) (*ClickHouse, error) {
	conn, err := clickhouse.Open(clientOptions(c, c.Database))
	if err != nil {
		// The error of clickhouse.Open does not hold the password; add the host only.
		return nil, fmt.Errorf("open ClickHouse at %s: %w", c.Host(), err)
	}
	return &ClickHouse{conn: conn, host: c.Host()}, nil
}

// Ping checks that the server answers and accepts the credentials.
func (c *ClickHouse) Ping(ctx context.Context) error {
	if err := c.conn.Ping(ctx); err != nil {
		return fmt.Errorf("ping ClickHouse at %s: %w", c.host, err)
	}
	return nil
}

// insertTimeout limits the time of one Write call.
const insertTimeout = 5 * time.Second

var _ Writer = (*ClickHouse)(nil)

// Write inserts the chunk into the four tables.
// The dedup token of each insert is "<tenant ID>/<report ID>", so two tenants never share a token.
func (c *ClickHouse) Write(ctx context.Context, b Batch) error {
	ctx, cancel := context.WithTimeout(ctx, insertTimeout)
	defer cancel()
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplication_token": b.Identity.TenantID + "/" + b.ReportID,
	}))
	if rows := PodRows(b); len(rows) > 0 {
		if err := insert(ctx, c.conn, "pod_usage", rows); err != nil {
			return err
		}
	}
	if rows := NodeRows(b); len(rows) > 0 {
		if err := insert(ctx, c.conn, "node_usage", rows); err != nil {
			return err
		}
	}
	if rows := NamespaceRows(b); len(rows) > 0 {
		if err := insert(ctx, c.conn, "namespace_info", rows); err != nil {
			return err
		}
	}
	return insert(ctx, c.conn, "report_log", []ReportLogRow{LogRow(b)})
}

// insert sends the rows to one table in one batch.
func insert[T any](ctx context.Context, conn driver.Conn, table string, rows []T) error {
	batch, err := conn.PrepareBatch(ctx, "INSERT INTO "+table+" ("+columns[T]()+")")
	if err != nil {
		return fmt.Errorf("insert %s: %w", table, err)
	}
	for i := range rows {
		if err := batch.AppendStruct(&rows[i]); err != nil {
			_ = batch.Abort()
			return fmt.Errorf("insert %s: %w", table, err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("insert %s: %w", table, err)
	}
	return nil
}

// columns returns the column list of a row struct from its ch tags.
// The list leaves out the columns that the server fills, such as inserted_at.
func columns[T any]() string {
	t := reflect.TypeFor[T]()
	names := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		if name := t.Field(i).Tag.Get("ch"); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

// Close closes the connections to the server.
func (c *ClickHouse) Close() error { return c.conn.Close() }

// Dial makes a driver connection for the Config with Config.Database as the default database.
// It does not connect; the first call does. Other ClickHouse stores of the collector use it, so all share one setting set.
func Dial(c Config) (driver.Conn, error) {
	conn, err := clickhouse.Open(clientOptions(c, c.Database))
	if err != nil {
		return nil, fmt.Errorf("open ClickHouse at %s: %w", c.Host(), err)
	}
	return conn, nil
}

// clientOptions returns the driver options for the Config, with the given default database.
func clientOptions(c Config, database string) *clickhouse.Options {
	o := &clickhouse.Options{
		Protocol: c.Protocol,
		Addr:     []string{c.Addr},
		Auth:     clickhouse.Auth{Database: database, Username: c.Username, Password: c.Password},
	}
	if c.Secure {
		o.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return o
}
