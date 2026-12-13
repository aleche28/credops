# 0010. Attach tenants with `credops tenant attach`, recording credops' own identity and its last authentication result per tenant

- Status: Accepted
- Date: 2026-12-13

## Context

#11 attaches a tenant: it reads the tenant's entry from the configuration file, authenticates app-only, and records the tenant in the store ([ADR-0005](0005-use-a-hand-edited-yaml-file-for-configuration.md), [§4.8](../design.md#48-tenant-lifecycle)). Its done-when asks that a token is obtained or a clear authentication failure is recorded.

Constraints:

- [§4.4](../design.md#44-never-failing-silently) keeps three states apart per tenant: the sync never ran, it ran but authentication failed, it ran cleanly. An authentication failure is an alert (#24), not a log line.
- [§4.13](../design.md#413-cli-surface-principles): anything that writes is explicit.
- ADR-0005: adding or removing a tenant's entry in the file doesn't attach or detach it, and credops never writes the file.
- The self-credential alert (#26, [§4.5](../design.md#45-the-self-credential-alert)) runs from local state and must know which credentials are credops' own in each tenant.
- In the store, a run that ends `complete` sweeps: it soft-deletes every row of its tenant that it didn't see.
- [ADR-0008](0008-use-azidentity-for-app-only-tokens-reading-pem-and-pfx-certificates.md) expected to recognise an authentication failure by matching `*azidentity.AuthenticationFailedError`. Measured with azidentity v1.15.0, a client-secret credential and a fake transport, that doesn't separate the cases:
  - Every failure comes back as that type: a transport error, a context cancelled before the call, and a 400, 401, 429 or 503 answer.
  - The type has no `Unwrap`. `errors.Is(err, context.Canceled)` is false for a cancelled call, and the transport error's own text is gone ("server response error:").
  - `RawResponse` is nil when nothing answered, and holds the response when something did.
  - The answer can come from the token endpoint, or from the tenant's OpenID metadata, which azidentity fetches first.
  - azcore retries a 429 or 503 before returning it.
- Microsoft documents token endpoint errors as 400 responses carrying `error`, `error_description` and `error_codes`. It says to react to the `error` field, not to the description text, and that error codes change over time ([error codes reference](https://learn.microsoft.com/en-us/entra/identity-platform/reference-error-codes)). `temporarily_unavailable` asks the client to retry.
- Graph's `keyCredential.customKeyIdentifier` defaults to the certificate's thumbprint, but whoever adds the credential can set it to something else ([keyCredential](https://learn.microsoft.com/en-us/graph/api/resources/keycredential?view=graph-rest-1.0)). A client secret has nothing credops can match locally.

## Considered options

The command:

- **`credops tenant attach <alias>...`**: an explicit write, grouped under `tenant` with detach (#32) and listing.
- **A top-level `credops attach <alias>`**: shorter, but detach, list and the M2 onboarding flow ([§4.14](../design.md#414-tenant-onboarding-flow)) would also become top-level verbs.
- **Implicit: `sync` attaches every tenant in the file**: no extra step. But adding an entry would then start collection and the first-sync baseline without an explicit act, which goes against ADR-0005 and §4.13.

Where the authentication result goes:

- **Columns on `tenants`** holding the last authentication attempt: a tenant that is attached but has never synced stays "never ran" in `sync_runs`.
- **A `sync_runs` row, ended `auth_failed`, only when authentication fails**: no schema change. But a successful attach then leaves no trace, and "never ran" stops meaning that the sync never ran.
- **A `sync_runs` row for every attach**: on success it would end `complete`, sweep, and soft-delete the inventory of a tenant attached again. It would also read as a clean sync that found nothing.

## Decision

We will attach tenants with `credops tenant attach <alias>...`, and record credops' own identity and its last authentication result on the tenant's row.

**The command.**
- It takes one or more aliases from the configuration file, and checks them all before doing anything. An unknown alias is an error. There is no "attach everything" form.
- For each tenant, it does three things in order. It upserts the tenant by `entra_tenant_id`, loads the credential, and requests a token for `https://graph.microsoft.com/.default`.
- Running it again on an attached tenant is safe. It refreshes the recorded identity and tests authentication again.
- A tenant is attached even when authentication fails, and the failure is recorded. The command reports each tenant's result and exits non-zero if any failed. The exit code values are #9's to decide.
- Detach, and attaching again after a detach with its collection gap (§4.8), belong to #32.

**credops' own identity, per tenant.** The row records:
- `client_id`, the app registration credops authenticates as;
- `auth_kind` (`certificate` or `secret`);
- for a certificate, the SHA-1 thumbprint of the certificate in use: the hash of its DER encoding, stored as lowercase hex.

These are updated whenever credops loads the tenant's credential, by attach or by sync (#17), so they describe the credential last used, not the one first attached with.

**The last authentication result, per tenant.** The row records:
- `auth_checked_at`, when credops last requested a token;
- `auth_status`, the result;
- `auth_error`, a one-line message that is NULL when the status is `ok`.

Attach and sync both write them. `auth_status` is one of:

| Status | Meaning |
| --- | --- |
| `ok` | A token was issued. |
| `rejected` | Entra answered with an OAuth error. That is, `RawResponse` is set, the status is a 4xx other than 429, and `error` is not `temporarily_unavailable`: a wrong or expired secret, an unregistered certificate, an unknown application or tenant. The answer may come from the token endpoint or from the tenant's OpenID metadata. |
| `credential_error` | credops couldn't load the credential before asking for a token. For example: a file it can't read, an empty or unset environment variable, a certificate file it can't parse, an encrypted PEM key, a non-RSA key (ADR-0008). |
| `unavailable` | No usable answer from Entra, after azcore's retries: no response at all (`RawResponse` is nil), a 429, a 5xx, or `temporarily_unavailable`. |

- A cancelled context (checked before classifying) records nothing, since nothing was learned.
- `auth_error` holds Entra's `error` and `error_description` for `rejected`. For `credential_error` it holds credops' own message, naming the file or variable involved. For `unavailable` it holds the status, or the transport error. azidentity drops that error's text, so credops records it in the transport it passes through `ClientOptions.Transport`. `auth_error` never holds a credential value or azidentity's multi-line response dump.
- credops never branches on the description text or on `AADSTS` numbers.

A sync's own outcome still goes in `sync_runs`, and a sync that can't get a token also updates the columns above. When its token request ends `rejected` or `credential_error`, the run ends `auth_failed`. When it ends `unavailable`, the run ends `failed`: an offline host is not a credential problem.

## Consequences

- This corrects ADR-0008's Consequences. `errors.As` with `*azidentity.AuthenticationFailedError` alone would record an offline host, or a Ctrl-C, as a rejected credential. The test is `ctx.Err()` first, then `RawResponse` together with the response's status and `error` field.
- §4.4's states stay distinct. "Attached, never synced" has no run. "Ran but authentication failed" has an `auth_failed` run. The tenant's columns also show the latest authentication result, from attach or sync, for `status` (#18) and the authentication-failure alert (#24).
- #24 alerts on `rejected` and `credential_error`. Whether a long run of `unavailable` alerts too is #24's call.
- #26 treats every credential on the application whose `app_id` equals the tenant's `client_id` as credops' own. That is honest because the registration exists only for credops (§4.3). The thumbprint narrows that to the certificate in use, when the credential's `customKeyIdentifier` holds the default thumbprint. When it doesn't, and for secrets, #26 falls back to the whole application. Graph returns `customKeyIdentifier` base64-encoded, so #26 compares the decoded bytes with the thumbprint. That comparison needs checking against a real tenant.
- Attach proves that Entra accepts the credential. It doesn't check which Graph permissions were granted: that shows up when the sync first calls Graph (#14).
- The `tenants` table gains columns. Until v0.1 is tagged, they go into `00001_init.sql` in place. `display_name` stays NULL: ADR-0006's scopes don't cover reading the organization's name.
- Attach depends on a token-getter seam, so its tests fake the token endpoint through `azcore`'s `ClientOptions.Transport`, with instance discovery disabled. They don't need the Graph fake (#13).
- Revisit the classification if azidentity starts wrapping the underlying error, or if Microsoft documents different response codes for credential errors.
