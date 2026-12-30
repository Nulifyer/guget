# Manage Rust crates with Cargo

Guget manages the crates a Rust project declares in `Cargo.toml`. It reads
manifests, workspaces, `Cargo.lock`, and Cargo's configuration itself, and
asks registries over HTTP. After an edit it writes `Cargo.lock` itself, as
Cargo would. It runs `cargo` only to restore a project.

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `Cargo.toml` | `[package]` `name`, `edition`, `rust-version`, and `resolver`; `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]`, and the same tables under `[target.'cfg(...)']`; `[workspace]` `members`, `exclude`, and `resolver`; `[workspace.package]` `edition` and `rust-version`; `[workspace.dependencies]`. |
| `Cargo.lock` | The installed version of each crate, and the resolved dependency graph. |
| `.cargo/config.toml` | `[registries]`, `[source]` replacement, `[registry]` `default` and `global-credential-providers`, `[credential-alias]`, `[http]` `proxy` and `cainfo`, and `[resolver]` `incompatible-rust-versions`, from the project's folder and every folder above it, then `$CARGO_HOME`. A nearer file wins, and lists such as `global-credential-providers` are joined. Files named in `include` are read too. |
| `$CARGO_HOME/credentials.toml` | Registry tokens. |

`$CARGO_HOME` is `~/.cargo` unless you set it. The `CARGO_*` environment
variables for these settings override the files, as in Cargo.

The older name `.cargo/config` is read too. When a folder has both
`.cargo/config` and `.cargo/config.toml`, Cargo reads only `.cargo/config`,
and so does Guget. Guget warns about it, as Cargo does.

`include = ["shared.toml"]` reads another file before the one that names
it, so the including file's settings win. Paths are relative to the
including file and must end in `.toml`. An entry written as
`{ path = "local.toml", optional = true }` may be missing. Guget warns when
a required file is missing or files include each other in a cycle, both of
which Cargo refuses. Guget reloads the project when an included file
changes.

`http.proxy` and `CARGO_HTTP_PROXY` send registry requests through a proxy:
`host:port`, or a URL starting with `http://`, `https://`, `socks5://`, or
`socks5h://`. An empty `http.proxy` in a config file turns proxies off; an
empty `CARGO_HTTP_PROXY` is ignored. `http.cainfo` and
`CARGO_HTTP_CAINFO` name a PEM file of certificate authorities. As in
Cargo, they replace the system's authorities rather than adding to them.
When Guget cannot use either setting, it warns, and requests to registries
fail with the reason.

A dependency can be written in any form Cargo accepts: `serde = "1.0"`, an
inline table, dotted keys such as `serde.version = "1.0"`, or a
`[dependencies.serde]` table. A `package = "..."` key renames a crate; Guget
shows the crate's real name. Each dependency's kind is its table:
`dependencies`, `dev-dependencies`, or `build-dependencies`. Entries in
`[workspace.dependencies]` have the kind `workspace`.

A workspace root lists its members with `members` globs. Path dependencies
of members that lie inside the workspace are members too, and `exclude`
leaves folders out, as in Cargo. A package that names its root with
`package.workspace` joins that workspace. Members share the root's
`Cargo.lock`.

A member dependency written as `serde.workspace = true` takes its version
from the root's `[workspace.dependencies]`. Guget shows the root's version
for it, and an update changes the root's entry.

## Sources and authentication

`guget sources --ecosystem cargo` and the TUI's `s` panel list the sources
a project uses. The first row is crates.io, or the source that replaces it.
Then come the registries your configuration names, the default registry,
any registry a dependency names with `registry = "…"`, and any
`registry-index` URL a dependency uses. A registry defined only by a
`CARGO_REGISTRIES_<NAME>_INDEX` variable is listed only when a dependency
names it.

- **crates.io.** A dependency with no `registry` key comes from crates.io's
  sparse index, `https://index.crates.io/`.
- **Source replacement.** `[source.crates-io] replace-with = "mirror"` sends
  Cargo to another source, and Guget follows it. Guget treats the
  replacement as a private source: it never reports its crates as crates.io
  crates.
- **Alternate registries.** `registry = "corp"` on a dependency uses the
  index from `[registries.corp]` in `.cargo/config.toml`, or from the
  `CARGO_REGISTRIES_CORP_INDEX` environment variable.
- **Default registry.** `[registry] default = "corp"`, or
  `CARGO_REGISTRY_DEFAULT`, is where Guget searches and adds unless you
  choose another registry, as `cargo search` and `cargo add` do.

### Choose a registry to search and add from

When you search for a crate, look at its versions, or add it, you can pick
the registry, as `cargo add --registry` does. Guget offers them by the
names Cargo uses:

1. The default: the `registry.default` registry, or `crates-io`.
2. `crates-io`, when it is not the default. It stands for crates.io, or for
   the source that replaces it.
3. Every other registry with an index, in name order. That includes
   registries in `.cargo/config.toml` in the project's folders or
   `$CARGO_HOME`, and registries defined only by a
   `CARGO_REGISTRIES_<NAME>_INDEX` variable. A registry defined only by a
   variable is named in lower case with dashes: `CARGO_REGISTRIES_MY_REG_INDEX`
   is `my-reg`.

On the command line, pass `--source NAME` to `guget search` or `guget add`,
such as `--source corp` or `--source crates-io`.

Guget asks only the registry you choose, with that registry's token. The
crate name or query goes nowhere else.

Guget reads only sparse indexes, whose URLs start with `sparse+`. It does
not clone git indexes.

### Registry authentication

Guget sends credentials as Cargo does. A registry gets a token only when
its index's `config.json` sets `"auth-required": true`, or when it refuses
to send `config.json` without one. Guget then asks the registry's
credential providers for a token, in Cargo's order:

1. `registries.<name>.credential-provider`, or
   `CARGO_REGISTRIES_<NAME>_CREDENTIAL_PROVIDER`.
2. Otherwise `registry.global-credential-providers`, or
   `CARGO_REGISTRY_GLOBAL_CREDENTIAL_PROVIDERS`. The last provider listed is
   asked first.

With neither set, Cargo sends no token to a registry that requires one,
and neither does Guget. The dependency's row says `HOST: 401 Unauthorized
(credentials missing; no Cargo credential provider is set up)`: add one of
the settings above. A
provider can be a name from `[credential-alias]`. Guget runs these
providers:

- **`cargo:token`** reads the token from the `CARGO_REGISTRIES_<NAME>_TOKEN`
  environment variable, then `$CARGO_HOME/credentials.toml`, then `token` in
  `[registries.<name>]`. The name is upper case, with `-` written as `_`.
- **`cargo:token-from-stdout <command> [args]`** runs the command, with
  `CARGO_REGISTRY_INDEX_URL` and `CARGO_REGISTRY_NAME_OPT` set, and uses
  the one line it prints. `{index_url}` in an argument becomes the index URL.
- **Any other program** is run as a credential provider, using Cargo's
  credential protocol to ask for a token.

Guget runs a provider program (`cargo:token-from-stdout`, or any other
program) only when it is set in `$CARGO_HOME/config.toml` or
`$CARGO_HOME/credentials.toml`, a file that config includes, or a `CARGO_*`
environment variable. Opening a project must
not run code from it, so a program named in a project's own
`.cargo/config.toml`, directly or through `[credential-alias]`, is not run:
the dependency's row names the file and says to move the setting.
`cargo:token` runs nothing and works from any file.

A provider that has no token for the registry passes it to the next one. A
provider that fails stops the search, as in Cargo. Guget waits 30 seconds
for a provider and keeps a token only as long as the provider allows. It
never logs or shows a token or what `cargo:token-from-stdout` prints. When
a provider reports an error with a message, Guget shows that message.

Guget does not read the system keyrings that Cargo's built-in
`cargo:libsecret`, `cargo:macos-keychain`, and `cargo:wincred` providers
use. Cargo has these providers built in, and there is no program Guget
could run instead. When Guget would have to ask one of them for a
registry's token, it warns when it loads the project, and treats the
keyring as having no token. To give Guget the token, list `cargo:token` too
and set `CARGO_REGISTRIES_<NAME>_TOKEN`, or use `cargo:token-from-stdout`
with a command that reads your keyring.

Guget sends the token only to that registry's index and web API. `sources`
shows whether Guget has a token for the registry, never the token itself.
A token counts when a configured `cargo:token` finds one, or when another
provider already returned one. `sources` never runs a provider.

### When a registry fails

A crate whose registry fails reads as failed, never as a crate with no
versions. The row names the registry's host and the reason, as in every
ecosystem:

| Row | Meaning |
| --- | --- |
| `HOST: 401 Unauthorized (credentials missing)` | The registry wants a token, and Guget sent none. |
| `HOST: 401 Unauthorized (credentials refused)` | The registry refused the token Guget sent. |
| `HOST: unreadable answer for NAME` | The registry answered with something other than index lines, such as a login page or a captive portal. |
| `HOST: 500 Internal Server Error` | The registry failed. Try again later. |
| `no crate named NAME on HOST` | The registry does not have the crate. |

`list` and `update --all` warn about each failure and exit 7.

### Keep private crates private

Only crates from crates.io reach crates.io or the OSV advisory service. A
crate from an alternate registry, a replaced crates.io, a path, or a git
repository never does:

- Guget asks only the crate's own registry about it.
- Its advisories are not checked, and the row says so.
- Its row has no crates.io link.
- Guget refuses to look up a path or git dependency in any registry.

## Search for a crate

```bash
guget search serde --project ./src --ecosystem cargo --format json
```

In the TUI, press `/` to search and add.

Guget searches the default registry, or the
[registry you choose](#choose-a-registry-to-search-and-add-from):

- **crates.io:** crates.io's search. Each result's version is the newest
  stable one. `cargo search` shows the newest version, which can be a
  prerelease.
- **A registry whose index names a web API** in its `config.json`: that
  API, with the registry's token.
- **A registry with no web API:** Guget looks up your query as an exact
  crate name in the index, and returns that crate or nothing.

`cargo search` refuses to search when crates.io is replaced. Guget searches
the replacement, and never sends the query to crates.io.

## Show versions and details

`guget show serde --versions --ecosystem cargo` and the TUI's `v` list a
crate's versions from the index, newest first, with prereleases marked.
Guget asks the registry the project takes the crate from, or for a crate it
does not declare yet, the default registry or the one you choose.
Yanked versions are left out, because Cargo never picks one for a new
requirement.

For a crates.io crate, Guget also asks crates.io for the description,
repository, home page, license of the newest version, and publication
dates. The repository is where release notes come from. A private
registry's crate gets a description only when the registry has a web API
that finds it.

## Add a crate

```bash
guget add serde --version 1.0.210 --project ./src --file crates/api/Cargo.toml
guget add tokio --version 1.40.0 --kind dev-dependencies --project ./src --file crates/api/Cargo.toml
```

`--kind` is `dependencies` (the default), `dev-dependencies`, or
`build-dependencies`. Guget writes what `cargo add serde@1.0.210` writes:

```toml
serde = "1.0.210"
```

Cargo reads a bare version as a caret requirement, so this allows any
`1.x` version from `1.0.210` up.

Without `--version`, `add` passes over a version that needs a crate at a
version your `Cargo.toml` rules out: with `tokio = "=1.20.0"`, `tokio-util`
stops at 0.7.3. It does not check optional dependencies, crates from another
registry, or what other workspace members declare.

- **From a registry other than crates.io**, whether you chose it or it is
  the default, Guget writes what `cargo add --registry corp serde@1.0.210`
  writes:

  ```toml
  serde = { version = "1.0.210", registry = "corp" }
  ```

- **In a workspace member, from crates.io**, when `[workspace.dependencies]`
  declares the crate under the same key, at a requirement your version
  satisfies, Guget writes `serde.workspace = true`, as `cargo add serde`
  does. The member inherits whatever the workspace entry says, its
  registry, path, or git repository included. When the version is outside
  the workspace's requirement, Guget writes the version, as `cargo add
  serde@1.0.210` does.
- **In a workspace member, from another registry**, Guget writes the
  version with the registry and does not inherit, even when the workspace
  declares the crate. `cargo add --registry corp serde@1.0.210` writes the
  same line. Without a version, `cargo add --registry` refuses to override
  a workspace dependency. To inherit the workspace's entry, add the crate
  from `crates-io`.

Cargo writes no `registry` key for `crates-io`, so choosing `crates-io`
writes `serde = "1.0.210"` even when `registry.default` names another
registry.

The line goes where `cargo add` puts it:

- When the table's keys are in alphabetical order, the new key goes in
  order. Cargo then sorts the whole table, so dotted keys such as
  `tokio.version` and `tokio.features` are sorted too.
- When they are not in order, the new key goes after the last one.
- When the project has no such table, Guget adds it at the end of the file,
  before any closing comments. When the file has only `[dependencies.foo]`
  tables, the new `[dependencies]` table goes just above the first of them.

Guget keeps the rest of the file as written. In a file with Windows line
endings, the new lines use them too. `cargo add` would rewrite the whole
file with Unix line endings.

Guget refuses to add a crate when:

- the table already declares it, under its name or as a renamed crate;
- the manifest is a virtual workspace root with no `[package]`, as `cargo
  add` refuses. Add to a member instead;
- the manifest still uses an old spelling such as `[dev_dependencies]`,
  which `cargo add` no longer supports. Rename the table first;
- the table is written as an inline table or as dotted keys at the top of
  the file;
- you choose a registry that has no index in your Cargo configuration.

Guget does not add target-specific dependencies, such as `cargo add
--target 'cfg(unix)'`. Write those by hand.

## Remove a crate

```bash
guget remove serde --project ./src --file crates/api/Cargo.toml
```

In the TUI, press `d`. Guget does what `cargo remove` does:

- It deletes the declaration in every form, with the comment lines above
  it. A table left empty is deleted too.
- It fixes `[features]`. When no declaration of the crate is left,
  `"serde"`, `"dep:serde"`, and `"serde/std"` are dropped. When a required
  declaration is left in another table, `"dep:serde"` is dropped and a weak
  `"serde?/std"` becomes `"serde/std"`. When an optional one is left,
  features are not changed.
- In a workspace, it deletes every `[workspace.dependencies]` entry that no
  member inherits any more. `cargo remove` does this for all unused entries,
  even ones that were unused before, and so does Guget. When Guget cannot
  read a member, it keeps the root's entries.

Removing `serde.workspace = true` from a member removes that line only; the
root's entry stays while another member inherits it.

To remove a `[workspace.dependencies]` entry itself, remove it from the
root. Guget refuses while members still inherit it, and names them.

Guget does not change `[patch]` sections, which `cargo remove` also leaves
alone.

## Update a crate

`u`, `v`, and `guget update` change the version and keep its operator:
`"1.2"` becomes `"1.3.0"`, and `"^1.2"` becomes `"^1.3.0"`. Guget can
rewrite a requirement with one comparator: a bare version, `^`, `~`, `=`,
`>=`, or a wildcard such as `1.2.*`. It cannot rewrite `*` or move a range
such as `">=1, <2"` past its upper bound.

A requirement narrowed on purpose is pinned by its range: `"~1.2.3"`,
`"1.2.*"`, `"1.*"`, and an explicit upper bound such as `">=1.2, <1.5"`.
`u` stays inside it, moving only `Cargo.lock` when the requirement already
allows the new version. Going past it asks first, as for an exact pin, and keeps
its form: `"~1.2"` becomes `"~1.3.0"` and `"1.2.*"` becomes `"2.1.*"`. An
upper bound cannot move past itself; edit it by hand. `Ctrl+U`
and `guget update --all` move a pinned requirement only inside it. See
[pinned ranges](../cli.md#pinned-ranges).

Guget follows Cargo's version rules:

- `u` offers the newest version that is not yanked and fits the
  workspace's `rust-version` (see below), past the requirement and across
  major versions, as `cargo update --breaking` does. The requirement keeps
  its style: `"3.2"` becomes `"4.5.0"`. Inside the requirement, with a
  `Cargo.lock`, `u` is `cargo update --precise`: only `Cargo.lock` moves,
  and `Cargo.toml` stays as it is.
- A requirement allows a prerelease only when it names a prerelease of the
  same `major.minor.patch`, as Cargo requires. `^1.3.0-beta.1` allows
  `1.3.0-beta.2` but not `1.4.0-beta.1`.
- An exact pin such as `"=1.2.3"` moves like any other requirement, still
  following `rust-version`, but `u`, `U`, and `v` ask before they move a
  pin, from All Projects too, and the moved pin keeps its `=`. `Ctrl+U` and
  `guget update --all` leave pins where they are.
  `guget update serde` asks before it moves one, with `--file` too. Where
  nobody can answer it writes nothing, exits 4, and lists the pin in
  `alsoUpdates`. `--dry-run` plans the move and exits 0. Pass
  `--include-pinned` to say yes in advance. See
  [exact pins](../cli.md#exact-pins).
- `u` follows `rust-version` whatever the resolver. It prefers versions
  that fit the `rust-version` of every package in the workspace, declared
  or inherited from `[workspace.package]`, as Cargo's resolver 3 does.
  This applies to a package that declares no `rust-version` too. A version
  whose index entry names no Rust version fits any. When no package in the
  workspace declares a `rust-version`, nothing is checked: Cargo then uses
  the installed `rustc`, and Guget does not ask `rustc` for its version.
  The detail panel names the Rust version a newer crate needs, and the
  JSON's `updateTargetLimit` is `platform` with `platform` such as
  `rust 1.70`.
- How this relates to Cargo: Cargo's resolver weighs `rust-version` by
  default only under resolver 3 (`resolver = "3"`, or a root package on
  edition 2024 or later). Resolvers 1 and 2 ignore it unless
  `resolver.incompatible-rust-versions = "fallback"` is configured.
  `cargo add` weighs it under every resolver when it picks a requirement,
  and Guget's `u` does the same, so that `u` is the newest version the
  project's Rust can build. Where the resolver would ignore it and nothing
  is configured, `guget restore` runs `cargo update` and `cargo fetch` with
  `CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback`, so that
  `Cargo.lock` gets versions that fit as well (Cargo 1.84 or later; older
  Cargo ignores the variable). The setting only prefers versions that fit,
  so it never makes a restore fail. The log, and the `command` that
  `guget restore` reports, show the variable in front of the command, so
  you can run the same line yourself. A plain `cargo update` later still ignores
  `rust-version` under resolver 2; set `resolver = "3"` or the setting
  above to keep it. `resolver.incompatible-rust-versions = "allow"` turns
  the check off in Guget too.
- When no version the requirement allows fits, Cargo falls back to the
  newest allowed version, and `u` offers that version too.
- In All Projects, a crate that packages in different workspaces use is
  offered a version that fits the `rust-version` of every one of them.
- The latest stable version is the newest one that is not yanked, whatever
  its `rust-version`. In a package without `rust-version`, that is the version
  `cargo add` picks. A requirement written at a prerelease, such as
  `"1.0.0-rc.1"`, follows newer prereleases until a stable version newer
  than it is published.
- With `update-target` set to `stable`, `u` writes the latest stable
  version. See
  [update target](../settings.md#update-target).
- An installed version that was yanked is marked deprecated. For a
  crates.io crate, the mark includes the reason given when the version was
  yanked, once Guget has fetched the crate's details.

Advisories come from OSV, for crates.io crates that `Cargo.lock` pins. The
version picker (`v`) asks OSV about any crates.io crate, by name.

## Restore and update Cargo.lock

`r` in the TUI, `guget restore`, and `--restore` on `add`, `update`, and
`remove` run this in the folder that holds `Cargo.lock`:

```bash
cargo update --workspace
cargo fetch
```

`cargo update --workspace` updates the workspace's own entries and
resolves added and removed crates. Other locked crates keep their versions.
`cargo fetch` then downloads every crate the lockfile names into Cargo's
cache, without building: no build script runs. A project without
`Cargo.lock` runs `cargo fetch` alone, which creates the lockfile.

An add, a removal, or an update, in the TUI or with `guget add`, `update`,
or `remove`, writes `Cargo.lock` too, byte for byte as `cargo update
--workspace` would write it after the edit. Guget resolves as Cargo 1.100
does, from the registries' indexes, and runs no `cargo`. Locked crates keep
their versions; crates nothing needs any more are dropped. An update inside
the requirement is `cargo update -p serde@1.0.193 --precise 1.0.200`, and
changes only `Cargo.lock`. Cargo's cache waits for `r`.

When entries of the old `Cargo.lock` conflict with the edit, Guget moves them
as Cargo does. Updates that only fit together, such as two crates that share
an exact dependency, move together as `cargo update a b` moves them. The log
names the other crates that moved: `Cargo.lock: old entries removed to
resolve: c`. A crate the others hold back stays, and a warning says so.

A version you pick with `v` or `--version` goes into the requirement as you
name it, also inside the requirement: with `log = "0.4.20"`, `guget update log
--version 0.4.25` writes `log = "0.4.25"` and locks 0.4.25. A requirement that
says the version already, `0.4.20` for 0.4.20 or `0.4.*` for 0.4.25, stays, and
only `Cargo.lock` moves. So does one Guget cannot rewrite, such as
`>=0.4.17, <0.5`.

`Cargo.lock` takes the version you pick, lower or higher than the one it holds.
With `log = "0.4.20"` locked at
0.4.35, `guget update log --version 0.4.17` writes `log = "0.4.17"` and locks
0.4.17, as `cargo update -p log --precise 0.4.17` does after the edit. Cargo
refuses that when another crate needs a newer version. `Cargo.lock` then keeps
the version it has, and a warning names the crate:
`log stays at 0.4.35 in Cargo.lock: env_logger needs ^0.4.21`.

An edit of a crate that another workspace depends on by path, such as the
crate a `fuzz/` workspace tests, writes that workspace's `Cargo.lock` too,
as `cargo update --workspace` would there.

Guget leaves `Cargo.lock` to the restore when:

- it is format version 1, or newer than 4;
- the workspace or a Cargo config has `[patch]`, `[replace]`, or `paths`;
- a crate comes from git, or a source other than crates.io is replaced;
- a path dependency outside the workspace, such as the crate a `fuzz/`
  workspace tests, inherits from a workspace whose `members` do not list
  it;
- a registry, or what replaces crates.io, is not a sparse index;
- a `min-publish-age` is set;
- no versions fit together, which Cargo refuses too, or Guget finds none
  among the first 50,000 it tries;
- a new version needs a Rust newer than Guget knows the toolchain has.
  Setting `rust-version` tells it.

The status line then says why, as in `fuzz/Cargo.lock is left to restore:
the workspace has a [patch] table`, and the lockfile stays behind until the
restore above updates it. An update inside the requirement then waits for
the restore: `r` in the TUI, or `--restore` on the same `guget update`,
which without it refuses a `--version` that only `Cargo.lock` can hold. A
picked version that raises the requirement is written there, and the restore
locks exactly it with `cargo update --workspace` and then `cargo update -p
log@0.4 --precise 0.4.25`. A warning names both, since `cargo update` alone
takes the newest version the raised requirement allows.
That restore runs the move first, one per crate:

```bash
cargo update -p serde@1.0.193 --precise 1.0.200
cargo update --workspace
cargo fetch
```

Until then the TUI shows `1.0.200 on r` in the Available column. See
[lockfiles follow a restore](../tui.md#lockfiles-follow-a-restore).

When a project with dependencies has no `Cargo.lock`, Guget warns when it
loads the project. Without a lockfile, installed versions are unknown, and
vulnerabilities are those of the newest version each requirement allows.
Guget does not create the lockfile.
`r` or `guget restore` runs `cargo fetch`, which creates it, and so does the
next build.

## Dependency trees

`t` in the TUI lists what a version of a crate declares, from its index
entry. Each dependency shows its table and, when it has one, its target
and whether it is optional.

`T` and `guget list --include-transitive` read `Cargo.lock`. They show every
crate the project reaches, of every kind and for every target, as `cargo
metadata` reports them. `cargo tree` shows less, because by default it
leaves out other platforms' crates. For a virtual workspace root, the tree
starts at every member, and the members are its direct dependencies. A path
crate, such as a workspace member, is a project of the workspace, not a
registry package: it is shown without a version, never looked up or
checked for vulnerabilities, and `--include-transitive` leaves it out. On
All Projects, `T` draws a member another project depends on as that
member's own project.

A project whose `Cargo.lock` is missing, or does not fit `Cargo.toml`, gets the
tree Guget resolves from the registry index, marked `approximate`. Versions
`Cargo.lock` has are kept where they still fit. See [where a package graph
comes from](../cli.md#where-a-package-graph-comes-from).

## Limits

- Git indexes, and `directory` or `local-registry` sources, cannot be
  asked.
- Path and git dependencies cannot be updated, but can be removed.
- Target-specific dependencies can be updated and removed, but not added.
- A dependency table written as an inline table cannot be added to or
  removed from.
- Guget never creates `Cargo.lock`; `r` does.

## Troubleshooting

**A dependency shows "uses a git index".** Its registry's index URL has no
`sparse+` prefix. If the registry serves a sparse index, change the URL to
`sparse+https://...` in `.cargo/config.toml`.

**A dependency shows "alternate registry corp is not configured".** Add
`[registries.corp]` with an `index` to `.cargo/config.toml`, or set
`CARGO_REGISTRIES_CORP_INDEX`.

**A private registry refuses access.** Set `CARGO_REGISTRIES_<NAME>_TOKEN`,
or run `cargo login --registry <name>`, which writes
`credentials.toml`. Make sure a credential provider that reads the token,
such as `cargo:token`, is configured for the registry. When the registry's
`config.json` does not set `auth-required`, neither Cargo nor Guget sends
a token.

**A dependency says the registry "requires authentication" and names a
credential provider setting.** Add the provider to
`.cargo/config.toml`, for example:

```toml
[registry]
global-credential-providers = ["cargo:token"]
```

**Guget warns that it does not read tokens from `cargo:libsecret`,
`cargo:macos-keychain`, or `cargo:wincred`.** Guget cannot read those
keyrings. See [Registry authentication](#registry-authentication).

**Guget warns that both `.cargo/config` and `.cargo/config.toml` exist.**
Cargo reads only `.cargo/config`. Merge the two into `config.toml` and
delete `config`.

**Requests fail with an `http.cainfo` or `http.proxy` error.** Fix the
setting in `.cargo/config.toml`, or the `CARGO_HTTP_CAINFO` or
`CARGO_HTTP_PROXY` variable. Cargo fails on the same setting.

**`u` offers an older version than the newest one the requirement allows.**
The newer versions need a newer Rust than the `rust-version` of some package
in the workspace, under any resolver. The detail panel names the Rust
version they need. Raise `rust-version`, or set
`resolver.incompatible-rust-versions = "allow"`.

**Search finds only one crate, or nothing.** The registry has no web API, so
Guget looks up the exact name. Type the crate's full name.

**The tree is `approximate`, or says `Cargo.lock` is out of date.**
`Cargo.lock` is missing or does not fit `Cargo.toml`. Run `cargo generate-lockfile`, or `cargo update`, in the
workspace root.

**`cargo build --locked` fails after a change.** Guget left the lockfile
to the restore; the status line said why. Run
`guget restore --file <manifest>` or `cargo update --workspace`.
