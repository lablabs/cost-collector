//go:build integration

package clickhouse

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/pricing"
)

// newTestStore makes a store on a fresh database and drops the database at the end.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	url := os.Getenv("CLICKHOUSE_TEST_URL")
	if url == "" {
		t.Skip("CLICKHOUSE_TEST_URL is empty")
	}
	db := fmt.Sprintf("test_%d", rand.Uint64())
	opts, err := clickhouse.ParseDSN(url)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.Exec(ctx, "DROP DATABASE "+db)
		_ = admin.Close()
	})
	s := New(Config{URL: url, Database: db, Username: "default"}, logr.Discard())
	t.Cleanup(func() { _ = s.Close() })
	return s, db
}

func count(t *testing.T, s *Store, q string) uint64 {
	t.Helper()
	var n uint64
	if err := s.conn.QueryRow(context.Background(), q).Scan(&n); err != nil {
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

func TestIntegrationCreatesTables(t *testing.T) {
	s, db := newTestStore(t)
	if _, _, err := s.LatestSpotTime(context.Background(), "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	q := fmt.Sprintf("SELECT count() FROM system.tables WHERE database = '%s' AND name IN ('ec2_spot_prices','ec2_ondemand_prices')", db)
	if n := count(t, s, q); n != 2 {
		t.Fatalf("tables = %d, want 2", n)
	}
}

func TestIntegrationInsertTwiceOneRow(t *testing.T) {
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

func TestIntegrationLatestSpotTime(t *testing.T) {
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

func TestIntegrationOnDemandPublicationLatest(t *testing.T) {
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
