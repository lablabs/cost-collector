package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// lockTable is the table that holds the migration lock. Its existence is the lock.
const lockTable = "_migration_lock"

// codeTableAlreadyExists is the ClickHouse error code TABLE_ALREADY_EXISTS.
const codeTableAlreadyExists = 57

// errLockHeld is the error when the lock stays taken for longer than lockWait.
var errLockHeld = errors.New("migration lock is held by another process")

// The lock timing. Tests set lower values; tests that change them do not run in parallel.
var (
	lockPoll  = 2 * time.Second
	lockWait  = 5 * time.Minute
	lockStale = 10 * time.Minute
)

// releaseTimeout limits the cleanup of a lock after a failed CREATE.
const releaseTimeout = 10 * time.Second

// onLockAttempt is a test hook. When set, acquireLock calls it before each attempt.
var onLockAttempt func()

// acquireLock takes the migration lock in the current database of db.
// It creates the lock table without IF NOT EXISTS, so only one process can succeed.
// It retries every lockPoll, removes a lock older than lockStale, and stops after lockWait.
func acquireLock(ctx context.Context, db *sql.DB, owner string) (release func(context.Context) error, err error) {
	create := fmt.Sprintf("CREATE TABLE %s (owner String) ENGINE = Memory COMMENT %s", lockTable, quote(owner))
	deadline := time.Now().Add(lockWait)
	for {
		if onLockAttempt != nil {
			onLockAttempt()
		}
		_, err := db.ExecContext(ctx, create)
		if err == nil {
			return func(ctx context.Context) error { return releaseLock(ctx, db) }, nil
		}
		if !isTableExists(err) {
			// The server can have created the table before the error, for example when ctx
			// was canceled during the call. Remove it only when it is ours.
			releaseIfOwner(db, owner)
			return nil, fmt.Errorf("take the migration lock: %w", err)
		}
		age, holder, _, err := lockInfo(ctx, db)
		if err != nil {
			return nil, err
		}
		if age >= lockStale {
			// The holder stopped without a release. Remove the lock, then wait a random time
			// below lockPoll before the next CREATE. The jitter spreads the waiters that saw
			// the same stale lock. A window stays: when waiter B reads the stale age before
			// waiter A drops the lock and A creates a new lock before B drops, B drops the new
			// lock of A. ClickHouse DDL has no compare-and-drop to close this window.
			if err := releaseLock(ctx, db); err != nil {
				return nil, err
			}
			if err := sleep(ctx, jitter(lockPoll)); err != nil {
				return nil, fmt.Errorf("wait for the migration lock: %w", err)
			}
			continue
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w (owner %q, wait limit %s)", errLockHeld, holder, lockWait)
		}
		if err := sleep(ctx, lockPoll); err != nil {
			return nil, fmt.Errorf("wait for the migration lock: %w", err)
		}
	}
}

// releaseIfOwner drops the lock table when its owner is owner. It uses its own short context,
// so it also works after ctx of the caller is canceled. It ignores errors: the stale check
// removes a lock that stays.
func releaseIfOwner(db *sql.DB, owner string) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	_, holder, found, err := lockInfo(ctx, db)
	if err != nil || !found || holder != owner {
		return
	}
	_ = releaseLock(ctx, db)
}

// newOwner returns a lock owner name: the host name and a random suffix.
// The suffix makes the name unique when two processes run on the same host.
func newOwner() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return host + "/" + hex.EncodeToString(b)
}

// jitter returns a random duration in [0, d).
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(mrand.Int64N(int64(d))) //nolint:gosec // Timing jitter, not a secret.
}

// sleep waits for d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// releaseLock drops the lock table.
func releaseLock(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+lockTable+" SYNC"); err != nil {
		return fmt.Errorf("release the migration lock: %w", err)
	}
	return nil
}

// lockInfo returns the age and the owner of the lock table, and whether the table exists.
// When the table is gone, the age is 0, so acquireLock tries again after lockPoll.
func lockInfo(ctx context.Context, db *sql.DB) (age time.Duration, owner string, found bool, err error) {
	var seconds int64
	err = db.QueryRowContext(ctx,
		"SELECT toInt64(now() - metadata_modification_time), comment FROM system.tables "+
			"WHERE database = currentDatabase() AND name = ?", lockTable).Scan(&seconds, &owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, "", false, nil
	case err != nil:
		return 0, "", false, fmt.Errorf("read the migration lock: %w", err)
	}
	return time.Duration(seconds) * time.Second, owner, true, nil
}

// isTableExists reports whether err is the ClickHouse error TABLE_ALREADY_EXISTS.
func isTableExists(err error) bool {
	var ex *clickhouse.Exception
	return errors.As(err, &ex) && ex.Code == codeTableAlreadyExists
}

// quote returns s as a ClickHouse string literal.
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
