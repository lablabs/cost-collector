package store

import (
	"context"
	"fmt"
	"regexp"
	"sync"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr"
)

// DialFunc makes a driver connection to ClickHouse.
type DialFunc func(ctx context.Context) (driver.Conn, error)

// LazyConn connects to ClickHouse at the first call of Ready and keeps the connection.
// The ClickHouse stores of the collector use it, so all have the same connect and retry logic.
type LazyConn struct {
	cfg      Config
	log      logr.Logger
	readyMsg string

	// Dial makes the connection. The default is Dial with the Config; tests replace it.
	Dial DialFunc

	mu   sync.Mutex
	conn driver.Conn
}

// NewLazyConn returns a LazyConn for the Config. It logs readyMsg once after the first successful ping.
func NewLazyConn(cfg Config, log logr.Logger, readyMsg string) *LazyConn {
	return &LazyConn{
		cfg:      cfg,
		log:      log,
		readyMsg: readyMsg,
		Dial:     func(context.Context) (driver.Conn, error) { return Dial(cfg) },
	}
}

// Ready returns the connection. It checks the database name, connects and pings when this did not succeed before.
func (l *LazyConn) Ready(ctx context.Context) (driver.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		return l.conn, nil
	}
	if err := ValidateIdentifier(l.cfg.Database); err != nil {
		return nil, err
	}
	conn, err := l.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := conn.Ping(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ping ClickHouse at %s: %w", l.cfg.Host(), err)
	}
	l.conn = conn
	l.log.Info(l.readyMsg, "host", l.cfg.Host(), "database", l.cfg.Database)
	return conn, nil
}

// Close closes the connection, if Ready opened one. The next Ready connects again.
func (l *LazyConn) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil
	}
	err := l.conn.Close()
	l.conn = nil
	return err
}

var identifierRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// ValidateIdentifier rejects a name that is not safe to put into SQL text.
func ValidateIdentifier(name string) error {
	if !identifierRe.MatchString(name) {
		return fmt.Errorf("invalid ClickHouse database name %q: use only A-Z, a-z, 0-9 and _", name)
	}
	return nil
}
