package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// openTemp opens a store in a fresh temporary directory and closes it when the test ends.
// Always a file, never ":memory:": with a database/sql pool, every connection to ":memory:"
// is its own empty database.
func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credops.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open(%q) = %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func schemaVersion(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var v int64
	err := db.QueryRowContext(t.Context(),
		"SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&v)
	if err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	return v
}

// latestVersion is the schema version this binary migrates to. Migrations are numbered
// sequentially from 1, so it's the number of embedded files.
func latestVersion(t *testing.T) int64 {
	t.Helper()
	files, err := fs.Glob(embedMigrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	return int64(len(files))
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// wantSQLiteError fails the test unless err is a SQLite error with exactly this extended
// result code, so a case can't pass because some other constraint fired.
func wantSQLiteError(t *testing.T, err error, code int) {
	t.Helper()
	var se *sqlite.Error
	switch {
	case err == nil:
		t.Errorf("statement succeeded, want %s", sqlite.ErrorCodeString[code])
	case !errors.As(err, &se) || se.Code() != code:
		t.Errorf("error = %v, want %s", err, sqlite.ErrorCodeString[code])
	}
}

func TestOpenCreatesSchema(t *testing.T) {
	s, _ := openTemp(t)

	rows, err := s.db.QueryContext(t.Context(),
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"applications", "credentials", "goose_db_version", "owners",
		"service_principals", "sync_runs", "tenants",
	}
	if !slices.Equal(got, want) {
		t.Errorf("tables = %v, want %v", got, want)
	}
	if v, want := schemaVersion(t, s.db), latestVersion(t); v != want {
		t.Errorf("schema version = %d, want %d", v, want)
	}
}

func TestOpenCreatesPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits don't apply on Windows")
	}
	_, path := openTemp(t)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("database file mode = %v, want -rw-------", perm)
	}
}

func TestOpenExistingIsNoOp(t *testing.T) {
	s, path := openTemp(t)
	exec(t, s.db, "INSERT INTO tenants (entra_tenant_id) VALUES ('t1')")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("second Open = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if v, want := schemaVersion(t, s.db), latestVersion(t); v != want {
		t.Errorf("schema version = %d, want %d", v, want)
	}
	if n := countRows(t, s.db, "tenants"); n != 1 {
		t.Errorf("tenants after reopen = %d, want 1 (data must survive)", n)
	}
}

// ADR-0003: a binary must refuse a database migrated by a newer one. goose's Up alone
// accepts it silently, so this pins the explicit check.
func TestOpenRefusesNewerSchema(t *testing.T) {
	s, path := openTemp(t)
	exec(t, s.db, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (99, 1)")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(t.Context(), path)
	if err == nil {
		_ = s2.Close()
		t.Fatal("Open succeeded on a newer schema, want ErrSchemaTooNew")
	}
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Errorf("Open = %v, want ErrSchemaTooNew", err)
	}
	upTo := "up to " + strconv.FormatInt(latestVersion(t), 10)
	for _, want := range []string{"version 99", upTo} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q doesn't mention %q", err, want)
		}
	}
}

func TestOpenRejectsBadPaths(t *testing.T) {
	dir := t.TempDir()
	aFile := filepath.Join(dir, "plain-file")
	if err := os.WriteFile(aFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{"missing directory", filepath.Join(dir, "nope", "credops.db"), "does not exist"},
		{"parent is a file", filepath.Join(aFile, "credops.db"), "is not a directory"},
		{"question mark", filepath.Join(dir, "a?b.db"), "must not contain '?'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Open(t.Context(), tt.path)
			if err == nil {
				_ = s.Close()
				t.Fatalf("Open(%q) succeeded, want an error", tt.path)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Open(%q) = %v, want it to mention %q", tt.path, err, tt.wantErr)
			}
			// Any stat error will do: "parent is a file" fails with ENOTDIR, not ENOENT.
			if _, err := os.Stat(tt.path); err == nil {
				t.Errorf("Open left a file at %q", tt.path)
			}
		})
	}
}

// The pragmas live in the DSN so that every pooled connection gets them, not only the first.
// Hold several connections at once to force the pool to open more than one.
func TestPragmasOnEveryConnection(t *testing.T) {
	s, _ := openTemp(t)
	ctx := t.Context()

	const n = 3
	for i := range n {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		var fk, busy int
		var journal string
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
			t.Fatal(err)
		}
		if fk != 1 || busy != 5000 || journal != "wal" {
			t.Errorf("connection %d: foreign_keys=%d busy_timeout=%d journal_mode=%s, want 1, 5000, wal",
				i, fk, busy, journal)
		}
	}
}

// seed inserts the parents the constraint tests need: tenants 1 and 2, a complete sync run for
// each (run 1 in tenant 1, run 2 in tenant 2), and in tenant 1 one application (id 1) and one
// service principal (id 1).
func seed(t *testing.T, db *sql.DB) {
	t.Helper()
	exec(t, db, "INSERT INTO tenants (id, entra_tenant_id) VALUES (1, 't1'), (2, 't2')")
	exec(t, db, `INSERT INTO sync_runs (id, tenant_id, started_at, finished_at, status)
		VALUES (1, 1, 100, 200, 'complete'), (2, 2, 100, 200, 'complete')`)
	// The first row of an empty table gets id 1.
	exec(t, db, insertApplication, 1, "app-obj", "app-id", 1)
	exec(t, db, insertServicePrincipal, 1, "sp-obj", "app-id", "owned", 1)
}

// Arguments: tenant_id, object_id, app_id, last_seen_run_id.
const insertApplication = `INSERT INTO applications
	(tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
	VALUES (?, ?, ?, 'App', 100, 100, ?)`

// Arguments: tenant_id, object_id, app_id, classification, last_seen_run_id.
const insertServicePrincipal = `INSERT INTO service_principals
	(tenant_id, object_id, app_id, display_name, classification, first_seen_at, last_seen_at, last_seen_run_id)
	VALUES (?, ?, ?, 'SP', ?, 100, 100, ?)`

// Arguments: tenant_id, application_id, service_principal_id, key_id, kind, is_saml_signing,
// last_seen_run_id.
const insertCredential = `INSERT INTO credentials
	(tenant_id, application_id, service_principal_id, key_id, kind, end_at, is_saml_signing,
	 first_seen_at, last_seen_at, last_seen_run_id)
	VALUES (?, ?, ?, ?, ?, 1000, ?, 100, 100, ?)`

// Arguments: tenant_id, application_id, service_principal_id, object_id, last_seen_run_id.
const insertOwner = `INSERT INTO owners
	(tenant_id, application_id, service_principal_id, object_id, owner_type, display_name,
	 first_seen_at, last_seen_at, last_seen_run_id)
	VALUES (?, ?, ?, ?, 'user', 'Alice', 100, 100, ?)`

// The schema's own constraints are part of the inventory's guarantees (§4.1, §4.2, §4.4):
// pin that the migration really declares them.
func TestSchemaConstraints(t *testing.T) {
	const (
		ok         = 0
		check      = sqlite3.SQLITE_CONSTRAINT_CHECK
		foreignKey = sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY
		unique     = sqlite3.SQLITE_CONSTRAINT_UNIQUE
	)
	const insertRun = "INSERT INTO sync_runs (tenant_id, started_at, finished_at, status) VALUES (1, 300, ?, ?)"

	tests := []struct {
		name     string
		query    string
		args     []any
		wantCode int
	}{
		{"credential on an application", insertCredential, []any{1, 1, nil, "k", "secret", 0, 1}, ok},
		{"credential on a service principal", insertCredential, []any{1, nil, 1, "k", "certificate", 0, 1}, ok},
		{"credential with both parents", insertCredential, []any{1, 1, 1, "k", "secret", 0, 1}, check},
		{"credential with no parent", insertCredential, []any{1, nil, nil, "k", "secret", 0, 1}, check},
		{"credential on a missing application", insertCredential, []any{1, 42, nil, "k", "secret", 0, 1}, foreignKey},
		{"unknown credential kind", insertCredential, []any{1, 1, nil, "k", "password", 0, 1}, check},
		{"SAML signing certificate on a service principal", insertCredential, []any{1, nil, 1, "k", "certificate", 1, 1}, ok},
		{"SAML signing flag on an application", insertCredential, []any{1, 1, nil, "k", "certificate", 1, 1}, check},
		{"SAML signing flag on a secret", insertCredential, []any{1, nil, 1, "k", "secret", 1, 1}, check},
		{"application in a missing tenant", insertApplication, []any{42, "o", "a", 1}, foreignKey},
		{"application seen by a missing run", insertApplication, []any{1, "o", "a", 42}, foreignKey},
		{"same application object twice", insertApplication, []any{1, "app-obj", "other", 1}, unique},
		// A recreated service principal: new object ID, same appId as the old row.
		{"second service principal with the same app_id", insertServicePrincipal, []any{1, "sp-obj-2", "app-id", "owned", 1}, ok},
		{"unknown classification", insertServicePrincipal, []any{1, "sp-obj-3", "x", "mine", 1}, check},
		{"owner of an application", insertOwner, []any{1, 1, nil, "user-obj", 1}, ok},
		{"owner with both parents", insertOwner, []any{1, 1, 1, "user-obj", 1}, check},
		{"running run without finished_at", insertRun, []any{nil, "running"}, ok},
		{"running run with finished_at", insertRun, []any{400, "running"}, check},
		{"finished run without finished_at", insertRun, []any{nil, "partial"}, check},
		{"unknown run status", insertRun, []any{400, "ok"}, check},

		// Tenant isolation: tenant 2 exists with its own run 2, but owns nothing in tenant 1.
		{"credential under another tenant's application", insertCredential, []any{2, 1, nil, "k", "secret", 0, 2}, foreignKey},
		{"credential under another tenant's service principal", insertCredential, []any{2, nil, 1, "k", "certificate", 0, 2}, foreignKey},
		{"credential seen by another tenant's run", insertCredential, []any{1, 1, nil, "k", "secret", 0, 2}, foreignKey},
		{"owner under another tenant's application", insertOwner, []any{2, 1, nil, "user-obj", 2}, foreignKey},
		{"owner seen by another tenant's run", insertOwner, []any{1, 1, nil, "user-obj", 2}, foreignKey},
		{"application seen by another tenant's run", insertApplication, []any{1, "o", "a", 2}, foreignKey},
		{"service principal seen by another tenant's run", insertServicePrincipal, []any{1, "sp-obj-4", "x", "foreign", 2}, foreignKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTemp(t)
			seed(t, s.db)

			_, err := s.db.ExecContext(t.Context(), tt.query, tt.args...)
			if tt.wantCode != ok {
				wantSQLiteError(t, err, tt.wantCode)
			} else if err != nil {
				t.Errorf("insert failed: %v", err)
			}
		})
	}
}

// sync_runs_one_running backs StartRun: at most one running run per tenant (#42).
func TestOneRunningRunPerTenant(t *testing.T) {
	s, _ := openTemp(t)
	seed(t, s.db)
	const insertRun = "INSERT INTO sync_runs (tenant_id, started_at, status) VALUES (?, 300, 'running')"
	exec(t, s.db, insertRun, 1)

	_, err := s.db.ExecContext(t.Context(), insertRun, 1)
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_UNIQUE)
	exec(t, s.db, insertRun, 2) // another tenant
	exec(t, s.db, `INSERT INTO sync_runs (tenant_id, started_at, finished_at, status)
		VALUES (1, 300, 400, 'failed')`) // ended runs don't count
}

func TestCredentialKeyIDUniqueWithinParent(t *testing.T) {
	s, _ := openTemp(t)
	seed(t, s.db)

	exec(t, s.db, insertCredential, 1, 1, nil, "k", "secret", 0, 1)
	// The same keyId on a different parent is a different credential.
	exec(t, s.db, insertCredential, 1, nil, 1, "k", "certificate", 0, 1)

	_, err := s.db.ExecContext(t.Context(), insertCredential, 1, 1, nil, "k", "secret", 0, 1)
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_UNIQUE)
}

// Purging a tenant (§4.8) is the only hard delete: it must take everything of that tenant
// with it and nothing else.
func TestDeletingTenantCascades(t *testing.T) {
	s, _ := openTemp(t)
	seed(t, s.db)
	exec(t, s.db, insertCredential, 1, 1, nil, "k1", "secret", 0, 1)
	exec(t, s.db, insertCredential, 1, nil, 1, "k2", "certificate", 1, 1)
	exec(t, s.db, insertOwner, 1, 1, nil, "user-obj", 1)
	exec(t, s.db, insertOwner, 1, nil, 1, "user-obj", 1)

	// Tenant 2 (from seed) must survive the purge with its run and inventory.
	exec(t, s.db, insertApplication, 2, "app-obj", "app-id", 2) // gets id 2
	exec(t, s.db, insertCredential, 2, 2, nil, "k1", "secret", 0, 2)

	exec(t, s.db, "DELETE FROM tenants WHERE id = 1")

	for table, want := range map[string]int{
		"tenants": 1, "sync_runs": 1, "applications": 1,
		"service_principals": 0, "credentials": 1, "owners": 0,
	} {
		if got := countRows(t, s.db, table); got != want {
			t.Errorf("%s: %d rows after purge, want %d", table, got, want)
		}
	}
}
