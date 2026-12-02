package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CredentialKind is the kind of credential: a secret or a certificate.
type CredentialKind string

const (
	// CredentialSecret is a Graph `passwordCredential`.
	CredentialSecret CredentialKind = "secret"
	// CredentialCertificate is a Graph `keyCredential`.
	CredentialCertificate CredentialKind = "certificate"
)

// CredentialInput is a secret or certificate as a sync observed it on its parent. Metadata only:
// there is deliberately no field for the secret text or key material. Mapping from the Graph
// response, SAML signing detection included, is the sync's job (#14, #15).
type CredentialInput struct {
	KeyID               string // Graph `keyId`: the natural key within the parent
	Kind                CredentialKind
	DisplayName         string    // "" when Graph omits it
	StartAt             time.Time // Graph `startDateTime`; zero when Graph omits it
	EndAt               time.Time // Graph `endDateTime`: the expiry; required
	Usage               string    // keyCredential `usage`; "" for secrets
	CustomKeyIdentifier string    // Graph `customKeyIdentifier`, base64; "" when absent
	IsSAMLSigning       bool
}

// A conflict target must name the columns of one unique index exactly, and which index applies
// depends on the parent, hence one ON CONFLICT clause per parent. NULLs are distinct in a
// unique index, so a credential never conflicts through the other parent's.
//
// Arguments: tenant_id, application_id, service_principal_id, key_id, kind, display_name,
// start_at, end_at, usage, custom_key_identifier, is_saml_signing, now, run id.
const upsertCredential = `INSERT INTO credentials
	(tenant_id, application_id, service_principal_id, key_id, kind, display_name, start_at, end_at,
	 usage, custom_key_identifier, is_saml_signing, first_seen_at, last_seen_at, last_seen_run_id)
	SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12, $13
	` + runIsRunning + "$13" + `
	ON CONFLICT (application_id, tenant_id, key_id) DO UPDATE SET ` + credentialUpdates + `
	ON CONFLICT (service_principal_id, tenant_id, key_id) DO UPDATE SET ` + credentialUpdates

const credentialUpdates = //nolint:gosec // G101: SQL column names, not a credential value
`
		kind = excluded.kind,
		display_name = excluded.display_name,
		start_at = excluded.start_at,
		end_at = excluded.end_at,
		usage = excluded.usage,
		custom_key_identifier = excluded.custom_key_identifier,
		is_saml_signing = excluded.is_saml_signing,
		last_seen_at = excluded.last_seen_at,
		last_seen_run_id = excluded.last_seen_run_id,
		deleted_at = NULL`

// UpsertCredential records that this run saw the credential on parent: a new row the first
// time, otherwise the existing one, updated, marked seen by this run and undeleted. Upsert the
// parent in this run too, or completing it sweeps the parent and leaves this row live. Only
// the tenant match is enforced. If the run is no longer running, it writes nothing and returns
// ErrRunFinished.
func (r *Run) UpsertCredential(ctx context.Context, parent Parent, in CredentialInput) error {
	if in.KeyID == "" {
		return errors.New("upsert credential: empty key ID")
	}
	// A zero end_at would store year 1 and look long expired.
	if in.EndAt.IsZero() {
		return fmt.Errorf("upsert credential %s: no expiry", in.KeyID)
	}

	if parent == (Parent{}) {
		return fmt.Errorf("upsert credential %s: no parent", in.KeyID)
	}

	appID, spID := parent.columns()
	err := wroteOne(r.store.db.ExecContext(ctx, upsertCredential,
		r.tenantID, appID, spID, in.KeyID, in.Kind, nullString(in.DisplayName),
		nullTime(in.StartAt), in.EndAt.Unix(), nullString(in.Usage),
		nullString(in.CustomKeyIdentifier), in.IsSAMLSigning, r.store.now().Unix(), r.runID,
	))
	if err != nil {
		return fmt.Errorf("upsert credential %s: %w", in.KeyID, err)
	}
	return nil
}
