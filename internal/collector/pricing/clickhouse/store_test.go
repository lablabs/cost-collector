package clickhouse

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

type fakeRow struct {
	ts time.Time
	n  uint64
}

func (fakeRow) Err() error           { return nil }
func (fakeRow) ScanStruct(any) error { return nil }
func (r fakeRow) Scan(dest ...any) error {
	*(dest[0].(*time.Time)) = r.ts
	*(dest[1].(*uint64)) = r.n
	return nil
}

type fakeConn struct {
	driver.Conn
	execs   []string
	queries []string
	pings   int
}

func (f *fakeConn) Ping(context.Context) error { f.pings++; return nil }
func (f *fakeConn) Exec(_ context.Context, q string, _ ...any) error {
	f.execs = append(f.execs, q)
	return nil
}
func (f *fakeConn) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.queries = append(f.queries, q)
	return fakeRow{ts: time.Unix(100, 0), n: 1}
}

// testConfig returns a store.Config for the database "cost".
func testConfig(db string) store.Config {
	return store.Config{Addr: "x:9000", Database: db}
}

func TestStoreRetriesConnectAfterFailure(t *testing.T) {
	fc := &fakeConn{}
	calls := 0
	s := New(testConfig("cost"), logr.Discard())
	s.lazy.Dial = func(context.Context) (driver.Conn, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("down")
		}
		return fc, nil
	}
	if _, _, err := s.LatestSpotTime(context.Background(), "eu-west-1"); err == nil {
		t.Fatal("first call must fail")
	}
	ts, ok, err := s.LatestSpotTime(context.Background(), "eu-west-1")
	if err != nil || !ok || !ts.Equal(time.Unix(100, 0)) {
		t.Fatalf("second call: %v %v %v", ts, ok, err)
	}
	if _, _, err := s.LatestSpotTime(context.Background(), "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || fc.pings != 1 {
		t.Fatalf("dials=%d pings=%d, want 2 and 1", calls, fc.pings)
	}
	for _, q := range fc.queries {
		if !strings.Contains(q, "cost.ec2_spot_prices") {
			t.Fatalf("query does not use the database: %s", q)
		}
	}
}

func TestStoreRunsNoDDL(t *testing.T) {
	fc := &fakeConn{}
	s := New(testConfig("cost"), logr.Discard())
	s.lazy.Dial = func(context.Context) (driver.Conn, error) { return fc, nil }
	if _, _, err := s.LatestSpotTime(context.Background(), "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	if len(fc.execs) != 0 {
		t.Fatalf("store ran %d statements, want none (the migrations create the tables): %v", len(fc.execs), fc.execs)
	}
}

func TestNewRejectsBadDatabaseName(t *testing.T) {
	s := New(testConfig("a; DROP"), logr.Discard())
	s.lazy.Dial = func(context.Context) (driver.Conn, error) { return &fakeConn{}, nil }
	if _, _, err := s.LatestSpotTime(context.Background(), "r"); err == nil {
		t.Fatal("want error for bad database name")
	}
}

func TestEmptyInsertsMakeNoCall(t *testing.T) {
	s := New(testConfig("cost"), logr.Discard())
	s.lazy.Dial = func(context.Context) (driver.Conn, error) { t.Fatal("dial called"); return nil, nil }
	if err := s.InsertSpotPrices(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertOnDemandPrices(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}
