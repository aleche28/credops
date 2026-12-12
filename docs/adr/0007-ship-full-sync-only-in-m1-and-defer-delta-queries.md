# 0007. Ship full sync only in M1, and defer the delta-query decision past the MVP

- Status: Accepted
- Date: 2026-12-12

## Context

[design.md §4.16](../design.md#416-operating-at-scale) plans frequent, cheap incremental sync passes plus a periodic full reconcile that catches deletions and drift. Open question [§7.2](../design.md#7-open-questions) (#5) asks whether Microsoft Graph offers delta (change tracking) queries for applications and service principals, with what caveats, and whether M1 uses them. #5 was in M1, and #14 (collect applications) depended on it.

The design needs a full sync whether or not incremental passes are added: the full reconcile in §4.16 is that pass, and #14 already specifies it (paging with `$select`, upserting by key ID, soft-deleting only after a complete pass, backing off on throttling and recording partial passes). Incremental passes would make syncs cheaper. They don't change what the tool does or what it reports.

[§8](../design.md#8-milestones) defines M1 as the minimum useful tool. Moving work between milestones needs an ADR.

## Considered options

- **Decide on delta queries in M1**: settle #5 against current Graph documentation before #14, and possibly build incremental passes in M1. M1 then needs research and a second sync path (delta tokens and their expiry, folding change records into the inventory) on top of the full sync it needs anyway.
- **Full sync only in M1; decide on delta queries later**: M1 builds only the full sync. #5 moves to "Later" and is answered when sync cost matters.

## Decision

We will ship **full sync only** in M1. Every M1 sync is a complete pass over applications and service principals, as #14 and #15 describe. The delta-query decision (#5, §7.2) moves from M1 to **Later**, and #14 no longer depends on it.

This ADR doesn't answer §7.2: it doesn't say whether Graph supports delta queries for these objects, or whether credops will use them. A later ADR decides that.

## Consequences

- M1 has one sync path to build and test. #14 can start without #5.
- Each sync reads the whole tenant, which costs more Graph requests per run than incremental passes would. Throttling handling, request shaping and partial-pass recording (§4.4, §4.16) still apply, and they're already in #14.
- Incremental sync becomes an optimisation on top of a full sync that already works. Whoever answers #5 must keep the full reconcile and fit within the permissions in [ADR-0006](0006-request-application-read-all-and-user-readbasic-all-for-the-read-only-sync.md).
- Revisit (pull #5 into a milestone) when full syncs are too slow or are throttled too often at the target scale of thousands of applications across many tenants.
