//go:build clickhouse

package clickhouse

import (
	"context"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr/testr"

	"github.com/lablabs/cost-collector/internal/collector/pricing"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

// newTestStore runs the goose migrations on a new database and returns a store on it.
// The store uses a user with INSERT and SELECT only, like the serve user in production.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	db := testDatabase(t)
	admin := store.Config{Protocol: ch.Native, Addr: adminAddr, Database: db, Username: adminUser, Password: adminPassword}
	m, err := store.NewMigrator(ctx, admin, testr.New(t))
	if err != nil {
		t.Fatalf("NewMigrator: %v", err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	_ = m.Close()

	user := "u_" + db
	adminExec(t,
		"CREATE USER "+user+" IDENTIFIED WITH sha256_password BY 'pw'",
		"GRANT INSERT, SELECT ON "+db+".* TO "+user,
	)
	t.Cleanup(func() { adminExec(t, "DROP USER IF EXISTS "+user, "DROP DATABASE IF EXISTS "+db) })

	s := New(store.Config{Protocol: ch.Native, Addr: adminAddr, Database: db, Username: user, Password: "pw"}, testr.New(t))
	t.Cleanup(func() { _ = s.Close() })
	return s, db
}

func count(t *testing.T, s *Store, q string) uint64 {
	t.Helper()
	var n uint64
	if err := testConn(t, s).QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func spotRows(ts time.Time) []pricing.SpotPrice {
	return []pricing.SpotPrice{
		{Region: "eu-west-1", AZID: "euw1-az1", InstanceType: "m5.large", ProductDescription: "Linux/UNIX", Timestamp: ts, PricePerHour: "0.0412000", FetchedAt: time.Now()},
		{Region: "eu-west-1", AZID: "euw1-az2", InstanceType: "m5.large", ProductDescription: "Linux/UNIX", Timestamp: ts, PricePerHour: "0.0500000", FetchedAt: time.Now()},
	}
}

func TestClickHouseServeUserWritesAndReads(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	if err := s.InsertSpotPrices(ctx, spotRows(time.Now().UTC().Truncate(time.Millisecond))); err != nil {
		t.Fatalf("insert as the INSERT/SELECT user: %v", err)
	}
	if n := count(t, s, "SELECT count() FROM "+db+".ec2_spot_prices"); n != 2 {
		t.Fatalf("rows = %d, want 2", n)
	}
}

func TestClickHouseInsertTwiceOneRow(t *testing.T) {
	s, db := newTestStore(t)
	ctx := context.Background()
	rows := spotRows(time.Now().UTC().Truncate(time.Millisecond))
	for range 2 {
		if err := s.InsertSpotPrices(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, "SELECT count() FROM "+db+".ec2_spot_prices FINAL"); n != 2 {
		t.Fatalf("rows = %d, want 2", n)
	}
}

func TestClickHouseLatestSpotTime(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := s.LatestSpotTime(ctx, "eu-west-1"); err != nil || ok {
		t.Fatalf("empty: ok=%v err=%v", ok, err)
	}
	old := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	newer := old.Add(30 * time.Minute)
	if err := s.InsertSpotPrices(ctx, append(spotRows(old), spotRows(newer)...)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LatestSpotTime(ctx, "eu-west-1")
	if err != nil || !ok || !got.Equal(newer) {
		t.Fatalf("got %v %v %v, want %v", got, ok, err, newer)
	}
	if _, ok, _ := s.LatestSpotTime(ctx, "us-east-1"); ok {
		t.Fatal("other region must be empty")
	}
}

func TestClickHouseOnDemandPublicationLatest(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := s.OnDemandPublication(ctx, "eu-west-1"); err != nil || ok {
		t.Fatalf("empty: ok=%v err=%v", ok, err)
	}
	base := time.Now().UTC().Truncate(time.Millisecond)
	mk := func(pub string, from time.Time) pricing.OnDemandPrice {
		return pricing.OnDemandPrice{Region: "eu-west-1", InstanceType: "m5.large", OperatingSystem: "Linux", Tenancy: "Shared", PublicationID: pub, SKU: "SKU1", EffectiveFrom: from, PricePerHour: "0.1070000", FetchedAt: base}
	}
	err := s.InsertOnDemandPrices(ctx, []pricing.OnDemandPrice{mk("20260101", base.Add(-48*time.Hour)), mk("20260201", base)})
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.OnDemandPublication(ctx, "eu-west-1")
	if err != nil || !ok || got != "20260201" {
		t.Fatalf("got %q %v %v", got, ok, err)
	}
}

// testConn returns the connection of the store; it connects when needed.
func testConn(t *testing.T, s *Store) driver.Conn {
	t.Helper()
	conn, err := s.ready(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return conn
}
