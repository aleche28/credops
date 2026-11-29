package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite/lib"
)

// clock is a settable time source for Store.now.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// advance moves the clock forward, so successive runs get distinguishable timestamps.
func (c *clock) advance() { c.t = c.t.Add(time.Hour) }

// openRunStore opens a temporary store on a fixed clock, with tenants 1 and 2. Creating
// tenants is #11's job, so they are inserted directly.
func openRunStore(t *testing.T) (*Store, *clock) {
	t.Helper()
	s, _ := openTemp(t)
	c := &clock{t: time.Unix(1_000_000, 0)}
	s.now = c.now
	exec(t, s.db, "INSERT INTO tenants (id, entra_tenant_id) VALUES (1, 't1'), (2, 't2')")
	return s, c
}

func startRun(t *testing.T, s *Store, tenantID int64) *Run {
	t.Helper()
	r, err := s.StartRun(t.Context(), tenantID)
	if err != nil {
		t.Fatalf("StartRun(%d) = %v", tenantID, err)
	}
	return r
}

func complete(t *testing.T, r *Run) {
	t.Helper()
	if err := r.Complete(t.Context()); err != nil {
		t.Fatalf("Complete() = %v", err)
	}
}

// inventory is one of each observed object: an application with a secret and an owner, and a
// service principal with a certificate and an owner.
type inventory struct {
	app ApplicationID
	sp  ServicePrincipalID
}

func upsertInventory(t *testing.T, r *Run) inventory {
	t.Helper()
	ctx := t.Context()
	app, err := r.UpsertApplication(ctx, ApplicationInput{ObjectID: "app-obj", AppID: "app-id", DisplayName: "App"})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := r.UpsertServicePrincipal(ctx, ServicePrincipalInput{
		ObjectID: "sp-obj", AppID: "app-id", DisplayName: "SP", Classification: ClassificationOwned,
	})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Unix(2_000_000, 0)
	if err := r.UpsertCredential(ctx, ApplicationParent(app),
		CredentialInput{KeyID: "key-1", Kind: CredentialSecret, EndAt: end}); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertCredential(ctx, ServicePrincipalParent(sp),
		CredentialInput{KeyID: "key-2", Kind: CredentialCertificate, EndAt: end}); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertOwner(ctx, ApplicationParent(app),
		OwnerInput{ObjectID: "user-obj", Type: OwnerUser, DisplayName: "Alice"}); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertOwner(ctx, ServicePrincipalParent(sp),
		OwnerInput{ObjectID: "user-obj", Type: OwnerUser, DisplayName: "Alice"}); err != nil {
		t.Fatal(err)
	}
	return inventory{app: app, sp: sp}
}

// inventoryRows is how many rows upsertInventory puts in each observed table.
var inventoryRows = map[string]int{"applications": 1, "service_principals": 1, "credentials": 2, "owners": 2}

// wantInventoryLive fails the test unless all of tenant 1's inventory is live.
func wantInventoryLive(t *testing.T, db *sql.DB) {
	t.Helper()
	for table, want := range inventoryRows {
		if n := liveRows(t, db, table, 1); n != want {
			t.Errorf("tenant 1 live %s = %d, want %d", table, n, want)
		}
	}
}

// liveRows counts a tenant's rows in table that are not soft-deleted.
func liveRows(t *testing.T, db *sql.DB, table string, tenantID int64) int {
	t.Helper()
	var n int
	err := db.QueryRowContext(t.Context(),
		"SELECT count(*) FROM "+table+" WHERE tenant_id = ? AND deleted_at IS NULL", tenantID).Scan(&n)
	if err != nil {
		t.Fatalf("count live %s: %v", table, err)
	}
	return n
}

type runRow struct {
	tenantID   int64
	startedAt  int64
	finishedAt sql.NullInt64
	status     string
	errMsg     sql.NullString
}

func readRun(t *testing.T, db *sql.DB, runID int64) runRow {
	t.Helper()
	var row runRow
	err := db.QueryRowContext(t.Context(),
		"SELECT tenant_id, started_at, finished_at, status, error_message FROM sync_runs WHERE id = ?",
		runID).Scan(&row.tenantID, &row.startedAt, &row.finishedAt, &row.status, &row.errMsg)
	if err != nil {
		t.Fatalf("read run %d: %v", runID, err)
	}
	return row
}

func TestStartRun(t *testing.T) {
	s, c := openRunStore(t)
	r := startRun(t, s, 1)

	got := readRun(t, s.db, r.runID)
	want := runRow{tenantID: 1, startedAt: c.t.Unix(), status: "running"}
	if got != want {
		t.Errorf("run = %+v, want %+v", got, want)
	}
}

func TestStartRunUnknownTenant(t *testing.T) {
	s, _ := openRunStore(t)
	_, err := s.StartRun(t.Context(), 42)
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY)
}

func TestCompleteRecordsRun(t *testing.T) {
	s, c := openRunStore(t)
	r := startRun(t, s, 1)
	c.advance()
	complete(t, r)

	got := readRun(t, s.db, r.runID)
	if got.status != "complete" || got.finishedAt != (sql.NullInt64{Int64: c.t.Unix(), Valid: true}) || got.errMsg.Valid {
		t.Errorf("run = %+v, want complete, finished at %d, no error message", got, c.t.Unix())
	}
}

func TestFinishRecordsOutcome(t *testing.T) {
	for _, outcome := range []Outcome{OutcomePartial, OutcomeAuthFailed, OutcomeFailed} {
		t.Run(string(outcome), func(t *testing.T) {
			s, c := openRunStore(t)
			r := startRun(t, s, 1)
			c.advance()
			if err := r.Finish(t.Context(), outcome, "boom"); err != nil {
				t.Fatalf("Finish() = %v", err)
			}

			got := readRun(t, s.db, r.runID)
			want := runRow{
				tenantID: 1, startedAt: c.t.Add(-time.Hour).Unix(),
				finishedAt: sql.NullInt64{Int64: c.t.Unix(), Valid: true},
				status:     string(outcome), errMsg: sql.NullString{String: "boom", Valid: true},
			}
			if got != want {
				t.Errorf("run = %+v, want %+v", got, want)
			}
		})
	}
}

func TestFinishRejectsBadArguments(t *testing.T) {
	s, _ := openRunStore(t)
	r := startRun(t, s, 1)

	for _, bad := range []Outcome{"", "complete", "running"} {
		if err := r.Finish(t.Context(), bad, "boom"); err == nil {
			t.Errorf("Finish with outcome %q succeeded", bad)
		}
	}
	if err := r.Finish(t.Context(), OutcomePartial, ""); err == nil {
		t.Error("Finish with an empty message succeeded")
	}
	if got := readRun(t, s.db, r.runID).status; got != "running" {
		t.Errorf("status after rejected Finish = %q, want running", got)
	}
}

// An interrupted sync calls Finish with the context that was just cancelled: the outcome must
// still be recorded, or the run stays running.
func TestFinishAfterCancel(t *testing.T) {
	s, _ := openRunStore(t)
	r := startRun(t, s, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := r.Finish(ctx, OutcomePartial, "interrupted"); err != nil {
		t.Fatalf("Finish() = %v", err)
	}
	if got := readRun(t, s.db, r.runID).status; got != "partial" {
		t.Errorf("status = %q, want partial", got)
	}
}

// A run ends once: ending it again must fail and change nothing, so a late Finish can't turn a
// complete run partial and a second Complete can't sweep again.
func TestRunEndsOnce(t *testing.T) {
	end := map[string]func(context.Context, *Run) error{
		"Complete": func(ctx context.Context, r *Run) error { return r.Complete(ctx) },
		"Finish":   func(ctx context.Context, r *Run) error { return r.Finish(ctx, OutcomeFailed, "boom") },
	}
	for first, endFirst := range end {
		for second, endSecond := range end {
			t.Run(first+" then "+second, func(t *testing.T) {
				s, _ := openRunStore(t)
				r := startRun(t, s, 1)
				if err := endFirst(t.Context(), r); err != nil {
					t.Fatal(err)
				}
				before := readRun(t, s.db, r.runID)

				if err := endSecond(t.Context(), r); !errors.Is(err, ErrRunFinished) {
					t.Errorf("second end = %v, want ErrRunFinished", err)
				}
				if after := readRun(t, s.db, r.runID); after != before {
					t.Errorf("run changed from %+v to %+v", before, after)
				}
			})
		}
	}
}

func TestUpsertUpdatesInPlace(t *testing.T) {
	s, c := openRunStore(t)
	ctx := t.Context()
	firstSeen := c.t.Unix()

	r1 := startRun(t, s, 1)
	first, err := r1.UpsertApplication(ctx, ApplicationInput{ObjectID: "app-obj", AppID: "app-id", DisplayName: "Old"})
	if err != nil {
		t.Fatal(err)
	}
	complete(t, r1)

	c.advance()
	r2 := startRun(t, s, 1)
	second, err := r2.UpsertApplication(ctx, ApplicationInput{ObjectID: "app-obj", AppID: "app-id", DisplayName: "New"})
	if err != nil {
		t.Fatal(err)
	}

	if second != first {
		t.Errorf("second upsert returned id %d, want the same row %d", second, first)
	}
	if n := countRows(t, s.db, "applications"); n != 1 {
		t.Errorf("applications = %d rows, want 1", n)
	}
	var name string
	var gotFirst, gotLast, gotRun int64
	err = s.db.QueryRowContext(ctx,
		"SELECT display_name, first_seen_at, last_seen_at, last_seen_run_id FROM applications WHERE id = ?",
		first).Scan(&name, &gotFirst, &gotLast, &gotRun)
	if err != nil {
		t.Fatal(err)
	}
	if name != "New" || gotFirst != firstSeen || gotLast != c.t.Unix() || gotRun != r2.runID {
		t.Errorf("row = (%q, first %d, last %d, run %d), want (\"New\", first %d, last %d, run %d)",
			name, gotFirst, gotLast, gotRun, firstSeen, c.t.Unix(), r2.runID)
	}
}

// Every observed table upserts on its natural key: a second run seeing the same objects adds
// no rows anywhere.
func TestUpsertNoDuplicates(t *testing.T) {
	s, _ := openRunStore(t)
	r1 := startRun(t, s, 1)
	inv1 := upsertInventory(t, r1)
	complete(t, r1)

	r2 := startRun(t, s, 1)
	inv2 := upsertInventory(t, r2)
	complete(t, r2)

	if inv2 != inv1 {
		t.Errorf("second run's ids %+v, want %+v", inv2, inv1)
	}
	for table, want := range inventoryRows {
		if n := countRows(t, s.db, table); n != want {
			t.Errorf("%s: %d rows after two runs, want %d", table, n, want)
		}
	}
}

func TestUpsertStoresOptionalFieldsAsNull(t *testing.T) {
	s, _ := openRunStore(t)
	ctx := t.Context()
	r := startRun(t, s, 1)
	inv := upsertInventory(t, r) // leaves every optional field empty

	var spOrg, credName, credUsage, credCKI, ownerContact sql.NullString
	var credStart sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT app_owner_organization_id FROM service_principals WHERE id = ?",
		inv.sp).Scan(&spOrg); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx,
		"SELECT display_name, start_at, usage, custom_key_identifier FROM credentials WHERE key_id = 'key-1'",
	).Scan(&credName, &credStart, &credUsage, &credCKI); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT contact FROM owners WHERE application_id = ?",
		inv.app).Scan(&ownerContact); err != nil {
		t.Fatal(err)
	}
	if spOrg.Valid || credName.Valid || credStart.Valid || credUsage.Valid || credCKI.Valid || ownerContact.Valid {
		t.Errorf("empty optional fields stored as values: org=%v name=%v start=%v usage=%v cki=%v contact=%v",
			spOrg, credName, credStart, credUsage, credCKI, ownerContact)
	}
}

func TestUpsertCredentialStoresFields(t *testing.T) {
	s, _ := openRunStore(t)
	r := startRun(t, s, 1)
	sp, err := r.UpsertServicePrincipal(t.Context(), ServicePrincipalInput{
		ObjectID: "sp-obj", AppID: "app-id", DisplayName: "SP", Classification: ClassificationForeign,
	})
	if err != nil {
		t.Fatal(err)
	}
	in := CredentialInput{
		KeyID: "key", Kind: CredentialCertificate, DisplayName: "CN=saml",
		StartAt: time.Unix(500, 0), EndAt: time.Unix(900, 0), Usage: "Sign",
		CustomKeyIdentifier: "dGh1bWI=", IsSAMLSigning: true,
	}
	if err := r.UpsertCredential(t.Context(), ServicePrincipalParent(sp), in); err != nil {
		t.Fatal(err)
	}

	var kind, name, usage, cki string
	var start, end int64
	var saml bool
	err = s.db.QueryRowContext(t.Context(),
		`SELECT kind, display_name, start_at, end_at, usage, custom_key_identifier, is_saml_signing
		FROM credentials WHERE service_principal_id = ?`, sp,
	).Scan(&kind, &name, &start, &end, &usage, &cki, &saml)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "certificate" || name != "CN=saml" || start != 500 || end != 900 || usage != "Sign" ||
		cki != "dGh1bWI=" || !saml {
		t.Errorf("credential = (%s, %s, %d, %d, %s, %s, %t)", kind, name, start, end, usage, cki, saml)
	}
}

func TestUpsertRejectsBadInput(t *testing.T) {
	s, _ := openRunStore(t)
	r := startRun(t, s, 1)
	ctx := t.Context()
	app, err := r.UpsertApplication(ctx, ApplicationInput{ObjectID: "app-obj", AppID: "app-id"})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Unix(2_000_000, 0)

	tests := []struct {
		name string
		err  error
	}{
		{"application without object ID", func() error {
			_, err := r.UpsertApplication(ctx, ApplicationInput{AppID: "x"})
			return err
		}()},
		{"service principal without object ID", func() error {
			_, err := r.UpsertServicePrincipal(ctx, ServicePrincipalInput{AppID: "x", Classification: ClassificationOwned})
			return err
		}()},
		{"credential without key ID", r.UpsertCredential(ctx, ApplicationParent(app),
			CredentialInput{Kind: CredentialSecret, EndAt: end})},
		{"credential without expiry", r.UpsertCredential(ctx, ApplicationParent(app),
			CredentialInput{KeyID: "k", Kind: CredentialSecret})},
		{"credential without parent", r.UpsertCredential(ctx, Parent{},
			CredentialInput{KeyID: "k", Kind: CredentialSecret, EndAt: end})},
		{"owner without object ID", r.UpsertOwner(ctx, ApplicationParent(app),
			OwnerInput{Type: OwnerUser})},
		{"owner without parent", r.UpsertOwner(ctx, Parent{},
			OwnerInput{ObjectID: "u", Type: OwnerUser})},
	}
	for _, tt := range tests {
		if tt.err == nil {
			t.Errorf("%s: succeeded, want an error", tt.name)
		}
	}

	// These get as far as SQLite, so pin which constraint stops them.
	_, err = r.UpsertServicePrincipal(ctx, ServicePrincipalInput{ObjectID: "sp", Classification: "mine"})
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_CHECK)
	err = r.UpsertCredential(ctx, ApplicationParent(42),
		CredentialInput{KeyID: "k", Kind: CredentialSecret, EndAt: end})
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY)

	if n := countRows(t, s.db, "credentials") + countRows(t, s.db, "owners"); n != 0 {
		t.Errorf("%d credential/owner rows written by rejected upserts", n)
	}
}

// Another tenant's run can't attach rows to this tenant's parents: the composite foreign keys
// (ADR-0004) reject it even though the store API takes a bare id.
func TestUpsertUnderAnotherTenantsParent(t *testing.T) {
	s, _ := openRunStore(t)
	r1 := startRun(t, s, 1)
	inv := upsertInventory(t, r1)
	r2 := startRun(t, s, 2)

	err := r2.UpsertCredential(t.Context(), ApplicationParent(inv.app),
		CredentialInput{KeyID: "evil", Kind: CredentialSecret, EndAt: time.Unix(2_000_000, 0)})
	wantSQLiteError(t, err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY)
}

func TestCompleteSweepsUnseen(t *testing.T) {
	s, c := openRunStore(t)
	r1 := startRun(t, s, 1)
	upsertInventory(t, r1)
	complete(t, r1)

	// Run 2 sees nothing: everything vanished, children included.
	c.advance()
	r2 := startRun(t, s, 1)
	complete(t, r2)

	for table := range inventoryRows {
		if n := liveRows(t, s.db, table, 1); n != 0 {
			t.Errorf("%s: %d live rows after a complete run saw none, want 0", table, n)
		}
		var deletedAt int64
		if err := s.db.QueryRowContext(t.Context(),
			"SELECT max(deleted_at) FROM "+table).Scan(&deletedAt); err != nil {
			t.Fatal(err)
		}
		if deletedAt != c.t.Unix() {
			t.Errorf("%s: deleted_at = %d, want the completion time %d", table, deletedAt, c.t.Unix())
		}
	}
}

// Only what the run didn't see goes: the sweep keeps every row the run upserted.
func TestCompleteSweepKeepsSeen(t *testing.T) {
	s, _ := openRunStore(t)
	ctx := t.Context()
	r1 := startRun(t, s, 1)
	inv := upsertInventory(t, r1)
	if _, err := r1.UpsertApplication(ctx, ApplicationInput{ObjectID: "gone", AppID: "gone"}); err != nil {
		t.Fatal(err)
	}
	complete(t, r1)

	r2 := startRun(t, s, 1)
	if got := upsertInventory(t, r2); got != inv {
		t.Fatalf("ids changed: %+v, want %+v", got, inv)
	}
	complete(t, r2)

	if n := liveRows(t, s.db, "applications", 1); n != 1 {
		t.Errorf("live applications = %d, want 1", n)
	}
	var deleted sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		"SELECT deleted_at FROM applications WHERE object_id = 'gone'").Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted.Valid {
		t.Error("the application run 2 didn't see is still live")
	}
	wantInventoryLive(t, s.db)
}

// A run that ends any other way than complete deletes nothing (design.md §4.4).
func TestFinishDoesNotSweep(t *testing.T) {
	for _, outcome := range []Outcome{OutcomePartial, OutcomeAuthFailed, OutcomeFailed} {
		t.Run(string(outcome), func(t *testing.T) {
			s, _ := openRunStore(t)
			r1 := startRun(t, s, 1)
			upsertInventory(t, r1)
			complete(t, r1)

			r2 := startRun(t, s, 1)
			if err := r2.Finish(t.Context(), outcome, "throttled"); err != nil {
				t.Fatal(err)
			}

			wantInventoryLive(t, s.db)
		})
	}
}

// Completing one tenant's run must not touch another tenant's inventory.
func TestSweepIsPerTenant(t *testing.T) {
	s, _ := openRunStore(t)
	r1 := startRun(t, s, 1)
	upsertInventory(t, r1)
	complete(t, r1)

	r2 := startRun(t, s, 2) // a newer run id, in tenant 2, seeing nothing
	complete(t, r2)

	wantInventoryLive(t, s.db)
}

// An object that vanishes and comes back (e.g. restored from the recycle bin) is the same row,
// live again; and a row already swept keeps the time it first went missing.
func TestReappearanceAndDeletionTime(t *testing.T) {
	s, c := openRunStore(t)
	r1 := startRun(t, s, 1)
	inv := upsertInventory(t, r1)
	complete(t, r1)

	c.advance()
	vanishedAt := c.t.Unix()
	complete(t, startRun(t, s, 1)) // sweeps everything

	c.advance()
	complete(t, startRun(t, s, 1)) // sweeps again: deleted_at must not move

	var deletedAt int64
	if err := s.db.QueryRowContext(t.Context(),
		"SELECT deleted_at FROM applications WHERE id = ?", inv.app).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt != vanishedAt {
		t.Errorf("deleted_at = %d after a second sweep, want the first %d", deletedAt, vanishedAt)
	}

	r4 := startRun(t, s, 1)
	if got := upsertInventory(t, r4); got != inv {
		t.Errorf("reappeared objects got ids %+v, want the original %+v", got, inv)
	}
	complete(t, r4)

	for table, want := range inventoryRows {
		if n := countRows(t, s.db, table); n != want {
			t.Errorf("%s: %d rows, want %d (no new rows on reappearance)", table, n, want)
		}
	}
	wantInventoryLive(t, s.db)
}
