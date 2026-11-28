package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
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
	if v := schemaVersion(t, s.db); v != 1 {
		t.Errorf("schema version = %d, want 1", v)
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

	if v := schemaVersion(t, s.db); v != 1 {
		t.Errorf("schema version = %d, want 1", v)
	}
	var n int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM tenants").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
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
	for _, want := range []string{"version 99", "up to 1"} {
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
	if open := s.db.Stats().OpenConnections; open < n {
		t.Fatalf("pool has %d open connections, want at least %d", open, n)
	}
}

// seed inserts one tenant (id 1), one complete sync run (id 1), one application (id 1) and one
// service principal (id 1), the parents the constraint tests need.
func seed(t *testing.T, db *sql.DB) {
	t.Helper()
	exec(t, db, "INSERT INTO tenants (id, entra_tenant_id) VALUES (1, 't1')")
	exec(t, db, `INSERT INTO sync_runs (id, tenant_id, started_at, finished_at, status)
		VALUES (1, 1, 100, 200, 'complete')`)
	exec(t, db, `INSERT INTO applications
		(id, tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
		VALUES (1, 1, 'app-obj', 'app-id', 'App', 100, 100, 1)`)
	exec(t, db, `INSERT INTO service_principals
		(id, tenant_id, object_id, app_id, display_name, classification, first_seen_at, last_seen_at, last_seen_run_id)
		VALUES (1, 1, 'sp-obj', 'app-id', 'SP', 'owned', 100, 100, 1)`)
}

const insertCredential = `INSERT INTO credentials
	(application_id, service_principal_id, key_id, kind, end_at, is_saml_signing,
	 first_seen_at, last_seen_at, last_seen_run_id)
	VALUES (?, ?, ?, ?, 1000, ?, 100, 100, 1)`

// The schema's own constraints are part of the inventory's guarantees (§4.1, §4.2, §4.4):
// pin that the migration really declares them.
func TestSchemaConstraints(t *testing.T) {
	tests := []struct {
		name  string
		query string
		args  []any
		ok    bool
	}{
		{"credential on an application", insertCredential, []any{1, nil, "k", "secret", 0}, true},
		{"credential on a service principal", insertCredential, []any{nil, 1, "k", "certificate", 0}, true},
		{"credential with both parents", insertCredential, []any{1, 1, "k", "secret", 0}, false},
		{"credential with no parent", insertCredential, []any{nil, nil, "k", "secret", 0}, false},
		{"credential on a missing application", insertCredential, []any{42, nil, "k", "secret", 0}, false},
		{"unknown credential kind", insertCredential, []any{1, nil, "k", "password", 0}, false},
		{"SAML signing certificate on a service principal", insertCredential, []any{nil, 1, "k", "certificate", 1}, true},
		{"SAML signing flag on an application", insertCredential, []any{1, nil, "k", "certificate", 1}, false},
		{"SAML signing flag on a secret", insertCredential, []any{nil, 1, "k", "secret", 1}, false},
		{
			"application in a missing tenant",
			`INSERT INTO applications (tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
			 VALUES (42, 'o', 'a', 'A', 100, 100, 1)`, nil, false,
		},
		{
			"application seen by a missing run",
			`INSERT INTO applications (tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
			 VALUES (1, 'o2', 'a', 'A', 100, 100, 42)`, nil, false,
		},
		{
			"same application object twice",
			`INSERT INTO applications (tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
			 VALUES (1, 'app-obj', 'other', 'A', 100, 100, 1)`, nil, false,
		},
		{
			// A recreated service principal: new object ID, same appId as the old row.
			"second service principal with the same app_id",
			`INSERT INTO service_principals
			 (tenant_id, object_id, app_id, display_name, classification, first_seen_at, last_seen_at, last_seen_run_id)
			 VALUES (1, 'sp-obj-2', 'app-id', 'SP', 'owned', 100, 100, 1)`, nil, true,
		},
		{
			"unknown classification",
			`INSERT INTO service_principals
			 (tenant_id, object_id, app_id, display_name, classification, first_seen_at, last_seen_at, last_seen_run_id)
			 VALUES (1, 'sp-obj-3', 'x', 'SP', 'mine', 100, 100, 1)`, nil, false,
		},
		{"running run without finished_at", "INSERT INTO sync_runs (tenant_id, started_at, status) VALUES (1, 300, 'running')", nil, true},
		{"running run with finished_at", "INSERT INTO sync_runs (tenant_id, started_at, finished_at, status) VALUES (1, 300, 400, 'running')", nil, false},
		{"finished run without finished_at", "INSERT INTO sync_runs (tenant_id, started_at, status) VALUES (1, 300, 'partial')", nil, false},
		{"unknown run status", "INSERT INTO sync_runs (tenant_id, started_at, finished_at, status) VALUES (1, 300, 400, 'ok')", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTemp(t)
			seed(t, s.db)

			_, err := s.db.ExecContext(t.Context(), tt.query, tt.args...)
			switch {
			case tt.ok && err != nil:
				t.Errorf("insert failed: %v", err)
			case !tt.ok && err == nil:
				t.Error("insert succeeded, want a constraint error")
			case !tt.ok && !strings.Contains(err.Error(), "constraint failed"):
				t.Errorf("insert failed with %v, want a constraint error", err)
			}
		})
	}
}

func TestCredentialKeyIDUniqueWithinParent(t *testing.T) {
	s, _ := openTemp(t)
	seed(t, s.db)

	exec(t, s.db, insertCredential, 1, nil, "k", "secret", 0)
	// The same keyId on a different parent is a different credential.
	exec(t, s.db, insertCredential, nil, 1, "k", "certificate", 0)

	if _, err := s.db.ExecContext(t.Context(), insertCredential, 1, nil, "k", "secret", 0); err == nil {
		t.Error("second credential with the same keyId on the same application was accepted")
	}
}

// Purging a tenant (§4.8) is the only hard delete: it must take everything of that tenant
// with it and nothing else.
func TestDeletingTenantCascades(t *testing.T) {
	s, _ := openTemp(t)
	seed(t, s.db)
	exec(t, s.db, insertCredential, 1, nil, "k1", "secret", 0)
	exec(t, s.db, insertCredential, nil, 1, "k2", "certificate", 1)
	exec(t, s.db, `INSERT INTO owners
		(application_id, object_id, owner_type, display_name, first_seen_at, last_seen_at, last_seen_run_id)
		VALUES (1, 'user-obj', 'user', 'Alice', 100, 100, 1)`)

	// A second tenant that must survive the purge.
	exec(t, s.db, "INSERT INTO tenants (id, entra_tenant_id) VALUES (2, 't2')")
	exec(t, s.db, "INSERT INTO sync_runs (tenant_id, started_at, finished_at, status) VALUES (2, 100, 200, 'complete')")

	exec(t, s.db, "DELETE FROM tenants WHERE id = 1")

	for table, want := range map[string]int{
		"tenants": 1, "sync_runs": 1, "applications": 0,
		"service_principals": 0, "credentials": 0, "owners": 0,
	} {
		var got int
		if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %d rows after purge, want %d", table, got, want)
		}
	}
}
