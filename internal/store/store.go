// Package store is credops' persistent inventory: tenants, applications, service principals,
// their credentials and owners, and sync runs (design.md §4.1). In single-machine mode it is
// an embedded SQLite database (ADR-0003).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

	// Create the file ourselves so it gets 0600: left to SQLite it would follow the umask
	// (usually 0644). SQLite gives the -wal and -shm files the database file's permissions.
	// An existing file keeps its permissions.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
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

	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	return s.db.Close()
}
