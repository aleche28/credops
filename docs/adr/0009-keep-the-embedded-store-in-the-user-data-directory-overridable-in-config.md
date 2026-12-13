# 0009. Keep the embedded store in the user data directory, overridable by a store key in the configuration file

- Status: Accepted
- Date: 2026-12-13

## Context

Attaching a tenant (#11) is the first command that opens the store, so it needs a location. [ADR-0005](0005-use-a-hand-edited-yaml-file-for-configuration.md) left the default open for #11, and expected a key in the configuration file with a default. [ADR-0003](0003-use-sqlite-via-modernc-for-the-embedded-store.md) made the single-machine store one SQLite file. `store.Open` creates the file but not its directory, and leaves the choice of location to the caller.

Constraints:

- The inventory is not a cache. It holds observation history (first and last seen, soft deletes), and later suppressions with attribution (#25) and the notification log that de-duplicates alerts (#21). Losing it means re-baselining and losing that history ([§4.1](../design.md#41-the-inventory-and-why-it-is-persistent)).
- The configuration directory is meant to be versioned and reviewed (ADR-0005), so the database must not land in it by default.
- M5 adds a networked store ([§4.7](../design.md#47-state-store-and-deployment-modes), [§7](../design.md#7-open-questions) question 5), whose settings will need a home in the file.
- Go's `os` package has `UserConfigDir`, `UserCacheDir` and `UserHomeDir`, but no data directory. On Windows, `UserConfigDir` returns `%AppData%`, the roaming profile.

## Considered options

Default location:

- **The platform's user data directory**: `$XDG_DATA_HOME/credops/` on Linux and other Unix systems, `~/Library/Application Support/credops/` on macOS, `%LocalAppData%\credops\` on Windows. This is where the platforms put data files a user would not want to lose. credops computes it itself, since Go doesn't.
- **The XDG state directory** (`$XDG_STATE_HOME`, `~/.local/state`): the XDG spec reserves it for state "not important or portable enough" for the data directory, such as logs and history. The inventory is more important than that.
- **Next to the configuration file**, as `credops.db` in its directory: one directory to back up. But that directory is the one ADR-0005 expects to be committed, so the inventory could end up in version control.
- **`os.UserCacheDir`**: caches may be deleted at any time, which the inventory can't tolerate.

How to override it:

- **A `store` mapping in the configuration file**, with a `path` key: the location is reviewed with the rest of the configuration, and M5's networked store can add its own keys under `store`.
- **A flag or environment variable** (`--store`, `CREDOPS_STORE`): convenient for one-off runs, but every command that opens the store would have to accept it, and the location would no longer be recorded in the reviewed file.

## Decision

We will keep the embedded store at `credops.db` in a `credops` directory under the platform's user data directory, and let the configuration file override it:

```yaml
store:
  path: /var/lib/credops/credops.db
```

- The default is:
  - Linux and other Unix systems: `$XDG_DATA_HOME/credops/credops.db`. If `XDG_DATA_HOME` is unset, empty or relative, `~/.local/share/credops/credops.db` (the XDG spec says to ignore a relative value).
  - macOS: `~/Library/Application Support/credops/credops.db`.
  - Windows: `%LocalAppData%\credops\credops.db`. Not `%AppData%`: the store belongs to one machine and shouldn't roam.
- `store.path` follows ADR-0005's path rules: a leading `~` or `~/` is the home directory, and any other relative path is relative to the directory holding the configuration file. `store` and `path` are both optional, and an empty `path` is an error.
- At the default location, credops creates the `credops` directory, and any missing parents, with mode 0700. A directory named by `store.path` must already exist. A mistyped path then fails, instead of starting an empty inventory somewhere unexpected.
- There is no flag or environment variable for the store location.
- Adding `store` is backward compatible, so the configuration `version` stays 1.

## Consequences

- An operator who installs credops and writes only `tenants` gets a working store with no further setup, in a directory only they can read.
- Server deployments (systemd, containers) set `store.path` to a mounted volume. The directory must exist, which matches how those deployments already create the volume.
- credops needs a small helper for the per-platform default, with tests for each `XDG_DATA_HOME` case.
- `store.Open` still creates a missing database file, including under a mistyped file name in a directory that exists. Read-only commands (`status`, `list`, `check`; #18–#20) should probably not create an empty store. Each of those issues decides that.
- The network-filesystem refusal (#39) applies to both the default and a configured directory.
- M5's networked store adds its settings under `store`, as part of the store-engine decision (§7 question 5).
- Revisit the override if operators need to point one configuration file at several stores. For example, running a second, test store would then call for a flag after all.
