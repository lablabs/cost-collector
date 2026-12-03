package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/go-logr/logr"
	"github.com/pressly/goose/v3"
)

// migrationsFS holds the schema files. Each file has one change, with an Up and a Down part.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// versionTable is the goose version table. It is in the same database as the data tables.
const versionTable = "goose_db_version"

// Migrator applies the embedded schema files with goose.
type Migrator struct {
	db       *sql.DB
	provider *goose.Provider
	log      logr.Logger
	host     string
	owner    string
	// noDatabase is true when the database does not exist; only Status runs then.
	noDatabase bool
}

// NewMigrator creates the database when it does not exist and prepares goose for it.
func NewMigrator(ctx context.Context, c Config, log logr.Logger) (*Migrator, error) {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read the embedded migrations: %w", err)
	}
	return newMigratorFS(ctx, c, log, sub, true)
}

// NewStatusMigrator prepares goose for reading the status. It does not create the database.
// When the database does not exist, Status reports every file as pending.
func NewStatusMigrator(ctx context.Context, c Config, log logr.Logger) (*Migrator, error) {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read the embedded migrations: %w", err)
	}
	return newMigratorFS(ctx, c, log, sub, false)
}

// newMigratorFS is NewMigrator with the schema files from fsys. Tests give their own files.
// When create is false, it does not create the database and notes if it is missing.
func newMigratorFS(ctx context.Context, c Config, log logr.Logger, fsys fs.FS, create bool) (*Migrator, error) {
	if !identifier.MatchString(c.Database) {
		return nil, fmt.Errorf("invalid ClickHouse database name %q", c.Database)
	}
	noDatabase := false
	if create {
		if err := createDatabase(ctx, c); err != nil {
			return nil, err
		}
	} else {
		exists, err := databaseExists(ctx, c)
		if err != nil {
			return nil, err
		}
		noDatabase = !exists
	}
	db := clickhouse.OpenDB(clientOptions(c, c.Database))
	provider, err := goose.NewProvider(goose.DialectClickHouse, db, fsys,
		goose.WithDisableGlobalRegistry(true))
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("prepare the migrations: %w", err)
	}
	return &Migrator{
		db:       db,
		provider: provider,
		log:      log.WithValues("host", c.Host(), "database", c.Database),
		host:     c.Host(),
		owner:    newOwner(),

		noDatabase: noDatabase,
	}, nil
}

// databaseExists checks system.databases through a connection to the database "default".
func databaseExists(ctx context.Context, c Config) (bool, error) {
	db := clickhouse.OpenDB(clientOptions(c, "default"))
	defer func() { _ = db.Close() }()
	var n uint64
	if err := db.QueryRowContext(ctx, "SELECT count() FROM system.databases WHERE name = ?", c.Database).Scan(&n); err != nil {
		return false, fmt.Errorf("check the database %s at %s: %w", c.Database, c.Host(), err)
	}
	return n > 0, nil
}

// createDatabase runs CREATE DATABASE IF NOT EXISTS through a connection to the database "default".
func createDatabase(ctx context.Context, c Config) error {
	db := clickhouse.OpenDB(clientOptions(c, "default"))
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+c.Database+"`"); err != nil {
		return fmt.Errorf("create the database %s at %s: %w", c.Database, c.Host(), err)
	}
	return nil
}

// Up applies the pending schema files and returns how many it applied.
// When no file is pending, it returns without the lock. Else it takes the lock,
// checks again, applies the files and always releases the lock.
func (m *Migrator) Up(ctx context.Context) (applied int, err error) {
	pending, err := m.hasPending(ctx)
	if err != nil {
		return 0, err
	}
	if !pending {
		m.log.Info("schema up to date")
		return 0, nil
	}

	release, err := acquireLock(ctx, m.db, m.owner)
	if err != nil {
		return 0, err
	}
	m.log.Info("migration lock taken", "owner", m.owner)
	defer func() { err = errors.Join(err, m.release(ctx, release)) }()

	// Another process can have applied the files while this one waited for the lock.
	if pending, err = m.hasPending(ctx); err != nil {
		return 0, err
	}
	if !pending {
		m.log.Info("schema up to date")
		return 0, nil
	}

	results, err := m.provider.Up(ctx)
	if err != nil {
		var partial *goose.PartialError
		if errors.As(err, &partial) {
			results = partial.Applied
		}
	}
	for _, r := range results {
		if r.Error == nil {
			applied++
			m.log.Info("migration applied", "version", r.Source.Version)
		}
	}
	if err != nil {
		return applied, fmt.Errorf("apply the migrations at %s: %w", m.host, err)
	}
	return applied, nil
}

// Down takes the lock and undoes the last applied schema file. Use it for dev and tests only.
func (m *Migrator) Down(ctx context.Context) (err error) {
	release, err := acquireLock(ctx, m.db, m.owner)
	if err != nil {
		return err
	}
	m.log.Info("migration lock taken", "owner", m.owner)
	defer func() { err = errors.Join(err, m.release(ctx, release)) }()

	r, err := m.provider.Down(ctx)
	if err != nil {
		return fmt.Errorf("undo the last migration at %s: %w", m.host, err)
	}
	m.log.Info("migration rolled back", "version", r.Source.Version)
	return nil
}

// Status returns the state of each schema file. It does not take the lock.
// Before the first run it reports every file as pending and does not create the version table.
// It also reports every file as pending when the database does not exist.
func (m *Migrator) Status(ctx context.Context) ([]*goose.MigrationStatus, error) {
	ready := false
	if !m.noDatabase {
		var err error
		if ready, err = m.versionTableReady(ctx); err != nil {
			return nil, err
		}
	}
	if !ready {
		sources := m.provider.ListSources()
		status := make([]*goose.MigrationStatus, 0, len(sources))
		for _, s := range sources {
			status = append(status, &goose.MigrationStatus{Source: s, State: goose.StatePending})
		}
		return status, nil
	}
	status, err := m.provider.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the migration status at %s: %w", m.host, err)
	}
	return status, nil
}

// Close closes the database connection.
func (m *Migrator) Close() error { return m.provider.Close() }

// hasPending reports whether a schema file is not applied.
// When the version table is not ready, the answer is true without a goose call,
// because goose would create the table and insert version 0 outside the lock.
func (m *Migrator) hasPending(ctx context.Context) (bool, error) {
	ready, err := m.versionTableReady(ctx)
	if err != nil {
		return false, err
	}
	if !ready {
		return true, nil
	}
	pending, err := m.provider.HasPending(ctx)
	if err != nil {
		return false, fmt.Errorf("check for pending migrations at %s: %w", m.host, err)
	}
	return pending, nil
}

// versionTableReady reports whether goose_db_version exists and has the version 0 row.
// goose creates the table and inserts version 0 in two steps; between them the table is not ready.
func (m *Migrator) versionTableReady(ctx context.Context) (bool, error) {
	var tables uint64
	err := m.db.QueryRowContext(ctx,
		"SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?",
		versionTable).Scan(&tables)
	if err != nil {
		return false, fmt.Errorf("check the migration version table at %s: %w", m.host, err)
	}
	if tables == 0 {
		return false, nil
	}
	var zero uint64
	if err := m.db.QueryRowContext(ctx,
		"SELECT count() FROM "+versionTable+" WHERE version_id = 0").Scan(&zero); err != nil {
		return false, fmt.Errorf("check the migration version table at %s: %w", m.host, err)
	}
	return zero > 0, nil
}

// release releases the lock. It uses a context without the cancel of ctx,
// so a canceled run still removes the lock.
func (m *Migrator) release(ctx context.Context, release func(context.Context) error) error {
	if err := release(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	m.log.Info("migration lock released")
	return nil
}
