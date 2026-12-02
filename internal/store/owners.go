package store

import (
	"context"
	"errors"
	"fmt"
)

// OwnerType is the kind of directory object that owns an application or service principal.
type OwnerType string

const (
	// OwnerUser is a user.
	OwnerUser OwnerType = "user"
	// OwnerServicePrincipal is a service principal.
	OwnerServicePrincipal OwnerType = "service_principal"
)

// OwnerInput is an Entra owner of an application or service principal as a sync observed it.
// Mapping from the Graph response is the sync's job (#15).
type OwnerInput struct {
	ObjectID    string // the owner's directory object ID: the natural key within the parent
	Type        OwnerType
	DisplayName string
	Contact     string // a user's UPN or mail; "" for a service principal
}

// One ON CONFLICT clause per parent; see upsertCredential.
//
// Arguments: tenant_id, application_id, service_principal_id, object_id, owner_type,
// display_name, contact, now, run id.
const upsertOwner = `INSERT INTO owners
	(tenant_id, application_id, service_principal_id, object_id, owner_type, display_name, contact,
	 first_seen_at, last_seen_at, last_seen_run_id)
	SELECT $1, $2, $3, $4, $5, $6, $7, $8, $8, $9
	` + runIsRunning + "$9" + `
	ON CONFLICT (application_id, tenant_id, object_id) DO UPDATE SET ` + ownerUpdates + `
	ON CONFLICT (service_principal_id, tenant_id, object_id) DO UPDATE SET ` + ownerUpdates

const ownerUpdates = `
		owner_type = excluded.owner_type,
		display_name = excluded.display_name,
		contact = excluded.contact,
		last_seen_at = excluded.last_seen_at,
		last_seen_run_id = excluded.last_seen_run_id,
		deleted_at = NULL`

// UpsertOwner records that this run saw the owner on parent: a new row the first time,
// otherwise the existing one, updated, marked seen by this run and undeleted. Upsert the
// parent in this run too, or completing it sweeps the parent and leaves this row live. Only
// the tenant match is enforced. If the run is no longer running, it writes nothing and returns
// ErrRunFinished.
func (r *Run) UpsertOwner(ctx context.Context, parent Parent, in OwnerInput) error {
	if in.ObjectID == "" {
		return errors.New("upsert owner: empty object ID")
	}

	if parent == (Parent{}) {
		return fmt.Errorf("upsert owner %s: no parent", in.ObjectID)
	}

	appID, spID := parent.columns()
	err := wroteOne(r.store.db.ExecContext(ctx, upsertOwner,
		r.tenantID, appID, spID, in.ObjectID, in.Type, in.DisplayName,
		nullString(in.Contact), r.store.now().Unix(), r.runID,
	))
	if err != nil {
		return fmt.Errorf("upsert owner %s: %w", in.ObjectID, err)
	}
	return nil
}
