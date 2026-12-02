package store

import (
	"context"
	"errors"
	"fmt"
)

// ApplicationID is the store's own id for an application row, as opposed to its Graph object
// ID. It is what credentials and owners of the application hang off (see Parent).
type ApplicationID int64

// ApplicationInput is an app registration (Graph `application`) as a sync observed it. Mapping
// from the Graph response is the sync's job (#14).
type ApplicationInput struct {
	ObjectID    string // Graph `id`: the natural key within the tenant
	AppID       string // Graph `appId`, the client ID
	DisplayName string
}

// Arguments: tenant_id, object_id, app_id, display_name, now, run id.
const upsertApplication = `INSERT INTO applications
	(tenant_id, object_id, app_id, display_name, first_seen_at, last_seen_at, last_seen_run_id)
	SELECT $1, $2, $3, $4, $5, $5, $6
	` + runIsRunning + "$6" + `
	ON CONFLICT (tenant_id, object_id) DO UPDATE SET
		app_id = excluded.app_id,
		display_name = excluded.display_name,
		last_seen_at = excluded.last_seen_at,
		last_seen_run_id = excluded.last_seen_run_id,
		deleted_at = NULL
	RETURNING id`

// UpsertApplication records that this run saw the application: a new row the first time,
// otherwise the existing one, updated, marked seen by this run and undeleted. If the run is no
// longer running, it writes nothing and returns ErrRunFinished.
func (r *Run) UpsertApplication(ctx context.Context, in ApplicationInput) (ApplicationID, error) {
	if in.ObjectID == "" {
		return 0, errors.New("upsert application: empty object ID")
	}
	var id ApplicationID
	err := r.store.db.QueryRowContext(ctx, upsertApplication,
		r.tenantID, in.ObjectID, in.AppID, in.DisplayName, r.store.now().Unix(), r.runID,
	).Scan(&id)
	if err = runFinished(err); err != nil {
		return 0, fmt.Errorf("upsert application %s: %w", in.ObjectID, err)
	}
	return id, nil
}
