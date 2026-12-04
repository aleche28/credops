# 0005. Use a hand-edited YAML file for configuration, referencing credentials and never containing them

- Status: Accepted
- Date: 2026-12-04

## Context

M1 needs a configuration file for tenants, the notification channel and thresholds (#10). [design.md §4.11](../design.md#411-configuration-model) gives structural settings (channels, credentials, schedules, global and tenant defaults) a versionable, reviewable file that lives with the agent. It gives operator-edited settings (suppressions, tags, per-application routing overrides, ownership annotations) to the store, and each setting has exactly one home.

Constraints:

- The file holds the per-tenant app registration that the read-only sync authenticates as ([§4.3](../design.md#43-authentication-and-permissions), #11). It must never contain a credential value ([§6](../design.md#6-cross-cutting-concerns)), so that it can be committed and reviewed.
- M4 layers configuration over two axes: scope (global → tenant → application/tag → credential) and channel, with narrow-wins precedence ([§4.11](../design.md#411-configuration-model)). The M1 file must be able to grow into that without a breaking change.
- §6 asks for a minimal dependency surface.
- A typo must not silently disable a setting: a misspelt key that is ignored is a hole in coverage.

## Considered options

Format:

- **YAML**: the format ops users most often already know, and nested mappings fit the scope axis. Indentation is significant and the spec is large. Implicit typing can surprise; see Consequences.
- **TOML**: comments, no significant indentation, explicit types. It gets verbose for deeply nested scopes and is less familiar to many ops users.
- **JSON**: parsed by the standard library, but it has no comments, which works against a reviewable file.

YAML library (measured on a `CGO_ENABLED=0` linux/amd64 build of `cmd/credops`, 6.0 MB before, decoding a struct with strict options):

- **go.yaml.in/yaml/v4** (v4.0.0, released 2026-11-04): maintained by the YAML organization, which took over go-yaml after its author marked `gopkg.in/yaml.v3` unmaintained in April 2025. v4 is its actively developed line. v3 (`go.yaml.in/yaml/v3`) is frozen and gets security fixes only. No module dependencies; +0.85 MB.
- **github.com/goccy/go-yaml** (v1.19.2): an independent implementation with a strict mode. No module dependencies; +1.17 MB.
- **gopkg.in/yaml.v3**: unmaintained since April 2025.

Location:

- **The OS user config directory, overridable by flag and environment variable**, with the working directory never searched.
- **Also search the working directory**, which makes the file in use depend on where a command runs: a cron job and an interactive shell could read different files.
- **A system path such as `/etc/credops/` first**, which adds a lookup order to learn when `--config` covers service deployments.

Credential references:

- **An `auth` kind with file or environment-variable references**, and no field for a value.
- **Environment variables only**, so certificates and secret files mounted by systemd, Docker or Kubernetes would have to be routed through the environment.
- **File and environment references plus an OS keychain**: a new dependency, and awkward on headless cron hosts.

Who writes the file:

- **Only the operator, by hand.**
- **credops appends tenant entries when attaching one**, so it rewrites a version-controlled file; YAML libraries generally don't round-trip comments and formatting faithfully.

## Decision

We will read structural configuration from a single YAML file, decoded with `go.yaml.in/yaml/v4`, that the operator edits by hand. credops never writes it. We chose YAML because it is the format most commonly used for configuration in the GitOps community, and because we prefer its indented structure to TOML's tables.

**Location.** The file is `config.yaml` in a `credops` directory under the OS user config directory, as Go's `os.UserConfigDir` returns it (`$XDG_CONFIG_HOME` or `~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%` on Windows). The `--config` flag overrides it, then the `CREDOPS_CONFIG` environment variable; the flag wins. The working directory is never searched. A file named explicitly by flag or variable must exist. A missing file at the default location is an error only for a command that needs something from it, and the error names the path it looked at.

**Parsing.** Decoding is strict: unknown keys and duplicate keys are errors that name the line (`WithKnownFields`, `WithUniqueKeys`). Values decode into typed Go structs, never into `any`. There is no environment-variable or template interpolation inside the file. For paths in the file, a leading `~` or `~/` expands to the current user's home directory (`os.UserHomeDir`); `~user` is not supported. Other relative paths resolve against the directory holding the config file, so a reviewed configuration directory can move as a unit.

**Shape.** Illustrative; the setting names and value syntax inside `defaults` and `channels` belong to the issues that introduce them (#21 tiers, #22 and #7 the channel):

```yaml
version: 1                      # required; an unknown version is refused

defaults:                       # global scope
  tiers: [90d, 30d, 7d, expired]

tenants:
  contoso:                      # alias, used to name the tenant on the command line
    tenant_id: 0f3c…            # Entra directory ID
    client_id: 8a1d…
    auth: certificate
    certificate_file: certs/contoso.pem
  fabrikam:
    tenant_id: 77b2…
    client_id: c41e…
    auth: secret
    client_secret_env: CREDOPS_FABRIKAM_SECRET
    defaults:                   # tenant scope; narrow wins
      tiers: [60d, 14d, expired]

channels:
  platform-alerts:
    type: …                     # decided by #7
```

- `version` is the schema version. A breaking change to the file's shape bumps it, and credops refuses a version it doesn't know, naming the versions it supports.
- A setting has the same key at every scope: `defaults` at the top level is the global scope and `tenants.<alias>.defaults` the tenant scope. M4 adds narrower scopes (application/tag, credential) that reuse the same keys, and per-channel settings live under `channels.<name>`.
- A tenant's identity in the store is its `tenant_id`, not its alias, so renaming an alias doesn't orphan its history. Two aliases with the same `tenant_id` are an error.
- Settings whose home is the store (§4.11) have no key in the file.

**Credentials.** Each tenant names its authentication method in `auth`, and the file only ever references a credential:

- `auth: certificate` takes `certificate_file`, with an optional `certificate_password_file` or `certificate_password_env`.
- `auth: secret` takes exactly one of `client_secret_file` or `client_secret_env`.

There is no key that holds a secret value. credops reads a referenced credential when it needs a token, and never logs or stores it.

**Who writes the file.** Only the operator. Attaching a tenant (#11) reads its entry from the file, authenticates and records the tenant in the store; it does not edit the file. M2's onboarding flow ([§4.14](../design.md#414-tenant-onboarding-flow)) can print an entry to paste in.

## Consequences

- The file holds no credential values, so it can be committed, reviewed and shared as-is.
- Strict decoding turns a misspelt or repeated key into an error with a line number instead of a silently ignored setting.
- YAML implicit typing is contained but not gone (measured with v4.0.0). Without a target type, v4 keeps an unquoted `no` or `on` as a string. But a `bool` field still accepts `yes`, `no`, `on`, `off` and `y`, and `0755` is read as octal (493), both into an `int` field and without a target type. Settings whose values look like numbers are safest written with a unit (`30d`), as the example does; #21 decides the tier syntax.
- New authentication methods, such as workload identity federation (§4.3), are new `auth` values; existing files keep working.
- Removing a tenant's entry from the file doesn't detach it. What happens to a tenant that is in the store but no longer in the file belongs with detach (#32).
- The default store location isn't decided here. The first command that opens the store (#11) has to choose it, and it will likely be a key in this file with a default.
- One more dependency, `go.yaml.in/yaml/v4`, with no module dependencies of its own; Dependabot (#3) and govulncheck (#2) cover it. v4.0.0 is a month old. If it proves unstable, `go.yaml.in/yaml/v3` is the fallback: it decodes through `Decoder.KnownFields(true)` instead of `Load` options, and also rejects unknown and duplicate keys (measured with v3.0.6).
- In shared mode (M5), how this file reaches the agent host is still open (#36).
- Revisit the format if M4's layered configuration turns out to be clearer in another one, and the library if the YAML organization stops maintaining v4.
