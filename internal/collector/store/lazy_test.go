package store

import (
	"context"
	"errors"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"
)

// lazyFakeConn counts the pings and closes of a connection.
type lazyFakeConn struct {
	driver.Conn
	pingErr error
	pings   int
	closes  int
}

func (f *lazyFakeConn) Ping(context.Context) error { f.pings++; return f.pingErr }
func (f *lazyFakeConn) Close() error               { f.closes++; return nil }

// newTestLazy returns a LazyConn for the database "cost" that dials with the function.
func newTestLazy(dial DialFunc) *LazyConn {
	l := NewLazyConn(Config{Addr: "x:9000", Database: "cost"}, logr.Discard(), "test store ready")
	l.Dial = dial
	return l
}

func TestLazyConn_DialErrorRetries(t *testing.T) {
	fc := &lazyFakeConn{}
	calls := 0
	l := newTestLazy(func(context.Context) (driver.Conn, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("down")
		}
		return fc, nil
	})
	if _, err := l.Ready(context.Background()); err == nil {
		t.Fatal("first call must fail")
	}
	conn, err := l.Ready(context.Background())
	if err != nil || conn != fc {
		t.Fatalf("second call: conn=%v err=%v", conn, err)
	}
	if calls != 2 {
		t.Fatalf("dials = %d, want 2", calls)
	}
}

func TestLazyConn_PingErrorClosesConn(t *testing.T) {
	bad := &lazyFakeConn{pingErr: errors.New("auth")}
	good := &lazyFakeConn{}
	conns := []*lazyFakeConn{bad, good}
	l := newTestLazy(func(context.Context) (driver.Conn, error) {
		c := conns[0]
		conns = conns[1:]
		return c, nil
	})
	if _, err := l.Ready(context.Background()); err == nil {
		t.Fatal("ping error must fail Ready")
	}
	if bad.closes != 1 {
		t.Fatalf("closes of the failed conn = %d, want 1", bad.closes)
	}
	if conn, err := l.Ready(context.Background()); err != nil || conn != good {
		t.Fatalf("Ready after ping error: conn=%v err=%v", conn, err)
	}
}

func TestLazyConn_ReusesConn(t *testing.T) {
	fc := &lazyFakeConn{}
	calls := 0
	l := newTestLazy(func(context.Context) (driver.Conn, error) { calls++; return fc, nil })
	for range 3 {
		if _, err := l.Ready(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || fc.pings != 1 {
		t.Fatalf("dials=%d pings=%d, want 1 and 1", calls, fc.pings)
	}
}

func TestLazyConn_CloseResets(t *testing.T) {
	first, second := &lazyFakeConn{}, &lazyFakeConn{}
	conns := []*lazyFakeConn{first, second}
	l := newTestLazy(func(context.Context) (driver.Conn, error) {
		c := conns[0]
		conns = conns[1:]
		return c, nil
	})
	if err := l.Close(); err != nil {
		t.Fatalf("Close before Ready: %v", err)
	}
	if _, err := l.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if first.closes != 1 {
		t.Fatalf("closes = %d, want 1", first.closes)
	}
	if conn, err := l.Ready(context.Background()); err != nil || conn != second {
		t.Fatalf("Ready after Close: conn=%v err=%v", conn, err)
	}
}

func TestLazyConn_RejectsBadDatabaseName(t *testing.T) {
	l := NewLazyConn(Config{Addr: "x:9000", Database: "a; DROP"}, logr.Discard(), "test store ready")
	l.Dial = func(context.Context) (driver.Conn, error) { t.Fatal("dial called"); return nil, nil }
	if _, err := l.Ready(context.Background()); err == nil {
		t.Fatal("want error for bad database name")
	}
}

func TestValidateIdentifier(t *testing.T) {
	for _, ok := range []string{"k8s_cost", "A1_b"} {
		if err := ValidateIdentifier(ok); err != nil {
			t.Errorf("ValidateIdentifier(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "a-b", "a;DROP", "a.b", "a b"} {
		if err := ValidateIdentifier(bad); err == nil {
			t.Errorf("ValidateIdentifier(%q) = nil, want error", bad)
		}
	}
}
