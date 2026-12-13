# Architecture decision records

An ADR records one decision: the context, the options we considered, what we chose and what follows from it. [design.md](../design.md) describes the current design; the ADRs explain why it looks that way.

**Rules**

- Copy [template.md](template.md) to `NNNN-kebab-title.md` with the next free number.
- ADRs are append-only. To change a decision, write a new ADR with `Supersedes: ADR-NNNN`, and only update the old one's status to `Superseded` with a `Superseded by: ADR-NNNN` line.
- Statuses: `Proposed`, `Accepted`, `Rejected`, `Deprecated`, `Superseded`.
- Don't edit the table below by hand: run `python3 scripts/check_docs.py --write`.

<!-- adr-index:start -->
| ADR | Title | Status | Date |
| --- | ----- | ------ | ---- |
| [0001](0001-record-architecture-decisions.md) | Record architecture decisions as ADRs | Accepted | 2026-11-26 |
| [0002](0002-use-go-and-cobra-for-the-cli.md) | Use Go for the implementation and cobra for the CLI | Accepted | 2026-11-26 |
| [0003](0003-use-sqlite-via-modernc-for-the-embedded-store.md) | Use SQLite via modernc.org/sqlite for the embedded store, with goose migrations | Accepted | 2026-11-27 |
| [0004](0004-enforce-tenant-isolation-with-composite-foreign-keys.md) | Enforce tenant isolation in the inventory schema with composite foreign keys | Accepted | 2026-11-29 |
| [0005](0005-use-a-hand-edited-yaml-file-for-configuration.md) | Use a hand-edited YAML file for configuration, referencing credentials and never containing them | Accepted | 2026-12-04 |
| [0006](0006-request-application-read-all-and-user-readbasic-all-for-the-read-only-sync.md) | Request Application.Read.All and User.ReadBasic.All for the read-only sync, and delegated Application.ReadWrite.All only for management | Accepted | 2026-12-11 |
| [0007](0007-ship-full-sync-only-in-m1-and-defer-delta-queries.md) | Ship full sync only in M1, and defer the delta-query decision past the MVP | Accepted | 2026-12-12 |
| [0008](0008-use-azidentity-for-app-only-tokens-reading-pem-and-pfx-certificates.md) | Use azidentity for app-only Graph tokens, reading PEM and PFX certificates | Accepted | 2026-12-12 |
| [0009](0009-keep-the-embedded-store-in-the-user-data-directory-overridable-in-config.md) | Keep the embedded store in the user data directory, overridable by a store key in the configuration file | Accepted | 2026-12-13 |
| [0010](0010-attach-tenants-with-tenant-attach-and-record-the-last-authentication-result.md) | Attach tenants with `credops tenant attach`, recording credops' own identity and its last authentication result per tenant | Accepted | 2026-12-13 |
<!-- adr-index:end -->
