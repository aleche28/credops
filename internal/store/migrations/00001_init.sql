-- Inventory schema (#12, design.md §4.1).
--
-- Until v0.1 is tagged this file may be edited in place; after that, every schema change is a
-- new migration. Suppressions (#25) and the notification log (#21) add their tables here.
--
-- Conventions:
-- - `id` is a surrogate key. Identifiers that come from Entra/Graph keep a descriptive name
--   (`entra_tenant_id`, `object_id`, `app_id`, `key_id`) so they never get confused with
--   foreign keys to our own rows (`tenant_id`, `application_id`, ...).
-- - Times are INTEGER Unix seconds, UTC, converted at the store boundary.
-- - Metadata only: no credential values (secret text, private or public key material), ever.
-- - Column definitions come first and table constraints last: SQLite requires that order.
--
-- Tenant isolation is enforced by the schema, not left to the writers: every table below
-- tenants carries tenant_id, and every reference to a parent or to a sync run is a composite
-- foreign key that includes it, so a row can never point at another tenant's parent or run.
-- SQLite needs an index on exactly the referenced columns, hence the UNIQUE (id, tenant_id) on
-- each referenced table, redundant as it looks next to the primary key. A composite key with a
-- NULL column isn't checked, which is what lets credentials and owners have two nullable parents.
--
-- Soft delete: rows that mirror something a sync observes in Graph (applications,
-- service_principals, credentials, owners) are never removed by a sync. Each carries:
--   first_seen_at     set on insert, never changed
--   last_seen_at      last time a sync saw it, for display
--   last_seen_run_id  the run that last saw it, used by the sweep
--   deleted_at        NULL while present; set by the sweep
-- An upsert sets last_seen_* and clears deleted_at, so an object that reappears (e.g. restored
-- from the Entra recycle bin) is the same row. Only a run that finishes `complete` sweeps:
-- every row of the tenant whose last_seen_run_id is older than that run gets deleted_at. The
-- sweep is per run, not per collection pass: a partial run deletes nothing.
--
-- Hard deletes happen only when a tenant is purged (§4.8): ON DELETE CASCADE from tenants
-- removes everything that belongs to it.

-- +goose Up

-- A tenant attached to credops. A row here means "attached"; detach is not modelled yet (#32).
CREATE TABLE tenants (
    id INTEGER PRIMARY KEY,
    entra_tenant_id TEXT NOT NULL UNIQUE, -- the Entra directory (tenant) ID, a GUID
    display_name TEXT NULL
) STRICT;

-- One collection pass over a tenant. The per-tenant sync status (§4.4, #16) is read from here:
-- "never ran", "ran but auth failed" and "ran cleanly" must stay distinguishable.
CREATE TABLE sync_runs (
    id INTEGER PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    started_at INTEGER NOT NULL,
    finished_at INTEGER NULL, -- NULL exactly while status is 'running'
    status TEXT NOT NULL CHECK (status IN ('running', 'complete', 'partial', 'auth_failed', 'failed')),
    error_message TEXT NULL, -- why a run ended partial/auth_failed/failed, shown by `status` (#18)
    CHECK ((status = 'running') = (finished_at IS NULL)),
    UNIQUE (id, tenant_id), -- target of the composite last_seen_run foreign keys
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE
) STRICT;

-- "Last successful sync per tenant" (§4.4) and "latest run" lookups.
CREATE INDEX sync_runs_tenant_started ON sync_runs (tenant_id, started_at);

-- Enforce the rule "only one running sync per tenant"
CREATE UNIQUE INDEX sync_runs_one_running ON sync_runs (tenant_id) WHERE status = 'running';

-- An app registration (Graph `application`) in a tenant.
CREATE TABLE applications (
    id INTEGER PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    object_id TEXT NOT NULL, -- Graph `id`: identifies this object within the tenant
    app_id TEXT NOT NULL, -- Graph `appId`, the client ID; links the app to its service principals
    display_name TEXT NOT NULL,
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_seen_run_id INTEGER NOT NULL,
    deleted_at INTEGER NULL,
    UNIQUE (tenant_id, object_id),
    UNIQUE (id, tenant_id), -- target of the composite parent foreign keys
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE,
    FOREIGN KEY (last_seen_run_id, tenant_id) REFERENCES sync_runs(id, tenant_id)
) STRICT;

-- The *_tenant_last_seen_run indexes serve both the foreign key to sync_runs (without them,
-- deleting a run, as a tenant purge does for all of its runs, scans the table once per run) and
-- the per-tenant sweep.
CREATE INDEX applications_tenant_last_seen_run ON applications (tenant_id, last_seen_run_id);

-- Lookup by client ID: the app behind an owned service principal, and credops' own
-- registration for the self-credential alert (#26). Not UNIQUE: see service_principals.
CREATE INDEX applications_tenant_app_id ON applications (tenant_id, app_id);

-- A service principal (Graph `servicePrincipal`, "Enterprise application" in the portal).
-- Owned: the local SP of an app registered in this tenant; its credentials are ours to rotate.
-- Foreign: the local footprint of a third-party multi-tenant app; the publisher rotates (§4.2).
CREATE TABLE service_principals (
    id INTEGER PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    object_id TEXT NOT NULL, -- Graph `id`
    app_id TEXT NOT NULL, -- Graph `appId`; repeats across tenants for a foreign app
    display_name TEXT NOT NULL,
    app_owner_organization_id TEXT NULL, -- Graph `appOwnerOrganizationId`: the tenant that registered the app; nullable in Graph
    classification TEXT NOT NULL CHECK (classification IN ('owned', 'foreign')), -- 'owned' when app_owner_organization_id is this tenant, otherwise 'foreign' (including NULL)
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_seen_run_id INTEGER NOT NULL,
    deleted_at INTEGER NULL,
    -- No UNIQUE on (tenant_id, app_id): a deleted and recreated SP gets a new object_id but the
    -- same app_id, and the soft-deleted row still holds the old one.
    UNIQUE (tenant_id, object_id),
    UNIQUE (id, tenant_id), -- target of the composite parent foreign keys
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE,
    FOREIGN KEY (last_seen_run_id, tenant_id) REFERENCES sync_runs(id, tenant_id)
) STRICT;

CREATE INDEX service_principals_tenant_app_id ON service_principals (tenant_id, app_id);
CREATE INDEX service_principals_tenant_last_seen_run ON service_principals (tenant_id, last_seen_run_id);

-- A secret (Graph `passwordCredential`) or certificate (Graph `keyCredential`) on exactly one
-- application or service principal. Metadata only.
CREATE TABLE credentials (
    id INTEGER PRIMARY KEY,
    tenant_id INTEGER NOT NULL, -- the parent's tenant; the composite foreign keys keep them equal
    application_id INTEGER NULL, -- set when the credential is on an app registration, NULL otherwise
    service_principal_id INTEGER NULL, -- set when the credential is on a service principal, NULL otherwise
    key_id TEXT NOT NULL, -- Graph `keyId`: the credential's stable identifier within its parent
    kind TEXT NOT NULL CHECK (kind IN ('secret', 'certificate')), -- passwordCredential / keyCredential
    display_name TEXT NULL,
    start_at INTEGER NULL, -- Graph `startDateTime`
    end_at INTEGER NOT NULL, -- Graph `endDateTime`: the expiry every threshold is measured against
    usage TEXT NULL, -- Graph keyCredential `usage` ('Sign' / 'Verify'); NULL for secrets
    custom_key_identifier TEXT NULL, -- Graph `customKeyIdentifier`, base64; for certificates usually the SHA-1 thumbprint
    is_saml_signing INTEGER NOT NULL DEFAULT 0 CHECK (is_saml_signing IN (0, 1)), -- a SAML token-signing certificate (§4.2); detection is #15's
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_seen_run_id INTEGER NOT NULL,
    deleted_at INTEGER NULL,
    CHECK ((application_id IS NULL) <> (service_principal_id IS NULL)),
    CHECK (is_saml_signing = 0 OR (kind = 'certificate' AND service_principal_id IS NOT NULL)),
    -- tenant_id adds nothing to uniqueness (the parent determines it), but with it these indexes
    -- match the parent foreign keys exactly, so deleting a parent finds its rows through them.
    UNIQUE (application_id, tenant_id, key_id),
    UNIQUE (service_principal_id, tenant_id, key_id),
    -- No separate foreign key to tenants: the parent's implies it, and a purge reaches these
    -- rows by cascading through the parent.
    FOREIGN KEY (application_id, tenant_id) REFERENCES applications(id, tenant_id) ON DELETE CASCADE,
    FOREIGN KEY (service_principal_id, tenant_id) REFERENCES service_principals(id, tenant_id) ON DELETE CASCADE,
    FOREIGN KEY (last_seen_run_id, tenant_id) REFERENCES sync_runs(id, tenant_id)
) STRICT;

-- `list --within` / `check --within` (#19, #20) scan live credentials by expiry.
CREATE INDEX credentials_live_end_at ON credentials (end_at) WHERE deleted_at IS NULL;
CREATE INDEX credentials_tenant_last_seen_run ON credentials (tenant_id, last_seen_run_id);

-- An Entra owner (Graph `owners`) of an application or service principal, as a snapshot taken
-- at sync time. Used for routing later (§4.12, M4); often empty or stale in practice. Distinct
-- from owned/foreign, which is about which tenant registered the app, not which people own it.
CREATE TABLE owners (
    id INTEGER PRIMARY KEY,
    tenant_id INTEGER NOT NULL, -- the parent's tenant; the composite foreign keys keep them equal
    application_id INTEGER NULL, -- set when this row is an owner of an app registration, NULL otherwise
    service_principal_id INTEGER NULL, -- set when this row is an owner of a service principal, NULL otherwise
    object_id TEXT NOT NULL, -- the owner's directory object ID
    owner_type TEXT NOT NULL CHECK (owner_type IN ('user', 'service_principal')),
    display_name TEXT NOT NULL,
    contact TEXT NULL, -- a user's UPN or mail; NULL for a service principal
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_seen_run_id INTEGER NOT NULL,
    deleted_at INTEGER NULL,
    CHECK ((application_id IS NULL) <> (service_principal_id IS NULL)),
    -- tenant_id in these keys: see credentials.
    UNIQUE (application_id, tenant_id, object_id),
    UNIQUE (service_principal_id, tenant_id, object_id),
    -- No separate foreign key to tenants: the parent's implies it, and a purge reaches these
    -- rows by cascading through the parent.
    FOREIGN KEY (application_id, tenant_id) REFERENCES applications(id, tenant_id) ON DELETE CASCADE,
    FOREIGN KEY (service_principal_id, tenant_id) REFERENCES service_principals(id, tenant_id) ON DELETE CASCADE,
    FOREIGN KEY (last_seen_run_id, tenant_id) REFERENCES sync_runs(id, tenant_id)
) STRICT;

CREATE INDEX owners_tenant_last_seen_run ON owners (tenant_id, last_seen_run_id);

-- +goose Down

DROP TABLE owners;
DROP TABLE credentials;
DROP TABLE service_principals;
DROP TABLE applications;
DROP TABLE sync_runs;
DROP TABLE tenants;
