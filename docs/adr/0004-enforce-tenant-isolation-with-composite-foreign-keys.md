# 0004. Enforce tenant isolation in the inventory schema with composite foreign keys

- Status: Accepted
- Date: 2026-11-29

## Context

The inventory holds every attached tenant in one store ([design.md §4.1](../design.md#41-the-inventory-and-why-it-is-persistent)). A row of one tenant that points at another tenant's object or sync run would mix tenants' data. The soft-delete sweep depends on the same boundary: a complete run soft-deletes the rows *of its tenant* that it didn't see (#40), so a row tied to the wrong tenant or run is either swept by the wrong run or never swept.

In the first draft of the schema (#12), `credentials` and `owners` had no `tenant_id`. Each points at either an application or a service principal, and only that parent knows the tenant. `last_seen_run_id` referenced `sync_runs(id)` alone, so the schema didn't require the run to belong to the row's tenant. The upcoming consumers all work per tenant: the sweep and upserts (#40) and `list` / `check --within` (#19, #20).

The schema is cheap to change now: `00001_init.sql` may be edited in place until v0.1 is tagged.

## Considered options

- **Normalised schema, tenant derived through the parent.** The tenant is stored once, on applications and service principals. Reads by tenant need two `LEFT JOIN`s and a `COALESCE`, the credential and owner sweep needs `OR`-ed subqueries over both parents, and isolation is left to the store code getting every query right. This is the simpler schema, and it was a serious contender.
- **`tenant_id` on every table below `tenants`, with composite foreign keys.** The parent foreign keys become `(application_id, tenant_id)` and `(service_principal_id, tenant_id)`, and the run reference becomes `(last_seen_run_id, tenant_id)`, so the database rejects any row that disagrees with its parent's or run's tenant. The costs are a redundant column, `UNIQUE (id, tenant_id)` on each referenced table (SQLite requires an index on exactly the referenced columns), and index shapes that only make sense with the reasoning behind them.
- **A shared parent table** (`directory_objects`) that applications and service principals extend. Credentials and owners would get one `parent_id`, one unique key and one upsert target. This removes the two-parent shape entirely, but every app or service-principal insert writes two rows and every read gains a join: a larger redesign than the problem needs today.

## Decision

We will enforce tenant isolation in the schema: every table below `tenants` carries `tenant_id`, and every reference to a parent or to a sync run is a composite foreign key that includes it.

- Each referenced table (`sync_runs`, `applications`, `service_principals`) has `UNIQUE (id, tenant_id)`.
- Credentials and owners keep their two nullable parents. SQLite doesn't check a composite foreign key with a NULL column, so only the parent that is set is checked.
- The per-parent unique keys include `tenant_id` (for example `UNIQUE (application_id, tenant_id, key_id)`). It adds nothing to uniqueness, since the parent determines the tenant, but it makes the index match the foreign key exactly. Without it, the query plans showed SQLite finding a deleted application's credentials through the tenant index, so a tenant purge would scan the tenant's credentials once per application.
- The run indexes are `(tenant_id, last_seen_run_id)`, which serve both deleting a run and the per-tenant sweep.
- The store fills in `tenant_id` from the run, so callers don't pass it.

## Consequences

- Cross-tenant references are impossible regardless of the writer. The tests pin this: a credential or owner under another tenant's parent, and a row of each table pointing at another tenant's run, are rejected.
- The sweep is the same single statement on all four observed tables, and credentials can be filtered by tenant without joins.
- Every new table that hangs off a tenant's objects must follow the pattern: `tenant_id`, composite foreign keys, and `UNIQUE (id, tenant_id)` if something references it. That starts with suppressions (#25) and the notification log (#21). The `UNIQUE (id, tenant_id)` constraints look redundant next to the primary key and must not be removed.
- Index shapes matter more than usual: a composite foreign key needs an index that matches it exactly, or SQLite may pick a worse one. Check new foreign keys with `EXPLAIN QUERY PLAN` on the parent delete.
- A violation reports only `FOREIGN KEY constraint failed`, without naming the key.
- Revisit if the pattern makes #21 or #25 noticeably harder, or if index choices on composite keys keep needing manual fixes. The normalised schema is the fallback. Switching is an edit to `00001_init.sql` until v0.1 is tagged, and a migration after that.
