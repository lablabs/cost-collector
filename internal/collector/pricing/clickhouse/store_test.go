package clickhouse

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"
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
}

func (f *fakeConn) Ping(context.Context) error { return nil }
func (f *fakeConn) Exec(_ context.Context, q string, _ ...any) error {
	f.execs = append(f.execs, q)
	return nil
}
func (f *fakeConn) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.queries = append(f.queries, q)
	return fakeRow{ts: time.Unix(100, 0), n: 1}
}

func TestStoreRetriesInitAfterFailure(t *testing.T) {
	fc := &fakeConn{}
	calls := 0
	s := New(Config{URL: "clickhouse://x:9000", Database: "cost"}, logr.Discard())
	s.dial = func(context.Context) (driver.Conn, error) {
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
	if len(fc.execs) != 2 || calls != 2 {
		t.Fatalf("creates=%d dials=%d, want 2 and 2", len(fc.execs), calls)
	}
	for _, q := range fc.execs {
		if !strings.Contains(q, "cost.ec2_") {
			t.Fatalf("create does not use the database: %s", q)
		}
	}
}

func TestNewRejectsBadDatabaseName(t *testing.T) {
	s := New(Config{URL: "clickhouse://x:9000", Database: "a; DROP"}, logr.Discard())
	s.dial = func(context.Context) (driver.Conn, error) { return &fakeConn{}, nil }
	if _, _, err := s.LatestSpotTime(context.Background(), "r"); err == nil {
		t.Fatal("want error for bad database name")
	}
}

func TestEmptyInsertsMakeNoCall(t *testing.T) {
	s := New(Config{URL: "clickhouse://x:9000", Database: "cost"}, logr.Discard())
	s.dial = func(context.Context) (driver.Conn, error) { t.Fatal("dial called"); return nil, nil }
	if err := s.InsertSpotPrices(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertOnDemandPrices(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}
