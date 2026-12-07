//go:build clickhouse

package store

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
)

func testLogger(t *testing.T) logr.Logger { return testr.New(t) }

// setLockTiming changes the lock timing for one test and restores it at the end.
// Tests that call it must not run in parallel.
func setLockTiming(t *testing.T, poll, wait, stale time.Duration) {
	t.Helper()
	oldPoll, oldWait, oldStale := lockPoll, lockWait, lockStale
	lockPoll, lockWait, lockStale = poll, wait, stale
	t.Cleanup(func() { lockPoll, lockWait, lockStale = oldPoll, oldWait, oldStale })
}

// migrationCount is the number of embedded migration files.
const migrationCount = 4

func TestUp_CreatesTables(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	applied, err := m.Up(context.Background())
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if applied != migrationCount {
		t.Errorf("applied = %d, want %d", applied, migrationCount)
	}
	got := strings.Join(tableNames(t, adminDB(t), c.Database), ",")
	want := "ec2_ondemand_prices,ec2_spot_prices,goose_db_version,namespace_info,node_cost,node_usage,pod_usage,report_log"
	if got != want {
		t.Errorf("tables = %s, want %s", got, want)
	}
}

func TestUp_Settings(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	want := map[string]string{
		"pod_usage":      "tenant_id, cluster_id, window_start, pod_uid",
		"node_usage":     "tenant_id, cluster_id, window_start, node_uid",
		"namespace_info": "tenant_id, cluster_id, window_start, namespace",
		"report_log":     "tenant_id, cluster_id, window_start, computed_at, chunk_index",
	}
	db := adminDB(t)
	for table, key := range want {
		var engine, sortingKey, partitionKey, create string
		err := db.QueryRowContext(context.Background(),
			"SELECT engine, sorting_key, partition_key, create_table_query FROM system.tables WHERE database = ? AND name = ?",
			c.Database, table).Scan(&engine, &sortingKey, &partitionKey, &create)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if engine != "ReplacingMergeTree" {
			t.Errorf("%s: engine = %s, want ReplacingMergeTree", table, engine)
		}
		if sortingKey != key {
			t.Errorf("%s: sorting_key = %q, want %q", table, sortingKey, key)
		}
		if partitionKey != "toYYYYMM(window_start)" {
			t.Errorf("%s: partition_key = %q, want toYYYYMM(window_start)", table, partitionKey)
		}
		if !strings.Contains(create, "non_replicated_deduplication_window = 10000") {
			t.Errorf("%s: create_table_query has no non_replicated_deduplication_window = 10000: %s", table, create)
		}
	}
}

func TestUp_PriceTables(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	want := map[string]struct{ sortingKey, partitionKey string }{
		"ec2_spot_prices":     {"region, instance_type, az_id, product_description, timestamp", "toYYYYMM(timestamp)"},
		"ec2_ondemand_prices": {"region, instance_type, operating_system, tenancy, publication_id", ""},
	}
	db := adminDB(t)
	for table, w := range want {
		var engine, sortingKey, partitionKey string
		err := db.QueryRowContext(context.Background(),
			"SELECT engine, sorting_key, partition_key FROM system.tables WHERE database = ? AND name = ?",
			c.Database, table).Scan(&engine, &sortingKey, &partitionKey)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if engine != "ReplacingMergeTree" || sortingKey != w.sortingKey || partitionKey != w.partitionKey {
			t.Errorf("%s: engine, sorting_key, partition_key = %s, %q, %q; want ReplacingMergeTree, %q, %q",
				table, engine, sortingKey, partitionKey, w.sortingKey, w.partitionKey)
		}
	}
}

func TestUp_FastPath(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("first Up: %v", err)
	}
	var attempts atomic.Int64
	onLockAttempt = func() { attempts.Add(1) }
	t.Cleanup(func() { onLockAttempt = nil })

	m2 := newTestMigrator(t, c)
	applied, err := m2.Up(context.Background())
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if applied != 0 {
		t.Errorf("applied = %d, want 0", applied)
	}
	if n := attempts.Load(); n != 0 {
		t.Errorf("lock attempts = %d, want 0", n)
	}
}

func TestUp_Concurrent(t *testing.T) {
	c := testConfig(t)
	setLockTiming(t, 100*time.Millisecond, time.Minute, 10*time.Minute)
	migrators := []*Migrator{newTestMigrator(t, c), newTestMigrator(t, c), newTestMigrator(t, c)}
	var (
		wg      sync.WaitGroup
		total   atomic.Int64
		errs    = make([]error, len(migrators))
		started = make(chan struct{})
	)
	for i, m := range migrators {
		wg.Go(func() {
			<-started
			n, err := m.Up(context.Background())
			total.Add(int64(n))
			errs[i] = err
		})
	}
	close(started)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("Up %d: %v", i, err)
		}
	}
	if n := total.Load(); n != migrationCount {
		t.Errorf("sum of applied = %d, want %d", n, migrationCount)
	}
	rows, err := adminDB(t).QueryContext(context.Background(),
		"SELECT version_id, count() FROM "+c.Database+".goose_db_version GROUP BY version_id ORDER BY version_id")
	if err != nil {
		t.Fatalf("query versions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			version int64
			count   uint64
		)
		if err := rows.Scan(&version, &count); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if count != 1 {
			t.Errorf("version %d has %d rows, want 1", version, count)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
}

func TestUp_NodeCostTable(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	db := adminDB(t)
	rows, err := db.QueryContext(context.Background(),
		"SELECT name, type FROM system.columns WHERE database = ? AND table = 'node_cost' ORDER BY position", c.Database)
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, name+" "+typ)
	}
	want := []string{
		"tenant_id LowCardinality(String)", "cluster_id LowCardinality(String)",
		"window_start DateTime('UTC')", "window_end DateTime('UTC')",
		"node_uid String", "node_name String",
		"region LowCardinality(String)", "az_id LowCardinality(String)",
		"instance_type LowCardinality(String)", "capacity_type LowCardinality(String)",
		"price_source LowCardinality(String)", "price_per_hour Decimal(18, 8)",
		"run_seconds UInt32", "cost Decimal(18, 8)",
		"model_version LowCardinality(String)", "computed_at DateTime64(3, 'UTC')",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("columns = %v, want %v", got, want)
	}
	var engine, sortingKey, partitionKey string
	err = db.QueryRowContext(context.Background(),
		"SELECT engine, sorting_key, partition_key FROM system.tables WHERE database = ? AND name = 'node_cost'",
		c.Database).Scan(&engine, &sortingKey, &partitionKey)
	if err != nil {
		t.Fatalf("table: %v", err)
	}
	if engine != "ReplacingMergeTree" || sortingKey != "tenant_id, cluster_id, window_start, node_uid" || partitionKey != "toYYYYMM(window_start)" {
		t.Errorf("engine/sorting/partition = %s / %s / %s", engine, sortingKey, partitionKey)
	}
}

func TestDownUp(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	ctx := context.Background()
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if err := m.Down(ctx); err != nil {
		t.Fatalf("Down: %v", err)
	}
	// Down undoes only the last file (0004): one change for each file.
	db := adminDB(t)
	if hasTable(t, db, c.Database, "node_cost") {
		t.Errorf("node_cost exists after Down")
	}
	if !hasTable(t, db, c.Database, "ec2_ondemand_prices") || !hasTable(t, db, c.Database, "ec2_spot_prices") || !hasTable(t, db, c.Database, "pod_usage") {
		t.Errorf("Down removed the tables of an earlier file")
	}
	applied, err := m.Up(ctx)
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if applied != 1 {
		t.Errorf("applied = %d, want 1", applied)
	}
	for _, table := range []string{"pod_usage", "node_usage", "namespace_info", "report_log", "ec2_spot_prices", "ec2_ondemand_prices", "node_cost"} {
		if !hasTable(t, db, c.Database, table) {
			t.Errorf("%s does not exist after Down and Up", table)
		}
	}
}

func TestStatus(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	ctx := context.Background()
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	status, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status) == 0 || status[0].Source.Version != 1 || status[0].State != "applied" {
		t.Fatalf("status = %+v, want version 1 applied", status)
	}
}

func TestLock_WaitsAndTimesOut(t *testing.T) {
	c := testConfig(t)
	db := adminDB(t)
	exec(t, db, "CREATE DATABASE "+c.Database)
	exec(t, db, "CREATE TABLE "+c.Database+"._migration_lock (owner String) ENGINE = Memory")
	setLockTiming(t, 100*time.Millisecond, 3*time.Second, 10*time.Minute)

	m := newTestMigrator(t, c)
	start := time.Now()
	_, err := m.Up(context.Background())
	if err == nil || !strings.Contains(err.Error(), "migration lock is held by another process") {
		t.Fatalf("Up error = %v, want the lock timeout", err)
	}
	if d := time.Since(start); d < 3*time.Second {
		t.Errorf("Up returned after %s, want at least 3s", d)
	}
}

func TestLock_StaleIsRemoved(t *testing.T) {
	c := testConfig(t)
	db := adminDB(t)
	exec(t, db, "CREATE DATABASE "+c.Database)
	exec(t, db, "CREATE TABLE "+c.Database+"._migration_lock (owner String) ENGINE = Memory")
	setLockTiming(t, 100*time.Millisecond, 30*time.Second, time.Second)
	time.Sleep(2 * time.Second)

	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if hasTable(t, db, c.Database, "_migration_lock") {
		t.Errorf("_migration_lock exists after Up")
	}
}

func TestLock_ReleasedOnFailure(t *testing.T) {
	c := testConfig(t)
	bad := fstest.MapFS{
		"0001_bad.sql": {Data: []byte("-- +goose Up\nCREATE TABLE broken (;\n\n-- +goose Down\nDROP TABLE IF EXISTS broken;\n")},
	}
	m, err := newMigratorFS(context.Background(), c, testLogger(t), bad, true)
	if err != nil {
		t.Fatalf("newMigratorFS: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if _, err := m.Up(context.Background()); err == nil {
		t.Fatalf("Up: want an error")
	}
	if hasTable(t, adminDB(t), c.Database, "_migration_lock") {
		t.Errorf("_migration_lock exists after a failed Up")
	}
}

func TestUp_EmptyVersionTableTakesLock(t *testing.T) {
	c := testConfig(t)
	db := adminDB(t)
	exec(t, db, "CREATE DATABASE "+c.Database)
	// goose_db_version exists, but the lock holder has not inserted version 0 yet.
	exec(t, db, "CREATE TABLE "+c.Database+".goose_db_version "+
		"(version_id Int64, is_applied UInt8, date Date DEFAULT now(), tstamp DateTime DEFAULT now()) "+
		"ENGINE = MergeTree() ORDER BY (version_id)")
	var zeroRowsAtLock atomic.Int64
	zeroRowsAtLock.Store(-1)
	onLockAttempt = func() {
		if zeroRowsAtLock.Load() >= 0 {
			return
		}
		var n uint64
		if err := db.QueryRowContext(context.Background(),
			"SELECT count() FROM "+c.Database+".goose_db_version WHERE version_id = 0").Scan(&n); err != nil {
			t.Errorf("count version 0: %v", err)
		}
		zeroRowsAtLock.Store(int64(n))
	}
	t.Cleanup(func() { onLockAttempt = nil })

	m := newTestMigrator(t, c)
	if _, err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if n := zeroRowsAtLock.Load(); n != 0 {
		t.Errorf("version 0 rows before the lock = %d, want 0 (goose ran outside the lock)", n)
	}
}

func TestStatus_FreshDatabase(t *testing.T) {
	c := testConfig(t)
	m := newTestMigrator(t, c)
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status) != migrationCount || status[0].Source.Version != 1 || status[0].State != "pending" {
		t.Fatalf("status = %+v, want %d versions pending", status, migrationCount)
	}
	if hasTable(t, adminDB(t), c.Database, "goose_db_version") {
		t.Errorf("Status created goose_db_version outside the lock")
	}
}

func TestStatus_MissingDatabase(t *testing.T) {
	c := testConfig(t)
	m, err := NewStatusMigrator(context.Background(), c, testLogger(t))
	if err != nil {
		t.Fatalf("NewStatusMigrator: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status) != migrationCount || status[0].State != "pending" {
		t.Fatalf("status = %+v, want %d versions pending", status, migrationCount)
	}
	var n uint64
	if err := adminDB(t).QueryRowContext(context.Background(),
		"SELECT count() FROM system.databases WHERE name = ?", c.Database).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("Status created the database %s", c.Database)
	}
}

func TestReleaseIfOwner(t *testing.T) {
	c := testConfig(t)
	admin := adminDB(t)
	exec(t, admin, "CREATE DATABASE "+c.Database)
	exec(t, admin, "CREATE TABLE "+c.Database+"._migration_lock (owner String) ENGINE = Memory COMMENT 'other'")
	m := newTestMigrator(t, c)

	releaseIfOwner(m.db, "me")
	if !hasTable(t, admin, c.Database, "_migration_lock") {
		t.Fatalf("releaseIfOwner removed the lock of another owner")
	}
	releaseIfOwner(m.db, "other")
	if hasTable(t, admin, c.Database, "_migration_lock") {
		t.Errorf("releaseIfOwner did not remove its own lock")
	}
}

func TestNewOwner_Unique(t *testing.T) {
	if a, b := newOwner(), newOwner(); a == b {
		t.Errorf("newOwner returned %q two times", a)
	}
}
