package store

import (
	"context"
	"errors"
	"fmt"
)

// ServicePrincipalID is the store's own id for a service principal row, as opposed to its
// Graph object ID. It is what credentials and owners of the service principal hang off (see
// Parent).
type ServicePrincipalID int64

// Classification says whose credentials a service principal's are to rotate (design.md §4.2).
type Classification string

const (
	// ClassificationOwned is the local service principal of an app registered in this tenant.
	ClassificationOwned Classification = "owned"
	// ClassificationForeign is the local footprint of a third-party multi-tenant app.
	ClassificationForeign Classification = "foreign"
)

// ServicePrincipalInput is a service principal (Graph `servicePrincipal`) as a sync observed
// it. Mapping from the Graph response, classification included, is the sync's job (#15).
type ServicePrincipalInput struct {
	ObjectID               string // Graph `id`: the natural key within the tenant
	AppID                  string // Graph `appId`
	DisplayName            string
	AppOwnerOrganizationID string // Graph `appOwnerOrganizationId`; "" when Graph omits it
	Classification         Classification
}

// Arguments: tenant_id, object_id, app_id, display_name, app_owner_organization_id,
// classification, now, run id.
const upsertServicePrincipal = `INSERT INTO service_principals
	(tenant_id, object_id, app_id, display_name, app_owner_organization_id, classification,
	 first_seen_at, last_seen_at, last_seen_run_id)
	SELECT $1, $2, $3, $4, $5, $6, $7, $7, $8
	` + runIsRunning + "$8" + `
	ON CONFLICT (tenant_id, object_id) DO UPDATE SET
		app_id = excluded.app_id,
		display_name = excluded.display_name,
		app_owner_organization_id = excluded.app_owner_organization_id,
		classification = excluded.classification,
		last_seen_at = excluded.last_seen_at,
		last_seen_run_id = excluded.last_seen_run_id,
		deleted_at = NULL
	RETURNING id`

// UpsertServicePrincipal records that this run saw the service principal: a new row the first
// time, otherwise the existing one, updated, marked seen by this run and undeleted. If the run
// is no longer running, it writes nothing and returns ErrRunFinished.
func (r *Run) UpsertServicePrincipal(ctx context.Context, in ServicePrincipalInput) (ServicePrincipalID, error) {
	if in.ObjectID == "" {
		return 0, errors.New("upsert service principal: empty object ID")
	}
	var id ServicePrincipalID
	err := r.store.db.QueryRowContext(ctx, upsertServicePrincipal,
		r.tenantID, in.ObjectID, in.AppID, in.DisplayName, nullString(in.AppOwnerOrganizationID),
		in.Classification, r.store.now().Unix(), r.runID,
	).Scan(&id)
	if err = runFinished(err); err != nil {
		return 0, fmt.Errorf("upsert service principal %s: %w", in.ObjectID, err)
	}
	return id, nil
}
