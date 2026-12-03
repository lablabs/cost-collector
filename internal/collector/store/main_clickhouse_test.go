//go:build clickhouse

package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/testcontainers/testcontainers-go"
	tcclickhouse "github.com/testcontainers/testcontainers-go/modules/clickhouse"
)

// defaultImage is the ClickHouse image when CLICKHOUSE_IMAGE is not set.
const defaultImage = "clickhouse/clickhouse-server:25.8.33.6"

const (
	adminUser     = "default"
	adminPassword = "admin"
)

// baseConfig points to the test container with the admin user and the database "default".
var baseConfig Config

// dbSeq makes the database names unique.
var dbSeq atomic.Int64

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

// runMain starts one ClickHouse container for all tests of the package.
func runMain(m *testing.M) int {
	ctx := context.Background()
	img := os.Getenv("CLICKHOUSE_IMAGE")
	if img == "" {
		img = defaultImage
	}
	ctr, err := tcclickhouse.Run(ctx, img,
		tcclickhouse.WithUsername(adminUser),
		tcclickhouse.WithPassword(adminPassword),
		testcontainers.WithEnv(map[string]string{"CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT": "1"}),
	)
	defer func() {
		if ctr != nil {
			_ = testcontainers.TerminateContainer(ctr)
		}
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "start ClickHouse container: %v\n", err)
		return 1
	}
	addr, err := ctr.ConnectionHost(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ClickHouse address: %v\n", err)
		return 1
	}
	baseConfig = Config{
		Protocol: clickhouse.Native,
		Addr:     addr,
		Database: "default",
		Username: adminUser,
		Password: adminPassword,
	}
	return m.Run()
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]`)

// testConfig returns a Config with a new database name for the test.
func testConfig(t *testing.T) Config {
	t.Helper()
	c := baseConfig
	name := strings.ToLower(nonIdent.ReplaceAllString(t.Name(), "_"))
	c.Database = fmt.Sprintf("t_%s_%d", name, dbSeq.Add(1))
	return c
}

// adminDB opens a database/sql connection to the database "default" as the admin user.
func adminDB(t *testing.T) *sql.DB {
	t.Helper()
	db := clickhouse.OpenDB(&clickhouse.Options{
		Addr: []string{baseConfig.Addr},
		Auth: clickhouse.Auth{Database: "default", Username: adminUser, Password: adminPassword},
	})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// exec runs one statement on the admin connection.
func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, query); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// tableNames returns the table names of a database, sorted.
func tableNames(t *testing.T, db *sql.DB, database string) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		"SELECT name FROM system.tables WHERE database = ? ORDER BY name", database)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return names
}

// hasTable reports whether the table exists in the database.
func hasTable(t *testing.T, db *sql.DB, database, table string) bool {
	t.Helper()
	for _, n := range tableNames(t, db, database) {
		if n == table {
			return true
		}
	}
	return false
}

// newTestMigrator returns a Migrator for the Config and closes it at the end of the test.
func newTestMigrator(t *testing.T, c Config) *Migrator {
	t.Helper()
	m, err := NewMigrator(context.Background(), c, testLogger(t))
	if err != nil {
		t.Fatalf("NewMigrator: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}
