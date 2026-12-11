# 0006. Request Application.Read.All and User.ReadBasic.All for the read-only sync, and delegated Application.ReadWrite.All only for management

- Status: Accepted
- Date: 2026-12-11

## Context

Each tenant has one app registration for credops ([design.md §4.3](../design.md#43-authentication-and-permissions)). It carries two kinds of permission: read-only application (app-only) permissions for the unattended sync, and delegated permissions for interactive management, so that a write runs as the operator. Open question [§7.1](../design.md#7-open-questions) (#4) asks for the exact scope names, confirmed against current Microsoft Graph documentation.

What the M1 sync reads (#14, #15):

- applications and service principals, with their `passwordCredentials` and `keyCredentials`, which include SAML signing certificates;
- the owners of each, for routing later ([§4.12](../design.md#412-ownership-and-routing)). The `owners` table stores the owner's object ID, a `display_name` that is `NOT NULL`, and a user's UPN or mail as `contact` (`internal/store/migrations/00001_init.sql`);
- credops' own application and credentials, for the self-credential alert ([§4.5](../design.md#45-the-self-credential-alert)).

Constraints:

- Least privilege ([§6](../design.md#6-cross-cutting-concerns)). This is an open-source tool asking for tenant-wide read access to an identity system, and an administrator has to be able to audit every scope.
- One administrator approval per tenant is *the* adoption barrier ([§4.14](../design.md#414-tenant-onboarding-flow)), so M1 should ask for everything it needs at once, and nothing more.
- No app-only write ([§5](../design.md#5-alternatives-considered)).

What the documentation says (Microsoft Graph v1.0, read 2026-12-11):

- [List applications](https://learn.microsoft.com/en-us/graph/api/application-list?view=graph-rest-1.0), [get application](https://learn.microsoft.com/en-us/graph/api/application-get?view=graph-rest-1.0), [list service principals](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-list?view=graph-rest-1.0), and list owners of an [application](https://learn.microsoft.com/en-us/graph/api/application-list-owners?view=graph-rest-1.0) or a [service principal](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-list-owners?view=graph-rest-1.0) all name `Application.Read.All` as the least privileged application permission.
- Owners are a `directoryObject` collection. The owners pages say that if the caller "doesn't have permission to read a certain resource type, members of that type are returned but with limited information", and their example shows a user owner with `displayName`, `mail` and `userPrincipalName` all `null`. So with `Application.Read.All` alone, a user owner comes back as an ID only. A service principal owner is covered by `Application.Read.All` itself.
- The [permissions overview](https://learn.microsoft.com/en-us/graph/permissions-overview) names `User.ReadBasic.All` as the least privileged permission for reading the basic properties of users in such a collection, and `Directory.Read.All` as the alternative that reads all properties of all member types.
- The [permissions reference](https://learn.microsoft.com/en-us/graph/permissions-reference) lists `User.ReadBasic.All` as both an application and a delegated permission. The application form needs admin consent, and the basic profile it allows is limited to `displayName`, `givenName`, `id`, `mail`, `photo`, `securityIdentifier`, `surname` and `userPrincipalName`. The [list users](https://learn.microsoft.com/en-us/graph/api/user-list?view=graph-rest-1.0) and [get user](https://learn.microsoft.com/en-us/graph/api/user-get?view=graph-rest-1.0) pages don't list it under Application. credops never calls `/users`, but this inconsistency is why the decision needs a tenant check (see Consequences).
- Every credential write that management needs ([application addPassword](https://learn.microsoft.com/en-us/graph/api/application-addpassword?view=graph-rest-1.0), [removePassword](https://learn.microsoft.com/en-us/graph/api/application-removepassword?view=graph-rest-1.0), [addKey](https://learn.microsoft.com/en-us/graph/api/application-addkey?view=graph-rest-1.0), [removeKey](https://learn.microsoft.com/en-us/graph/api/application-removekey?view=graph-rest-1.0), [update](https://learn.microsoft.com/en-us/graph/api/application-update?view=graph-rest-1.0), [service principal addPassword](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-addpassword?view=graph-rest-1.0), [update](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-update?view=graph-rest-1.0) and [addTokenSigningCertificate](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-addtokensigningcertificate?view=graph-rest-1.0)) names `Application.ReadWrite.All` as the least privileged delegated permission. `Application.ReadWrite.OwnedBy` exists only as an application permission.
- A delegated call also needs the signed-in user to hold a role that allows it. For the add and remove password and key methods, that is a member with default user permissions or an Application Developer for applications they own, or a Cloud Application Administrator or Application Administrator. Updating a multitenant application's service principal needs Application Administrator or Cloud Application Administrator.

## Considered options

Read set for the sync (application permissions):

- **`Application.Read.All` only**: the smallest set. User owners come back as IDs only, so routing to an Entra owner (M4) would need a second admin consent in every tenant, and `owners.display_name` would have to become nullable.
- **`Application.Read.All` + `User.ReadBasic.All`**: adds the basic profile of every user in the tenant, which includes the name, mail and UPN the `owners` table stores. One admin consent covers M1 and owner routing.
- **`Application.Read.All` + `User.Read.All`**: documented as an application permission on the user pages, but it reads full user profiles, far more than credops needs, and is harder for a reviewer to justify.
- **`Directory.Read.All`**: one permission that covers everything, but it reads the whole directory. The permissions reference cautions that directory permissions "grant broad access" and recommends resource-specific permissions where possible.
- **`Application.ReadWrite.OwnedBy`**: sometimes suggested as the least privileged way to list applications, and it does list every application and service principal. It is a write permission, though, so it breaks the read-only agent.

Delegated set for management (M6):

- **`Application.ReadWrite.All`, delegated**: the least privileged delegated permission on every credential write. What it can do is bounded by the signed-in user's own roles and ownership.
- **`Directory.ReadWrite.All`, delegated**: higher privileged on every page, with no extra capability credops needs.

## Decision

We will have each tenant's credops app registration request two **application** permissions for the unattended sync, and nothing else in M1:

- **`Application.Read.All`**: applications, service principals, their credentials (including SAML signing certificates), and owners that are service principals. It also covers credops' own application in the tenant.
- **`User.ReadBasic.All`**: the display name, mail and UPN of owners that are users.

The M1 registration requests **no delegated permissions**. When management ships (M6), the same registration adds the **delegated `Application.ReadWrite.All`** permission, and the operator's own role assignments and ownership limit what it can do. M6 decides the sign-in scopes and the per-operation mechanics, such as addKey's proof of possession and the SAML certificate workflow.

credops never requests `Directory.Read.All`, `Directory.ReadWrite.All`, `User.Read.All` or any app-only write permission.

## Consequences

- An administrator approves two read-only application permissions per tenant, and both name what they read. Everything M1 does, and owner routing in M4, works under that one consent.
- `User.ReadBasic.All` reads the basic profile of every user in the tenant, not only of owners. The permissions reference (#30) has to say so plainly, and why: it is the narrowest permission that names an owner.
- **Tenant check before v0.1.** The documentation says `User.ReadBasic.All` fills in user owners, but the user pages disagree on whether it exists as an application permission. On a real tenant, a token holding only these two permissions must return `displayName`, `mail` and `userPrincipalName` for user owners from both owners endpoints. The check belongs with #15, which collects owners. If it fails, a superseding ADR replaces `User.ReadBasic.All` with `User.Read.All`.
- #11 can check for these two permissions when it acquires a token, and report a missing one as an authentication or permission failure rather than an empty inventory ([§4.4](../design.md#44-never-failing-silently)).
- Adding delegated `Application.ReadWrite.All` in M6 needs a new admin consent in each tenant where management is wanted. Tenants that only monitor never grant it. The permissions reference notes that permissions which manage credentials "allow an application to act as other entities". Running them delegated, as the operator, is what keeps that within the operator's own rights (§4.3).
- If #5 adopts delta queries, they must fit within these permissions. Revisit this ADR if they need more.
- Revisit if Microsoft adds a narrower permission for owner contact details or a delegated `Application.ReadWrite.OwnedBy`, or if Key Vault (M7) or hygiene findings need further scopes.
