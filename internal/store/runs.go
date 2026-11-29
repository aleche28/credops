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

// ErrRunFinished is returned when ending a run that has already been completed or finished.
var ErrRunFinished = errors.New("run is not running (already finished?)")

// StartRun creates a new sync run with a unique id and marks it 'running'
func (s *Store) StartRun(ctx context.Context, tenantID int64) (*Run, error) {
	query := `INSERT INTO sync_runs (tenant_id, started_at, status)
		VALUES ($1, $2, $3) RETURNING id;`
	row := s.db.QueryRowContext(ctx, query, tenantID, s.now().Unix(), statusRunning)
	var runID int64
	err := row.Scan(&runID)
	if err != nil {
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
// "Not seen" is last_seen_run_id < run rather than <>, so completing a run leaves alone the
// rows a newer run has stamped. That doesn't make overlapping runs safe: an older run's upsert
// lowers the stamp again, and the newer run then sweeps a row it saw. Preventing overlap is
// the lease's job (design.md §4.6). Run ids only grow within a tenant: SQLite reuses a rowid
// only after the highest row is deleted, which happens only when its whole tenant is purged.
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

// execer is what *sql.DB and *sql.Tx share, so a run can end inside or outside a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// end moves the run from running to status. A run ends once: if it is no longer running, end
// changes nothing and returns ErrRunFinished.
func (r *Run) end(ctx context.Context, db execer, status string, finishedAt int64, errMsg sql.NullString) error {
	res, err := db.ExecContext(ctx, `UPDATE sync_runs
		SET status = $1, finished_at = $2, error_message = $3
		WHERE id = $4 AND status = $5`,
		status, finishedAt, errMsg, r.runID, statusRunning)
	if err != nil {
		return err
	}
	updated, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if updated != 1 {
		return ErrRunFinished
	}
	return nil
}
