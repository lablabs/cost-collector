//go:build clickhouse

package clickhouse

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/testcontainers/testcontainers-go"
	tcclickhouse "github.com/testcontainers/testcontainers-go/modules/clickhouse"
)

// defaultImage is the ClickHouse image when CLICKHOUSE_IMAGE is not set. Keep it equal to CLICKHOUSE_VERSION in mise.toml.
const defaultImage = "clickhouse/clickhouse-server:25.8.33.6"

const (
	adminUser     = "default"
	adminPassword = "admin"
)

// adminAddr is the native address of the test container.
var adminAddr string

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
	if adminAddr, err = ctr.ConnectionHost(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ClickHouse address: %v\n", err)
		return 1
	}
	return m.Run()
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]`)

// testDatabase returns a new database name for the test.
func testDatabase(t *testing.T) string {
	t.Helper()
	name := strings.ToLower(nonIdent.ReplaceAllString(t.Name(), "_"))
	return fmt.Sprintf("p_%s_%d", name, dbSeq.Add(1))
}

// adminExec runs statements as the admin user on the database "default".
func adminExec(t *testing.T, stmts ...string) {
	t.Helper()
	conn, err := ch.Open(&ch.Options{
		Addr: []string{adminAddr},
		Auth: ch.Auth{Database: "default", Username: adminUser, Password: adminPassword},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, s := range stmts {
		if err := conn.Exec(context.Background(), s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}
