// Package store is credops' persistent inventory: tenants, applications, service principals,
// their credentials and owners, and sync runs (design.md §4.1). In single-machine mode it is
// an embedded SQLite database (ADR-0003).
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// dsnParams is the query part of the DSN, applied by the driver to every pooled connection.
//
//   - foreign_keys is per connection in SQLite and off by default, so it must be here rather
//     than in a one-off Exec.
//   - _txlock=immediate takes the write lock at BEGIN. With the default (deferred), a
//     transaction that upgrades from reader to writer while another process writes gets
//     SQLITE_BUSY at once and busy_timeout is ignored.
//   - synchronous(NORMAL) is the usual pairing with WAL: durable across application crashes; a
//     power loss can lose at most the last transaction.
const dsnParams = "_pragma=foreign_keys(1)" +
	"&_pragma=busy_timeout(5000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=synchronous(NORMAL)" +
	"&_txlock=immediate"

// embedMigrations holds the goose migrations, compiled into the binary. Files keep their
// directory in their name (migrations/00001_init.sql); see applyMigrations.
//
//go:embed migrations/*.sql
var embedMigrations embed.FS

// ErrSchemaTooNew is returned by Open when the database has migrations this binary doesn't
// know, typically because a newer credops has already opened it. Running an older binary
// against it could misread or damage data, so the store refuses (ADR-0003).
var ErrSchemaTooNew = errors.New("database schema is newer than this credops")

// Store is an open inventory database. It is safe for concurrent use.
type Store struct {
	db *sql.DB
}

// Open opens the store at path, creating the database file (mode 0600) if it doesn't exist.
// The directory holding it must already exist: choosing and creating the default location is
// the caller's job.
func Open(ctx context.Context, path string) (*Store, error) {
	s, err := open(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open store %q: %w", path, err)
	}
	return s, nil
}

func open(ctx context.Context, path string) (_ *Store, err error) {
	// The driver splits the DSN at the first '?', so a path containing one would silently open
	// a different file.
	if strings.Contains(path, "?") {
		return nil, errors.New("path must not contain '?'")
	}

	// Absolute, so errors show the real location. It also means the DSN can never start with
	// "file:", which the driver would parse as a URI instead of a plain path.
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve path: %w", err)
	}

	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("directory %q does not exist", dir)
	case err != nil:
		return nil, fmt.Errorf("check directory: %w", err)
	case !info.IsDir():
		return nil, fmt.Errorf("%q is not a directory", dir)
	}

	if err := checkLocalFileSystem(dir); err != nil {
		return nil, fmt.Errorf("check local file system: %w", err)
	}

	// Create the file ourselves so it gets 0600: left to SQLite it would follow the umask
	// (usually 0644). SQLite gives the -wal and -shm files the database file's permissions.
	// An existing file keeps its permissions.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // G304: the path is the operator's chosen store location, opening it is the point
	if err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}

	db, err := sql.Open("sqlite", path+"?"+dsnParams)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// From here on every failure must release the pool.
	defer func() {
		if err != nil {
			_ = db.Close() // the original error matters more than a failed close
		}
	}()

	// sql.Open is lazy: connect now so a bad pragma or an unreadable file fails here, not on
	// the first query.
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	if err := applyMigrations(ctx, db); err != nil {
		return nil, err
	}

	return &Store{db: db}, nil
}

// checkLocalFileSystem refuses a store directory on a network filesystem (NFS, SMB/CIFS, a
// UNC path or a remote drive), where SQLite's locking is unreliable (design.md §4.7,
// ADR-0003). Not implemented yet: #39.
func checkLocalFileSystem(_ string) error {
	return nil
}

// applyMigrations brings the schema up to the newest embedded migration, refusing a database
// that is already newer than that.
//
// Two processes opening a brand-new database at the same moment can both see version 0 and
// both try to migrate; goose's session lockers are Postgres-only. With _txlock=immediate the
// second one waits, then fails on "table already exists". Unlikely in practice and fixed by
// retrying, so it's left as is.
func applyMigrations(ctx context.Context, db *sql.DB) error {
	// goose looks for *.sql at the root of the FS, but embedded files keep their directory in
	// their name: without Sub it finds nothing ("no migrations found").
	migrations, err := fs.Sub(embedMigrations, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	// WithDisableGlobalRegistry: ignore Go migrations registered via init() anywhere in the
	// binary; ours are SQL only.
	//
	// Don't call p.Close(): it closes the *sql.DB it was given, which is the store's.
	p, err := goose.NewProvider(goose.DialectSQLite3, db, migrations, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}

	current, target, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	// goose's Up silently accepts a database newer than its migrations, so this check is the
	// only thing enforcing the refusal.
	if current > target {
		return fmt.Errorf("%w: database is at version %d, this credops knows up to %d; upgrade credops",
			ErrSchemaTooNew, current, target)
	}

	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error {
	return s.db.Close()
}
