package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Run identifies a sync run on a tenant
type Run struct {
	store    *Store
	tenantID int64
	runID    int64
}

// Outcome describes the final state of a run, excluding success. Its value is the sync_runs
// status it is stored as.
type Outcome string

// The ways a run can end other than completing.
const (
	OutcomePartial    Outcome = "partial"
	OutcomeAuthFailed Outcome = "auth_failed"
	OutcomeFailed     Outcome = "failed"
)

// The statuses that aren't an Outcome.
const (
	statusRunning  = "running"
	statusComplete = "complete"
)

// supersededMsg is the error message of a run that StartRun ended because it was still running.
const supersededMsg = "still running when a newer run started (process crashed or overlapping sync)"

// runIsRunning is the tail of every upsert's SELECT: the statement's run-id placeholder is
// appended to it. No row means no insert and no update, so only a running run can write to its
// tenant's inventory; the sweep and the one-running-run index (#42) rely on that.
const runIsRunning = "FROM sync_runs WHERE status = 'running' AND id = "

// ErrRunFinished is returned when ending, or upserting through, a run that is no longer
// running: it completed, finished, or a newer run of its tenant superseded it.
var ErrRunFinished = errors.New("run is not running (already finished?)")

// StartRun creates a new sync run with a unique id and marks it 'running'. A tenant has at
// most one running run, and only that run can write to its inventory: if one is still running,
// StartRun ends it as failed in the same transaction. The store can't tell a crashed run from a
// live one, so a live one loses too; its next upsert or end returns ErrRunFinished. Keeping two
// syncs of a tenant from overlapping in the first place is the lease's job (design.md §4.6).
func (s *Store) StartRun(ctx context.Context, tenantID int64) (*Run, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // after Commit it's a no-op returning sql.ErrTxDone

	now := s.now().Unix()

	// First, or the insert would hit sync_runs_one_running. 'running' is a literal so the
	// planner can use that partial index: it can't prove a bound parameter matches its WHERE.
	endStale := `UPDATE sync_runs
		SET status = $1, finished_at = $2, error_message = $3
		WHERE tenant_id = $4 AND status = 'running'`
	if _, err := tx.ExecContext(ctx, endStale,
		string(OutcomeFailed), now, supersededMsg, tenantID); err != nil {
		return nil, fmt.Errorf("start run: end stale run: %w", err)
	}

	insert := `INSERT INTO sync_runs (tenant_id, started_at, status)
		VALUES ($1, $2, $3) RETURNING id`
	var runID int64
	if err := tx.QueryRowContext(ctx, insert, tenantID, now, statusRunning).Scan(&runID); err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}
	return &Run{store: s, tenantID: tenantID, runID: runID}, nil
}

// sweepSet is the part of the sweep every observed table shares.
const sweepSet = ` SET deleted_at = $1
	WHERE tenant_id = $2 AND last_seen_run_id < $3 AND deleted_at IS NULL`

// sweepStatements soft-delete, in each observed table, every live row of a tenant that a
// completing run did not see. Arguments: now, tenant_id, the completing run's id.
//
// Runs of a tenant can't overlap in the inventory: only its single running run can upsert (see
// StartRun), so last_seen_run_id is only ever raised to the newest run, and a superseded run
// can neither write nor complete. "Not seen" is last_seen_run_id < run as a second line of
// defence. Run ids only grow within a tenant: SQLite reuses a rowid only after the highest row
// is deleted, which happens only when its whole tenant is purged.
//
// deleted_at IS NULL keeps the time an object first went missing. Order doesn't matter: a
// soft delete cascades nothing, and the children of a vanished parent weren't seen either.
var sweepStatements = [...]string{
	"UPDATE applications" + sweepSet,
	"UPDATE service_principals" + sweepSet,
	"UPDATE credentials" + sweepSet,
	"UPDATE owners" + sweepSet,
}

// Complete should be called to finalize a run that saw every object of its tenant. In the same
// transaction it sweeps: every row of the tenant this run didn't see is soft-deleted. It is the
// only way to sweep, so a partial pass can never delete anything (design.md §4.4).
func (r *Run) Complete(ctx context.Context) error {
	tx, err := r.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("complete run %d: %w", r.runID, err)
	}
	defer func() { _ = tx.Rollback() }() // after Commit it's a no-op returning sql.ErrTxDone

	now := r.store.now().Unix()

	// End the run first: if it has already ended, return before sweeping.
	if err := r.end(ctx, tx, statusComplete, now, sql.NullString{}); err != nil {
		return fmt.Errorf("complete run %d: %w", r.runID, err)
	}

	for _, sweep := range sweepStatements {
		if _, err := tx.ExecContext(ctx, sweep, now, r.tenantID, r.runID); err != nil {
			return fmt.Errorf("complete run %d: sweep: %w", r.runID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("complete run %d: %w", r.runID, err)
	}
	return nil
}

// Finish should be called to finalize a run that did not complete successfully, passing the
// outcome and the error message. It records them even if ctx is already cancelled, as it
// usually is when a sync was interrupted.
func (r *Run) Finish(ctx context.Context, outcome Outcome, msg string) error {
	switch outcome {
	case OutcomePartial, OutcomeAuthFailed, OutcomeFailed:
	default:
		return fmt.Errorf("finish run %d: invalid outcome %q", r.runID, outcome)
	}
	if msg == "" {
		return fmt.Errorf("finish run %d: empty error message", r.runID)
	}

	// The driver's busy_timeout still bounds the wait for the write lock.
	ctx = context.WithoutCancel(ctx)
	if err := r.end(ctx, r.store.db, string(outcome), r.store.now().Unix(), nullString(msg)); err != nil {
		return fmt.Errorf("finish run %d: %w", r.runID, err)
	}
	return nil
}

// wroteOne turns the result of a statement guarded by its run's status into ErrRunFinished
// when it changed no row. Pass ExecContext's results straight through.
func wroteOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRunFinished
	}
	return nil
}

// runFinished is wroteOne for a guarded statement that RETURNING rows: no row is no write.
func runFinished(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRunFinished
	}
	return err
}

// execer is what *sql.DB and *sql.Tx share, so a run can end inside or outside a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// end moves the run from running to status. A run ends once: if it is no longer running, end
// changes nothing and returns ErrRunFinished.
func (r *Run) end(ctx context.Context, db execer, status string, finishedAt int64, errMsg sql.NullString) error {
	return wroteOne(db.ExecContext(ctx, `UPDATE sync_runs
		SET status = $1, finished_at = $2, error_message = $3
		WHERE id = $4 AND status = $5`,
		status, finishedAt, errMsg, r.runID, statusRunning))
}
