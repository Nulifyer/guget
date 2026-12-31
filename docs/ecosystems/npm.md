# Manage npm, pnpm, yarn, and bun packages

Guget manages the packages a JavaScript or TypeScript project declares in
`package.json`, whichever of npm, pnpm, yarn, or bun installs it. It reads
manifests, workspaces, catalogs, lockfiles, and each tool's configuration
itself, the binary `bun.lockb` included, and asks registries over HTTP. It
writes the lockfiles it can after an edit, and runs the package manager
only to restore a project.

## Which package manager Guget follows

Every rule on this page depends on the project's package manager, which
Guget picks as the tool itself would be picked:

1. The `packageManager` field of the workspace root's `package.json`, such
   as `"pnpm@10.4.0"`.
2. Otherwise the lockfile in the root's folder, in this order: `bun.lock`,
   `pnpm-lock.yaml`, `yarn.lock`, `package-lock.json`,
   `npm-shrinkwrap.json`, `deno.lock`, `bun.lockb`.
3. Otherwise npm.

A `yarn.lock` with a `__metadata` block belongs to yarn 2 or later, which
this page calls yarn 4. Any other `yarn.lock` belongs to yarn 1. The two
read different configuration files, so Guget treats them as different
tools.

pnpm 11 also reads different files from pnpm 10. Guget follows pnpm 10's
rules when the workspace root's or the project's `package.json` pins pnpm
10 or older: in `packageManager`, such as `"pnpm@10.4.0"`, or else in a
`devEngines.packageManager` entry named `pnpm`, whose version range counts
as the lowest major it allows (`"^10.2.0"` is 10). Otherwise, pinned or not,
Guget follows pnpm 11 and later. On this page, "pnpm 11" means pnpm 11 and
later.

When no pnpm version is pinned, either pnpm may install the project. Guget
then reads pnpm 11's files, with one exception: where pnpm 10's files would
send a package or scope to a private registry and pnpm 11's would send it to
a public one, the private registry wins, so a registry set only where pnpm
10 looks (`npm_config_registry`, npm's global `npmrc`) is not skipped in
favour of npmjs. pnpm 10's credentials fill any gaps, and the stricter
release-age gate applies. `guget sources` marks such a registry "read as
pnpm 10: no pnpm version is pinned".

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `package.json` | `name`, `version`, `packageManager`, `devEngines.packageManager`, `engines.node`; `dependencies`, `devDependencies`, `peerDependencies`, and `optionalDependencies`; `workspaces`, as a list or as `{ "packages": [...] }` with `catalog` and `catalogs`; top-level `catalog` and `catalogs` (bun); `overrides` (npm, bun), `resolutions` (yarn, bun), and, for pnpm 10, `pnpm.overrides`, `pnpm.patchedDependencies`, and `pnpm.peerDependencyRules`. pnpm 11 ignores the `pnpm` field, and so does Guget. |
| `pnpm-workspace.yaml` | `packages`, `catalog`, `catalogs`, `overrides`, `patchedDependencies`, `allowUnusedPatches`, and the settings below: `catalogMode`, `saveCatalogName`, `savePrefix`, `saveExact`, `catalogPrune` or `cleanupUnusedCatalogs`, `minimumReleaseAge`, `minimumReleaseAgeExclude`, `peerDependencyRules`, `strictPeerDependencies`, `ignoreCompatibilityDb`; for pnpm 11, `registry`, `registries`, and `namedRegistries`. |
| `.yarnrc.yml` | Yarn 4's registries, scopes, and tokens; catalogs (yarn 4.10 and later); `defaultSemverRangePrefix`; `npmMinimalAgeGate` and `npmPreapprovedPackages`. |
| `package-lock.json`, `npm-shrinkwrap.json` | The installed version of each package, and the tree. Lockfile version 2 or 3; version 1 has no `packages` map. npm 12 no longer reads `npm-shrinkwrap.json`, and its install writes a `package-lock.json` beside it: rename the file before moving to npm 12. |
| `pnpm-lock.yaml` | Installed versions and the tree, for lockfile version 6 and later. |
| `yarn.lock` | Installed versions and the tree, in yarn 1's format or yarn 4's YAML. |
| `bun.lock` | Installed versions and the tree. |
| `bun.lockb` | The same. Guget decodes the binary format itself, format versions 2 and 3 (bun 0.1.7 and later), into what `bun bun.lockb` prints as a yarn 1 lockfile. bun need not be installed. |
| `deno.lock` | Installed versions only. |

The configuration files that name registries and settings are listed under
[sources and authentication](#sources-and-authentication) and
[add a package](#add-a-package).

### Workspaces

A workspace root lists its members with `workspaces` globs in
`package.json`, with `packages` in `pnpm-workspace.yaml`, or, beside a
`deno.lock`, with `workspace` in `deno.json` or `deno.jsonc`. A glob is
relative to the root, `*` matches within one folder name, `**` matches
across folders, and a leading `!` leaves matches out. Members share the
root's lockfile and configuration.

Run in a member's directory, or with `--project` naming it, Guget looks for
the workspace above it. It then shows and updates that member alone, with the
workspace's lockfile and catalogs. A catalog entry it moves is also that of
the other members, so it stays at a version that their `engines.node` and the
peers of their packages allow. `update --file` naming the member at the root
does the same. `--version` moves the entry past that.
When the registry does not supply one of those packages, `update` without a
package leaves the entry alone, says which package, and exits 7. With `sharedWorkspaceLockfile: false`, each member's versions come
from its own `pnpm-lock.yaml`, which an update leaves to restore.

A dependency on another member, written as `workspace:*` or as a range, is
a link to that member. Guget shows the member's version for it, but does
not update it.

### Catalogs

A spec of `catalog:` or `catalog:<name>` takes its range from a catalog.
pnpm reads catalogs from `pnpm-workspace.yaml`, bun from the root
`package.json`, and yarn 4.10 and later from `.yarnrc.yml`. Guget shows
the catalog's range as the requested version, and an update changes the
catalog entry, so every project that uses it moves together.
A `catalog:` spec in `peerDependencies` follows the entry too and is not
[pinned](#update-a-package).

### Overrides

An override that sets one package's version everywhere decides the
requested version, as it decides what the tool installs: npm's and bun's
`overrides`, yarn's and bun's `resolutions`, and pnpm's `overrides` in
`pnpm-workspace.yaml` (and, for pnpm 10, `package.json`). Guget counts only an override
keyed by a bare package name whose value is a range. An update changes the
override. Under npm, it also changes the root's own declaration, because
npm refuses an override that disagrees with it.

## Sources and authentication

`guget sources --ecosystem npm` and the TUI's `s` panel list the
registries a project uses: the default registry first when it is public,
then one row per scope, such as `@corp/*`. Each row names the file or
environment variable that set it, and whether Guget found a credential.
The credential itself is never shown.

Guget reads each tool's own files, as the tool does:

- **npm and pnpm 10:** npm's global `npmrc`, then `~/.npmrc` (or the file
  `npm_config_userconfig` names), then the nearest `.npmrc` above the
  project, then `npm_config_registry`. Environment variables win over
  every `.npmrc`. The global `npmrc` is `etc/npmrc` under npm's prefix: the
  file `npm_config_globalconfig` or a `globalconfig=` line names, else the
  prefix `npm_config_prefix`, a `prefix=` line, or `PREFIX` sets, else the
  folder above the `bin` folder of the `node` on `PATH`.
- **pnpm 11:** see [pnpm 11](#pnpm-11). pnpm 11 ignores npm's global
  `npmrc`, the `.npmrc` of a workspace member, and every `npm_config_*`
  variable except `npm_config_userconfig` and `npm_config_//<host>/:`
  credentials.
- **yarn 1:** `~/.npmrc` and the nearest `.npmrc` (not npm's global
  `npmrc`), then `npm_config_registry`, then `~/.yarnrc`, then each `.yarnrc` from the
  filesystem root down to the project. A nearer file wins. Credentials stay
  in `.npmrc`.
- **yarn 4:** `~/.yarnrc.yml`, then each `.yarnrc.yml` from the filesystem
  root down to the project, then `YARN_NPM_REGISTRY_SERVER` and the other
  `YARN_NPM_*` variables. Yarn 4 ignores `.npmrc`, and so does Guget.
- **bun:** `~/.npmrc` and the nearest `.npmrc` (not npm's global `npmrc`),
  then `npm_config_registry`, then the global `.bunfig.toml`, then the nearest
  `bunfig.toml`, then `BUN_CONFIG_REGISTRY`. `bunfig.toml` wins over
  `.npmrc`.

In `.npmrc`, set a scope's registry with `@corp:registry=<url>`, and a
credential with `//<host>/<path>/:_authToken=<token>`, `_auth`, or
`username` with `_password`. `${NAME}` is replaced with the environment
variable, so tokens can stay out of committed files:

```ini
@corp:registry=https://npm.corp.example/
//npm.corp.example/:_authToken=${CORP_NPM_TOKEN}
```

As in npm, `${NAME?}` is empty when `NAME` is unset, and `\${NAME}` is the
text itself. A credential whose `${NAME}` is unset, or that is empty, is no
credential: Guget sends the registry nothing, and the source does not show
as signed in. `username` and `_password` pair up in any order and from
different files. When a registry has several, `_authToken` wins, then
`username` with `_password`, then `_auth`, as npm chooses.

A registry on a port keeps the port in the key, such as
`//localhost:4873/:_authToken=...`. A credential applies to the registry
whose URL its key starts, the longest match winning.

### pnpm 11

pnpm 11 reads registries and credentials from these places, each winning
over the ones before it:

1. The auth files: `~/.npmrc` (or the file `PNPM_CONFIG_NPMRC_AUTH_FILE`,
   `PNPM_CONFIG_USERCONFIG`, `npmrcAuthFile` in the global `config.yaml`, or
   `NPM_CONFIG_USERCONFIG` names), then `auth.ini` in pnpm's config folder,
   then the `.npmrc` in the workspace root, the folder of the nearest
   `pnpm-workspace.yaml`. A member's own `.npmrc` is ignored.
2. `registry` and `registries` in the global `config.yaml`, for the default
   registry and the scopes the auth files leave unset.
3. `registry`, `registries`, and `namedRegistries` in the workspace root's
   `pnpm-workspace.yaml`.
4. The `pnpm_config__auth` variable, then `pnpm_config_registry`.

pnpm's config folder is `$PNPM_CONFIG_HOME`, else `$XDG_CONFIG_HOME/pnpm`,
else `~/.config/pnpm` on Linux, `~/Library/Preferences/pnpm` on macOS, and
`~/AppData/Local/pnpm/config` on Windows.

`registries` takes either shape pnpm accepts:

```yaml
registries:
  https://npm.corp.example/:
    scopes: ["@corp"]
    prefix: work
  https://mirror.example/npm/:
    scopes: ["@"]   # the default registry
```

or the older `default: <url>` and `"@corp": <url>` pairs. A `prefix`, or an
entry in `namedRegistries`, names a registry that a dependency can ask for:
`"lib": "work:^2.0.0"` comes from that registry, and an update keeps the
`work:` prefix. `gh:` and `npmjs:` are built in. Under pnpm 10, or with an
unknown prefix, such a dependency is not looked up anywhere.

Credentials come from the auth files, from `pnpm_config_//<host>/:_authToken`
variables (and, below them, `npm_config_//<host>/:_authToken`), and from `_auth` in the global `config.yaml` or in
`pnpm_config__auth`. A token can belong to one scope on a registry, as in
`//npm.pkg.github.com/:@org-a:_authToken=...`. The workspace root's
`.npmrc` is committed with the project, so, as pnpm does, Guget does not
replace `${NAME}` in its credentials or registry URLs: such a credential is
ignored, and such a registry cannot be reached. Naming that file as the
auth file, with any of the settings in step 1, makes it trusted.

A `tokenHelper` in `~/.npmrc` or `auth.ini`, such as
`//npm.corp.example/:tokenHelper=/usr/local/bin/corp-token`, is a program
that prints a token. Guget runs it only when a request to that registry
needs the credential, at most once per load, and stops it after 60 seconds.
Its output is never shown or logged. A `tokenHelper` in the project's
`.npmrc`, or with a relative path, is ignored. A registry with a helper
shows as signed in until the helper fails.

Yarn 4 takes `npmAuthToken` or `npmAuthIdent` at the top level, under a
scope in `npmScopes`, or under a URL in `npmRegistries`, and
`YARN_NPM_AUTH_TOKEN`. A top-level token is sent only to the registries the
configuration names, never to the public default.

### Release-age gates

When the tool holds back recently published versions, Guget holds them back
too. They are left out of the version list and are never an update target:

| Tool | Setting |
| --- | --- |
| npm | `min-release-age` in `.npmrc`, in days. |
| pnpm 10 | `minimumReleaseAge` in `pnpm-workspace.yaml`, in minutes, and `minimumReleaseAgeExclude`. |
| pnpm 11 | The same, also from the global `config.yaml` and `PNPM_CONFIG_MINIMUM_RELEASE_AGE`. When none sets it, 1440 minutes (one day), as pnpm 11 defaults. Set `minimumReleaseAge: 0` to turn it off. |
| yarn 4 | `npmMinimalAgeGate` in `.yarnrc.yml` or `YARN_NPM_MINIMAL_AGE_GATE`, and `npmPreapprovedPackages`. When neither sets it, 1440 minutes (one day) from yarn 4.15.0 on, as yarn defaults, and none before. Set `npmMinimalAgeGate: 0` to turn it off. From yarn 4.17.0 on, also `npmMinimalAgeGate` in an `npmScopes` entry (see below). |
| bun | `minimumReleaseAge` under `[install]` in `bunfig.toml`, in seconds, and `minimumReleaseAgeExcludes`. |
| deno | `minimumDependencyAge` in the `deno.json` beside `deno.lock`: minutes, a duration such as `P2D`, or a date, and its `exclude`. Else `min-release-age` in `.npmrc`, in days. When neither sets it, one day, as deno 2.9 defaults. Set `minimumDependencyAge: 0` to turn it off. |

The detail panel says why a newer version is held back: `9.1.2 is less than 1
day old: yarn 4.15 and later hold new versions back that long by default`.
When the gate holds back every newer version, `update PACKAGE` and `u` say the
same.

For yarn's default, Guget takes the yarn version from the release `yarnPath`
names, such as `yarn-4.19.0.cjs`, then from `packageManager`, then from an
exact version in `devEngines.packageManager`. When none of them names one,
Guget holds versions back for the day. A version held back by mistake costs a
day, but a version yarn quarantines fails the install (`YN0016`).

The default never applies to a `yarn.lock` whose `__metadata` version is below
10, the version yarn 4.15 writes. When a newer yarn installs such a project, it
adds `npmMinimalAgeGate: 0` to `.yarnrc.yml` itself.

In yarn 4.17.0 and later, the `npmMinimalAgeGate` of an `npmScopes` entry
replaces the top-level setting and `YARN_NPM_MINIMAL_AGE_GATE` for that scope's
packages. An entry that sets none, such as one with only an
`npmRegistryServer`, holds its packages back for one day, even with a top-level
`npmMinimalAgeGate: 0`. To turn the gate off there, set `npmMinimalAgeGate: 0`
in the entry. `npmPreapprovedPackages` applies to scopes too. Write the scope
without its `@`, or yarn does not apply its gate.

### Keep private packages private

A package's name reaches only the registry that installs it:

- Guget asks a scoped package's own registry about it, with that
  registry's credential.
- Advisories come from the registry's own advisory endpoint. When the
  registry has none, only packages from the public registry are sent to
  OSV. A private package's row says it was not checked.
- When the registry's advisory endpoint fails, such as with `500` or
  `401`, a private package's vulnerabilities are not checked. That is a
  failure, not a choice: `list` warns
  `npm: vulnerabilities not checked: HOST: 500 Internal Server Error` and
  exits 7.
- Only a package from `registry.npmjs.org` gets an npmjs.com link.
- A search for `@corp/...` goes only to the registry configured for
  `@corp`.
- Under pnpm 11, a scope routed by `registries` in `pnpm-workspace.yaml`,
  and a dependency from a named registry such as `work:^2.0.0`, are asked
  of that registry alone.

## Search for a package

```bash
guget search zod --project ./src --ecosystem npm --format json
guget search @corp/ui --project ./src --ecosystem npm --format json
```

In the TUI, press `/` to search and add.

Guget asks the registry that would install the package, as `npm search`
does. A query that starts with a scope, such as `@corp/ui` or `@corp`,
goes to that scope's registry. Any other query goes to the default
registry. Each result shows the package's latest version, its description,
its downloads when the registry reports them, and its deprecation message.

Many private registries, such as GitHub Packages and Azure Artifacts, have
no search. When a private registry's search fails, Guget looks up your
query as an exact package name on that registry, and returns that package
or nothing. A failing public registry is reported as an error.

## Show versions and details

`guget show zod --versions --ecosystem npm` and the TUI's `v` list a
package's versions, newest first. Prereleases are marked, deprecated
versions show their message, and each version shows when it was published.
Versions a [release-age gate](#release-age-gates) holds back are left out.

The details come from the package's registry document: description,
license, repository, home page (when it differs from the repository), and
the author or maintainers. A repository written as `github:owner/repo`,
`owner/repo`, or a `git+ssh://` URL is shown as an `https://` link, which is
where release notes come from. A package whose every version is deprecated,
or that was unpublished, is marked deprecated.

## Add a package

```bash
guget add zod --version 3.23.8 --project ./src --file web/package.json
guget add vitest --version 2.1.0 --kind devDependencies --project ./src --file web/package.json --restore
```

`--kind` is `dependencies` (the default), `devDependencies`,
`peerDependencies`, or `optionalDependencies`. In the TUI, `/` adds the
package you pick to the selected project.

Without `--version`, `add` takes the newest version that installs beside what
the project declares, and `/` opens on it. It passes over a version whose peer
dependencies the declared ranges cannot meet, and one outside the peer range of
a package the project has. With `"typescript": "~5.1.3"`, `guget add pinia`
writes 3.0.4 and warns that 4.1.1 needs `typescript` >=5.6.0. With `^5.1.3` it
writes 4.1.1, as an install can move `typescript` inside that range. The
[settings that accept a peer](#update-a-package) count here too. `--version`
writes the version you name. npm refuses that tree (`ERESOLVE`), so Guget warns;
see [which tools it warns for](../cli.md#add-a-package).

Guget writes what the project's tool writes for a bare add, such as
`pnpm add zod` when 3.23.8 is the latest version: the tool's save prefix
and the version. Without `--version`, the version is the `latest` tag's, or
an older one when the project cannot use it.

| Tool | Writes | Settings it follows |
| --- | --- | --- |
| npm | `"^3.23.8"` | `save-prefix` and `save-exact` in `~/.npmrc` and the project's `.npmrc`; `npm_config_save_prefix` and `npm_config_save_exact`. |
| pnpm | `"^3.23.8"` | `savePrefix` and `saveExact` in `pnpm-workspace.yaml` or pnpm's global `config.yaml`; `PNPM_CONFIG_SAVE_PREFIX` and `PNPM_CONFIG_SAVE_EXACT`. When the project pins pnpm 10 or older, also `save-prefix` and `save-exact` in `.npmrc`. |
| yarn 1 | `"^3.23.8"` | `save-prefix` in `.yarnrc`; `save-exact` in `.yarnrc` or `.npmrc`. |
| yarn 4 | `"^3.23.8"` | `defaultSemverRangePrefix` in `.yarnrc.yml`; `YARN_DEFAULT_SEMVER_RANGE_PREFIX`. A peer dependency is written as `"*"`, as `yarn add -P` writes it. |
| bun | `"^3.23.8"` | `exact` under `[install]` in `bunfig.toml`; `save-exact` in `.npmrc`. |

`--version` is the version the tool would resolve. When it is not the latest
version, `npm install zod@3.22.0` would also write `^3.22.0`, but pnpm, yarn,
and bun write `3.22.0` exactly. Guget always writes the save prefix.

The entry goes where the tool puts it:

- Every tool keeps a section sorted. npm sorts the way Node's
  `localeCompare` does, so `alpha_beta` comes before `alpha-beta`. pnpm,
  yarn, and bun sort by character code, so `alpha-beta` comes first.
- A new section goes at the end of `package.json`.
- Guget keeps the rest of the file as written: indentation, line endings,
  and key order. The tools re-sort every section; when your sections are
  already sorted, the files match.

In a workspace, `--file` picks the member. Guget writes that member's
`package.json`, as `npm install -w`, `pnpm add` in the member's folder,
`yarn workspace <name> add`, and `bun add` in the member's folder do.

### Catalogs when adding

- **pnpm.** When the default catalog has an entry for the package whose
  range allows the version, Guget writes `"catalog:"`, as a bare `pnpm add`
  does. With `catalogMode: prefer` or `strict` in `pnpm-workspace.yaml`, a
  missing entry is added to the catalog (`saveCatalogName`, or the default
  catalog) and the manifest gets `"catalog:"` or `"catalog:<name>"`. Under
  `strict`, a version outside the catalog's range is refused, as pnpm
  refuses it.
- **bun.** When the root's default catalog has an entry whose range allows
  the version, Guget writes `"catalog:"`.
- **yarn 4** does not use catalogs when adding, and neither does Guget.

A peer dependency never uses a catalog.

### Packages already in another section

Adding a package to a section changes the other sections the way the tool
does:

| Tool | Moves |
| --- | --- |
| npm | As `npm install --save-prod`, `--save-dev`, `--save-optional`, or `--save-peer`: `dependencies` takes the package out of the other three sections; `devDependencies` takes it out of `dependencies`; `optionalDependencies` takes it out of `dependencies` and `peerDependencies`; `peerDependencies` takes it out of `dependencies` and `optionalDependencies`, and gives an existing `devDependencies` entry the new range. |
| pnpm | `dependencies`, `devDependencies`, and `optionalDependencies` exclude each other. A peer dependency is written to `devDependencies` too, as `pnpm add --save-peer` does. A moved package keeps the range it had. |
| bun | A package stays in one section. bun has no flag for `dependencies`, so moving a package there is refused. |
| yarn 1 | Refuses while the package is in any other section. |
| yarn 4 | Refuses the combinations `yarn add` refuses: `-D` or `-P` for a package in `dependencies`, `dependencies` for a package in any other section, and `-O` for a package in `devDependencies` or `peerDependencies`. `-O` takes a package out of `dependencies`. |

When the tool refuses, remove the package from its current section first.

### When Guget refuses to add

- The section already declares the package. Use `update` to change its
  version.
- The package name is not one npm accepts.
- The section is not one of the four above.
- One of the refusals in the table above, or a pnpm catalog in `strict`
  mode that does not allow the version.

## Remove a package

```bash
guget remove zod --project ./src --file web/package.json
guget remove zod --project ./src --file web/package.json --restore
```

In the TUI, press `d`. Guget deletes the one declaration you chose:

- A section left empty is deleted, except under yarn 1, which keeps `{}`.
- Under yarn 4, removing a peer dependency also deletes its
  `peerDependenciesMeta` entry, and the object when it empties. npm, pnpm,
  yarn 1, and bun leave `peerDependenciesMeta` alone.
- A catalog entry stays, as every tool keeps it. With `catalogPrune: true`
  (or the older `cleanupUnusedCatalogs: true`) in `pnpm-workspace.yaml`,
  Guget deletes the entry when no other project or override in the
  workspace uses it, as `pnpm remove` does.

Guget refuses when:

- `package.json` changed since Guget read it. Reload with `Ctrl+R`.
- Under npm, an override refers to the package as `$name`. npm cannot
  install once the package is gone, so remove that override first.

`npm uninstall`, `pnpm remove`, and `bun remove` delete the package from
every section at once. Guget removes only the declaration you chose; remove
the others one at a time. `pnpm remove` also refuses a package declared only
in `peerDependencies`; Guget removes it.

## Update a package

`u`, `v`, and `guget update` change the version and keep its operator:
`"^4.18.0"` becomes `"^5.3.0"`, and `"18.2.0"` becomes `"19.3.1"`, still
exact. An exact version is not a pin: npm has no pin syntax, and writes exact
versions for every package under `save-exact`. So `u`, `Ctrl+U`,
and `guget update --all` move it without asking, as they move any
other range. A `catalog:` spec updates the catalog entry.

A range narrowed on purpose is pinned by its range: `"~4.1.0"`, `"~1.2"`,
an x-range such as `"18.x"` or `"1.2.*"`, a partial version such as `"5.4"`
or `"3"`, and a range with an upper bound in every part, such as
`">=3.0.0 <3.3.0"`, `"1.2 - 1.4"`, or `"<4"`. A `~` is no pin when the
tool's `save-prefix` is `~`, because the tool writes it by default. `u`
stays inside a pinned range and keeps its form: `"~4.1.0"` becomes
`"~4.1.2"`. A form that already allows the new version, such as `"18.x"`,
moves only the lockfile, with the next restore. Going past the range asks first, as for any pin,
and keeps its form: `"~4.1.0"` becomes `"~6.0.1"`, `"18.x"` becomes
`"19.x"`, and `"5.4"` becomes `"7.0"`. A range with an explicit upper bound
cannot move past itself; edit it by hand. See
[pinned ranges](../cli.md#pinned-ranges).

A range written in `peerDependencies` is pinned as well, whatever its form, so
`"react": "^17.0.0"` stays there when `dependencies` moves to `"^19.3.1"`. It
does not move inside itself either, since `"^17.0.2"` would shut out a consumer
on 17.0.0. `v` and `guget update --version` write it, after the same question.

Guget cannot rewrite a compound range such as `"^1 || ^2"`, a dist-tag such
as `latest`, an `npm:` alias, `workspace:`, `file:`, `link:`, git, or URL
specs. Those rows are read-only, and the row says why.

Under pnpm, Guget refuses an update that would leave a
`patchedDependencies` entry unused, because `pnpm install` then fails. That
is an entry for the installed version, such as `left-pad@1.3.0` or
`zod@~3.22.0`, that the new version does not match, when nothing else in
`pnpm-lock.yaml` still installs the old version. A patch keyed by the bare
package name applies to every version and does not stop an update. Make the
patch again for the new version with `pnpm patch`, or set
`allowUnusedPatches: true`.

A version whose `peerDependencies` ask for a version of a package the
project declares, which that declaration's range cannot reach, needs that
package updated too. `@vitest/coverage-v8` 4.0.18 asks for `vitest` 4.0.18 exactly, so in
a project with `"vitest": "^3.2.4"` the row shows `[deps]`, the detail panel
lists `vitest` under `also updates`, and `u` asks once for every package that
must move with it (see
[Update a package](../tui.md#update-a-package)). npm refuses such a tree
(`ERESOLVE`); pnpm, yarn, and bun install it with a warning, and the package
then runs against a peer it does not support. Guget marks it under every
tool, because the peer range is the package's own statement of what it
works with, whichever tool installs it. `Ctrl+U` moves all of them in one
save. A peer that `peerDependenciesMeta`
marks optional counts as well when the project declares the package, as npm
refuses that tree too. A package the project lists only in
`peerDependencies`, which its consumer provides, does not count. Neither does a
declaration whose installed version, or a version its range allows, satisfies the peer.
Guget reads peers from the package documents it already fetched and runs
no package manager. `v` can still choose the version, with a
[warning](../cli.md#name-a-version-the-project-cannot-meet) where the install
would fail.

Under the compatible policies, a package stops where its partner has to. When
`vitest` 5 needs a newer Node.js than your `engines.node`, `u` offers the
newest `vitest` that runs on yours, and the same version of `@vitest/ui`, even
though `@vitest/ui` 5 names no Node.js version itself. The detail panel names
the package that holds it back.

Without a lockfile, an install takes the newest version the written range
allows. `^8.1.11` of `@storybook/addon-essentials` brings in 8.6.14, which
asks for `storybook` ^8.6.14, so with `storybook` 11 `u` offers no 8.x at all.
With a minimum release age set, it is the newest version old enough.

A catalog entry moves to the newest version that every project using it can
take when you update all projects. If one of them sets `engines.node` to an
older Node.js, the others stop there too.

Your project's own settings can accept a peer that does not match, and then
it holds nothing back:

| Tool | Setting | Effect in Guget |
| --- | --- | --- |
| npm | `legacy-peer-deps=true` in `.npmrc`, or `npm_config_legacy_peer_deps` | npm ignores peers, so no peer marks a version `[deps]`. |
| pnpm | `peerDependencyRules.allowAny` | The peers it names never mark a version `[deps]`. |
| pnpm | `peerDependencyRules.allowedVersions` | A peer whose version the entry allows counts as matching: `vitest: "3"`, or for one package `"@vitest/coverage-v8@4>vitest": "3"`. |

pnpm's rules are read from `pnpm-workspace.yaml`, and for pnpm 10 and
earlier from the `pnpm` field of the root `package.json` too. pnpm's
`autoInstallPeers` and `peerDependencyRules.ignoreMissing` change nothing here.
yarn and bun have no setting that accepts a mismatched peer. Guget does not read
pnpm `overrides` with a `:peer` suffix, yarn `packageExtensions`, or
`.pnpmfile.cjs` when it checks peers.

npm's `strict-peer-deps` and `force`, and pnpm's `strictPeerDependencies`, make
no difference for the packages your project declares. They do for
[the others](#peers-of-packages-you-do-not-declare).

The CLI's `guget update vitest` asks once for all of them, as `u` does; see
[packages that must move too](../cli.md#packages-that-must-move-too).
`guget update --all` without a package does the same as `Ctrl+U`: it leaves a
package unchanged, with a warning, when the run does not move its peer far
enough. It also leaves a package that would leave the peer range of another one
the run moves: `typescript` stays when `typescript-eslint` moves to a version
that asks for `typescript` <6.1.0.

Guget follows npm's version rules, which it checks against the node-semver
that npm ships:

- Ranges are read in node-semver's loose mode, as npm reads dependency
  ranges, so `01.2.3` and `1.2.3beta` work.
- `u` offers the newest stable version the project's `engines.node` allows,
  past the range and across major versions, as `npm-check-updates` does,
  and stops at the `latest` tag. It goes past the tag only when the range
  does not allow the tagged version, or the project cannot use it. `u`
  passes over deprecated versions while another one fits. When that version is inside the range and `package-lock.json`
  records the package, `u` is `npm update`'s own move: Guget writes it to
  `package-lock.json` (see [restore and update the
  lockfile](#restore-and-update-the-lockfile)), and `package.json` keeps
  its range. A range written at a prerelease, such as
  `^2.0.0-beta.1`, takes newer prereleases until a newer stable version is
  published.
- The latest stable version is the `latest` tag, or, when that version is
  deprecated, the highest stable version that is not. This is
  `npm outdated`'s `Latest`. When a release-age gate holds it back, it is the
  newest older stable version the gate allows.
- `u` is not `npm outdated`'s `Wanted`, which stays inside the range: for
  `^4.18.0`, `Wanted` is the newest 4.x and `u` the newest version the
  project can run. Inside the range both choose the same way. A publisher
  can leave `latest` on an older version than the newest: `codemirror`
  6.65.7 is a deprecated copy of 5.65.7 published by mistake, and `latest`
  is 6.0.2, so `^6.0.1` gets 6.0.2 from `npm update` and from `u`.
- When `package.json` declares `engines.node`, a version whose own
  `engines.node` does not allow the oldest Node.js that range allows is not
  compatible: for `"engines": { "node": ">=18" }`, a version that needs
  `>=20` or `^18.18.0`. npm passes over such versions for the Node.js in
  use when another one fits. `u` passes over them, and the detail panel
  gives the reason. `v` marks them, and you can still pick one. An
  installed one keeps its status, because npm only warns about it
  (`EBADENGINE`); the detail panel says `installs with a warning`. A version with no `engines.node`
  counts as compatible. Guget reads `engines` from the package document it
  already fetches, and never runs Node.js.
- With `update-target` set to `stable`, `u` writes the latest stable
  version. See
  [update target](../settings.md#update-target).
- An installed version that is deprecated is marked deprecated, with the
  registry's message.

### Peers of packages you do not declare

Some packages are only in the lockfile, and their peer ranges can leave out a
version too. `swagger-ui-react` 5.36.0 brings in `react-debounce-input` 3.3.0,
which allows `react` up to 18. Guget holds `react` back only where your tool's
install would fail:

| Tool | Setting | Install | What the tool says |
| --- | --- | --- | --- |
| npm 10, 11 | none | Warns | `npm warn ERESOLVE overriding peer dependency` |
| npm 10, 11 | `strict-peer-deps` | Fails | `npm error code ERESOLVE` |
| npm 10, 11 | `force`, with `strict-peer-deps` or without | Warns | `npm warn ERESOLVE overriding peer dependency` |
| npm 10, 11 | `legacy-peer-deps` | Succeeds | Nothing |
| pnpm 10, 11, 12 | none, or `autoInstallPeers: false` | Warns | pnpm 10 and 11: `Issues with peer dependencies found`. pnpm 12: `1 peer dependency has issues` |
| pnpm 10, 11, 12 | `strictPeerDependencies: true`, also with `autoInstallPeers: false` or `ignoreMissing` | Fails | `ERR_PNPM_PEER_DEP_ISSUES` |
| pnpm 10, 11, 12 | `strictPeerDependencies: true`, and `allowedVersions` or `allowAny` accepts the peer | Succeeds | Nothing |
| pnpm 10 | `strict-peer-dependencies=true` in `.npmrc` | Fails | `ERR_PNPM_PEER_DEP_ISSUES` |
| pnpm 11, 12 | `strict-peer-dependencies=true` in `.npmrc` | Warns | As without a setting |
| yarn 1 | | Warns | `has incorrect peer dependency` |
| yarn 4 | | Warns | `YN0086: Some peer dependencies are incorrectly met by your project` |
| bun 1.3, 1.5 | | Succeeds | Nothing |
| deno 2.9 | | Warns | `The following peer dependency issues were found` |

Where the install fails, the range holds the update as that of a declared
package does. The row and `guget update` say why: `react (npm) stops at 18.3.1
in web, not 19.3.1: react-debounce-input 3.3.0 allows react ^15.3.0 || 16 || 17
|| 18 only`. `v` and `--version` go past it with a warning. These do not hold an
update:

- a package that the same update removes or replaces with a version that fits;
- under npm, a package whose dependents allow another version that fits, because
  npm resolves it again;
- under npm, a package below one that does not ask for the peer itself, because
  npm installs a second copy of the peer there.

Everywhere else the update goes on. When Guget writes the lockfile, it warns once
and counts the others: `react-debounce-input 3.3.0 allows react ^15.3.0 || 16 ||
17 || 18 only, gets 19.3.1 (+1 more)`. It says nothing when a setting accepts the
peer, or when the lockfile is left to a restore, where the tool gives its own
warning. `yarn.lock` of yarn 1 records no peers, so there Guget warns only about
packages it has looked up or finds in `node_modules`.

## Restore and update the lockfile

`r` in the TUI, `guget restore`, and `--restore` on `add`, `update`, and
`remove` restore the project the way its users do, once in the folder that
holds the lockfile (a workspace's root): `npm install --no-audit --no-fund`,
`pnpm install`, `yarn install`, or `bun install`, chosen by the lockfile.
A project without one gets the command of its package manager, as under
[which package manager Guget follows](#which-package-manager-guget-follows).
The install fills `node_modules`, updates the lockfile to match the
manifests, or creates it, and runs the packages' install scripts, so
restore only a project you trust. Opening a project runs nothing. A Deno project has no restore.

With `package-lock.json` and no npm on `PATH`, the restore runs
`bun install --no-save` when Bun is there. Bun installs the versions
`package-lock.json` locks, and `--no-save` keeps it from writing a
`bun.lock` beside it. With neither, the restore fails with `neither npm
nor bun is installed or on PATH`.

Each tool runs only the install scripts the project allows: npm 12 those
its `allowScripts` approves, pnpm those approved with `pnpm approve-builds`
(`pnpm approve` in pnpm 12), and Bun its trusted dependencies. A package
whose script did not run, such as esbuild fetching its binary, may leave the
project unable to build, so the TUI's restore says so after its success:
`✓ Restored web · npm skipped esbuild's install script (allowScripts); l for
logs`. The log says how to allow the script; restore again after allowing
it. npm 11 only warns that a script is "not yet covered by allowScripts"
and still runs it, so that warning is no notice. `guget restore`, and
`--restore` after an edit, warn with the text the log has, on stderr and in
the JSON `warnings`.

pnpm 11 and 12 fail the install instead, because their `strictDepBuilds`
setting is on by default. `guget restore` then exits 6 with pnpm's error,
such as `ERR_PNPM_IGNORED_BUILDS` naming esbuild, though `pnpm-lock.yaml` is
written. Approve the build with `pnpm approve-builds` (`pnpm approve` in
pnpm 12) and restore again, or set `strictDepBuilds: false` in
`pnpm-workspace.yaml` to get the warning above.

Guget edits manifests, catalogs, and overrides itself, and runs nothing
after an edit. An add, a removal, or an update, in the TUI or with
`guget add`, `update`, or `remove`, also writes the project's lockfile, as
the package manager would write it after the edit without installing:

| Lockfile | Written as |
| --- | --- |
| `package-lock.json`, `npm-shrinkwrap.json` | `npm install --package-lock-only`, npm 11 and 12 |
| `pnpm-lock.yaml` | `pnpm install --lockfile-only`, pnpm 9 to 12 (12 from 12.15) |
| `bun.lock` | `bun install --lockfile-only`, bun 1.3 and later 1.x |
| `yarn.lock` (yarn 1) | `yarn install`, yarn 1.22 |
| `yarn.lock` (yarn 4) | `yarn install --mode=update-lockfile`, for the yarn `packageManager` names, 4.1 and later 4.x |
| `deno.lock` | `deno install`, deno 2.9, lockfile version 5, for the `npm:` packages of every `package.json` in the workspace, peers included; keeps jsr packages, remote modules, redirects, and `deno.json` imports |

Guget resolves the tree itself, asks the registries the project's
configuration names, and runs no package manager. It never creates a
lockfile: a project without one gets none. With `package-lock.json`, an
update inside the declared range is `npm update`'s own move, and changes
only the lockfile. `node_modules` waits for `r`: `✓ Updated alpha to 2.0.0
(2 files); r restores`.

A version you pick with `v` or `--version` is also the version the lockfile
takes, lower or higher than the one it holds. With `^7.6.0` locked at 7.8.6,
`guget update semver --version 7.3.0` writes `^7.3.0` and locks 7.3.0, with
the transitive packages that move with it, as `npm install semver@7.3.0`
does. A package that needs the higher version gets its own copy of it.
`bun.lock`, `yarn.lock`, and `deno.lock` are what `bun add`, `yarn add` or
`yarn up`, and `deno install` write for that version, with the range Guget
wrote. In a pnpm workspace only the project you picked the version for moves,
as with `pnpm add` in its folder.

Guget leaves `package-lock.json` to the restore when:

- its `lockfileVersion` is 1;
- a dependency from git, a tarball URL, or a directory has to be resolved
  again;
- npm's order would decide which `overrides` apply to a package (two
  nested rules reach it), or an `overrides` key has a range npm cannot
  compare;
- an override changes a root dependency (npm's `EOVERRIDE`);
- `.npmrc` sets `legacy-peer-deps`;
- a workspace is not in the lockfile yet;
- peer dependencies keep replacing each other, so the tree never settles; `npm
  install` can run forever on such a project;
- a registry does not answer, or npm would refuse the tree (`ERESOLVE`), also
  without the old entries of the edited packages.

npm can refuse an edit only because of what the old `package-lock.json`
holds, as when `eslint` and its plugins move across a major version together.
Guget then writes what `npm uninstall` and `npm install` of the edited
packages write. Packages the edit does not change keep their locked versions
where npm would keep them. The log says it: `package-lock.json: old entries
removed to resolve: eslint, eslint-plugin-react-hooks`.

Guget writes `pnpm-lock.yaml` version 9.0 for projects that pin pnpm 9,
10, 11, or 12 from 12.15.0, or pin no version. A release newer than the
ones Guget was compared with, or a range, is written as the newest compared.
Without a pin it writes only what pnpm 11 and 12 both would. pnpm 12 keeps the deprecation and `libc`
of packages whose parent it does not resolve again, and so does Guget. The
document pnpm 12 writes for itself ahead of the lockfile
(`packageManagerDependencies`) is kept as it is when it records the pinned
pnpm. It follows `catalog:` entries and plain overrides
(`name: version`) in `pnpm-workspace.yaml`, or `pnpm.overrides` in
`package.json` under pnpm 10. Like pnpm, it also updates other packages'
deprecation notices from the registry, and their `libc`, which pnpm
records from 10.28.2 on for packages it reaches as optional. When versions
already in the lockfile serve everything an edit adds or changes, pnpm 11.29
and later and pnpm 12 change only the project's entries and drop what nothing
uses. The other packages keep their versions and deprecation notices, and
Guget keeps them too. It resolves
peer dependencies as pnpm does: suffixes such as `pp@1.0.0(react@18.2.0)`,
nested and optional peers, peers from the workspace root or a workspace
project, peer cycles, and missing peers pnpm installs from a version already
in the tree. A release-age gate counts for every package it resolves, and a tag
that names a version held back stands for the older one pnpm takes. pnpm 11 and
12 hold versions back for a day unless a setting says otherwise. pnpm adds dependencies and peers to some packages that leave them
out of their own manifest, such as `supports-color` to `debug`. Guget adds the
same ones the project's pnpm does. `ignoreCompatibilityDb: true` turns that
off, and so does `ignore-compatibility-db=true` in `.npmrc` under pnpm 9
and 10. Settings at pnpm's
defaults are followed, and so is `link-workspace-packages=true` when no
dependency names a workspace project. Guget leaves `pnpm-lock.yaml` to the
restore when:

- its lockfile version is not 9.0, or the project pins pnpm 8 or earlier,
  13 or later, or pnpm 12 before 12.15.0;
- a release-age gate holds back every version a range allows, because pnpm 11
  and 12 then take a new one and list it in `minimumReleaseAgeExclude`;
- a release-age gate holds back a tag's version, and which older version pnpm
  takes for it depends on a deprecation that was taken back;
- under pnpm 9, or 10 before 10.5.0, `pnpm-workspace.yaml` sets `overrides`
  or `minimumReleaseAge`, which those do not read, or a catalog is used
  before pnpm 9.5.0;
- the lockfile read does not come out of Guget's peer resolution as it is,
  or has patched or linked snapshots;
- pnpm would install a missing peer that a project also names or that two
  packages ask for in ranges with no version in common;
- pnpm may pick an optional peer again, because its versions or ranges
  changed, and the project pins pnpm 11 before 11.7.0, 11.28.6, 12.20.1 to
  12.20.x, or 12.23.1 to 12.24.x. For other releases Guget picks the version
  pnpm does, except where the packages that ask for it have ranges with no
  version in common under pnpm 9 and 10, or a package below a project brings
  another version;
- before pnpm 10.20.0, a project misses a peer that a package below it got at
  another version, which pnpm may install for the project, or that the workspace
  root has at a lower version than pnpm knows of;
- a project took an optional peer from the workspace root under pnpm 9 or 10,
  and the root no longer has it;
- under pnpm 11 and 12, a package has an optional peer installed outside its
  range, and it had one in the lockfile or the workspace root brought it;
- under pnpm 11 and 12, the workspace root has an optional peer outside the
  range a project's package asks for, and a package below brings it too;
- `strictPeerDependencies` is on and the edit leaves a package with a peer
  outside its range, because `pnpm install` fails then. A version you pick with
  `v` or `--version` is written under pnpm 9 to 11, because `pnpm add` only
  warns there;
- pnpm may merge peer variants (`dedupe-peer-dependents`), keep a peer at
  the version the lockfile had under pnpm 11 and 12, or resolve peers through
  an alias;
- two projects give a package in a cycle of peers other peers, and the project
  pins pnpm before 11.28.12 or pnpm 12 before 12.21.0, which write both under
  one name;
- packages lead to each other on so many paths that working out their versions
  would take minutes;
- a package lists a name as both an optional peer and a dependency, and the
  project pins pnpm 11.28.0 to 11.28.6, or the edit removes what brought the
  peer under a later release;
- a package only a missing peer reaches would get other dependencies, as
  pnpm resolves it again;
- pnpm's result would depend on the order its downloads finish, or on the order
  it resolves packages;
- an override names a parent (`a>b`) or a version, changes to a range, or
  is removed;
- an override that names a package's peer is added, changed, or removed under
  pnpm 11 or pnpm 12 before 12.21.0, or is removed under a later pnpm 12;
- a dependency of a dependency has to move without an override;
- the project pins pnpm 11.18 to 11.28 or 12.15 to 12.19, which may keep a
  locked version that later releases resolve again;
- `packageManager` names no exact pnpm 11 release, or no pnpm at all, and only
  later 11 releases add dependencies to a package the edit brings, such as
  `notistack` 3;
- under pnpm 9, 10, or 11 before 11.28.1, a workspace project has the name and
  version of a package pnpm adds dependencies to;
- no pnpm is pinned and `.npmrc` sets `ignore-compatibility-db=true`;
- the workspace has a `.pnpmfile.cjs`, `patchedDependencies`,
  `packageExtensions`,
  `resolutions`, a setting off its default that changes the lockfile (such
  as `auto-install-peers=false`, `dedupe-peers`, `trustPolicy`,
  `prefer-frozen-lockfile=false` under pnpm 11 and 12, or
  `supportedArchitectures.libc`), `minimumReleaseAgeExcludePrune` that
  would prune an entry;
- under pnpm 11, the edit makes pnpm resolve again but brings no new version
  of a project's own dependency, and a package's deprecation or `libc`
  changed since the lockfile was written;
- under pnpm 12, a catalog or override changes, or a package is both kept
  and resolved again, and its deprecation or `libc` changed since; a
  project names a version below one locked for another package; a new
  package needs a locked one whose own dependency pnpm 12 may resolve again;
  a project's new range allows the locked version and a higher one that pnpm
  12 may take; a package may share the version pnpm 12 installs for a missing
  peer; a new package's peer is outside the version a project has of it, and the
  project's range allows others; or a package links to the workspace root.

When an edit rules out the version `pnpm-lock.yaml` has for a missing peer,
Guget picks it again as pnpm does and logs its name. Projects the lockfile
does not list yet are added, and those that are gone are dropped, in yarn 4's
`yarn.lock` too. `bun.lock` gets new projects as well, and Guget leaves it to the
restore when a project it lists is gone, because `bun install` fails then.

When no copy in the tree fits a new package's peer, Guget adds the version bun
installs for it, and leaves out an optional peer as bun does. When an edit
takes away the copy of a locked package's peer, that peer stays without one, as
bun leaves it.

Guget follows the bun that `packageManager` names; bun 1.5 and later 1.x
write as 1.4 does, and bun before 1.3 is left to the restore. Without one, a version 2 `bun.lock` is bun 1.4's, and a version 1
lockfile is written only when both releases write the same. A lockfile from
bun 1.2, without `configVersion`, gets `"configVersion": 0`, as bun 1.3 and
later write it. Guget leaves
`bun.lock` to the restore for:

- a peer bound to a workspace;
- a few edits where bun may bind a dependency or peer to another copy than
  Guget expects: mostly a package installed for a peer, when the packages above
  provide that peer in different ways, when the version is a pre-release, or
  when a dependency moved down;
- a project that lists one package as a dependency and as a peer, in ranges no
  one copy fits, when `bun.lock` has version 1;
- an edit that leaves no package, because bun then deletes `bun.lock`;
- under bun 1.3, a new package whose dependency more than one version in
  the tree fits, because bun 1.3 takes the one the registry answers with
  first; a new package's peer that another new package's peer would install
  at another version, for the same reason; a peer the package's folder does not
  reach, which bun 1.3 lists as optional; a package that only an optional peer
  keeps in `bun.lock`; dist-tag
  dependencies (`latest`) on one name that the projects hold at two
  versions, which bun 1.3 may resolve again; and a dependency of a workspace whose
  path has at most two characters, when an edit elsewhere moves the package
  and the workspace's range allows it;
- an optional peer dependency that `package.json` adds or changes;
- patched dependencies, when bun would move the new packages' dependencies
  onto fewer versions;
- a new project with a `bin`, or with no name or one the lockfile already has;
- overrides other than a package name to a version range, overrides of a
  package that another one has as a peer, an override that `package.json`
  removes, and one it adds or changes when the name is a workspace or an
  optional dependency, or when, under bun 1.3, another range changes only in
  how it is written;
- a range that names a pre-release and has build metadata, or starts with a
  partial version, such as `1 || ^2.0.0-b.1`, when bun's choice depends on
  `latest`; and, under bun 1.3, a bare version after another comparator, such
  as `>=1.0.0 2.0.0`;
- bundled dependencies in `package.json`; catalogs and
  `patchedDependencies` outside the root's; `catalog:default`, and catalog
  entries other than a version range;
- a package that bundles only some of its dependencies, or bundles a peer;
- git, file, or tarball dependencies;
- a release-age gate that holds a version back;
- `bunfig.toml` install settings that change resolution;
- a dependency of a dependency that has to move;
- a lockfile version other than 1 or 2 (bun writes 3 only for scoped
  overrides).

`bun.lockb` is always left to the restore.

Under yarn 4, a fix of a dependency of a dependency moves as `yarn up -R`
would, and Guget downloads a new package's tarball for its `checksum`. Yarn 4
adds dependencies to some packages too, and Guget locks the ones the project's
yarn adds.
Guget leaves `yarn.lock` to the restore for:

- `resolutions` other than a registry range for `name`, `**/name` (yarn 1),
  `parent/name`, or `name@range` (yarn 4); under yarn 1, also a
  `parent/name` whose parent another package depends on, a pattern both a
  resolution and the root (or another parent) ask for, and `flat`;
- yarn 4 without a `packageManager` that names its version;
- a new package under a compressed cache (`compressionLevel` other than 0);
- `packageExtensions`, `enableTransparentWorkspaces`, or `defaultProtocol` in
  `.yarnrc.yml`;
- a range that allows only versions a [release-age gate](#release-age-gates)
  holds back, which `yarn install` refuses too;
- a new patch, including the ones yarn adds to typescript, resolve, and
  fsevents itself;
- a dependency from git, a URL, or a directory;
- a yarn 4 lockfile with CRLF line endings;
- a case where yarn's own resolution order decides what it writes.

Guget leaves `deno.lock` to the restore when:

- it is not version 5, or has `links` or `packageJson` fields other than
  `dependencies`;
- a `package.json` sets `overrides` or `resolutions`, or has a dependency
  from git, a URL, or a directory;
- a `deno.json` sets `links`, `patch`, `scopes`, `lock`, or `importMap`, its
  imports differ from the lock, or both `deno.json` and `deno.jsonc` exist;
- the edit makes deno resolve again an `npm:` package that only a jsr
  package or the code asks for;
- a case where deno's own resolution order decides which peers a package
  gets.

Where one version of a package suits every requirement after the edit, deno
moves them all to it, also those locked at a higher version. Guget does the
same and logs which packages lost their old entry.

`guget update` of a vulnerable transitive package writes its fix the same
way: a lockfile move, a parent update, or an override, and the lockfile
with it. With `--version`, `package-lock.json` and yarn 4's `yarn.lock` take
exactly that version when every range allows it. Otherwise Guget writes an
override, or changes the one that is there, a `**/name` key of `resolutions`
included.

The status line then says why, as in `package-lock.json is left to restore:
package-lock.json version 1 has no packages map`, and the lockfile stays
behind until the restore above updates it: `lockfile behind, r restores`,
and the CLI's `lockfilesBehind` lists it. A Deno project has no restore:
deno updates a `deno.lock` Guget left behind on its next run.

When Guget leaves `package-lock.json` to the restore, an update inside the
range waits for it: in the TUI, `r`; on the command line, `--restore` on
the same `guget update`. That restore runs one command in place of `npm
install`:

```bash
npm update react react-dom --no-save --no-audit --no-fund
```

`npm update` installs the whole tree as `npm install` does and moves the
named packages; `--no-save` keeps `package.json` as written.

When a restore moves a package that other packages ask for as a peer
dependency, such as `react` across a major version, npm may override their
peer requirement and say so only in a warning (`ERESOLVE overriding peer
dependency`). The TUI then says it after the success, `✓ Restored web · npm
warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more); l for
logs`, and the log adds that a later `npm install` may refuse the tree
(`ERESOLVE`) until the packages agree. The CLI shows npm's own warning among
its output.

npm runs with `--no-audit --no-fund` and `npm_config_update_notifier=false`
in every restore: Guget checks vulnerabilities
itself, so npm's audit request, its funding message and its check for a
newer npm only cost time, up to a minute on a slow network. pnpm runs
without its check for a newer pnpm (`updateNotifier`), and Yarn 2 and later
without telemetry (`YARN_ENABLE_TELEMETRY=0`). None of these changes what
the tool resolves or writes.

In CI, pnpm and Yarn 2 and later refuse to install when the lockfile is
behind `package.json`. `guget restore` updates it there too: it runs
`pnpm install --no-frozen-lockfile`, and Yarn with
`YARN_ENABLE_IMMUTABLE_INSTALLS=0`.

## Dependency trees

`t` in the TUI lists what one version of a package declares, from its
registry document: `dependencies`, `optionalDependencies`, and
`peerDependencies`, with optional peers marked.

`T` and `guget list --include-transitive` read the lockfile and show every
package the project reaches, at the version the lockfile resolved. A
workspace member the project links to is part of its tree, with that
member's own dependencies, development ones included. Peers appear where
the tool installed them: npm, pnpm, and bun install peers, and yarn does
not. The tree matches `npm ls --all`, `pnpm list --depth Infinity`, and
`yarn info -AR` under yarn 4. `yarn list` under yarn 1 and `bun pm ls`
print the `node_modules` folders rather than who needs what, but list the
same packages.

A project whose lockfile is missing, or does not fit `package.json`, gets the
tree Guget resolves from the registry, marked `approximate`. Versions the
lockfile has are kept where they still fit. See [where a package graph comes
from](../cli.md#where-a-package-graph-comes-from).

## Limits

- Guget does not read a tree from a `deno.lock` before version 4, or from
  a `package-lock.json` of lockfile version 1.
- A deno project needs a `package.json`: Guget does not read the `npm:`
  imports of `deno.json`.
- Aliases (`npm:`), workspace links, local paths, git, and URL specs cannot
  be updated, but can be removed.
- `add` writes the save prefix and the version you give. It does not write
  an exact version for a non-latest pick under pnpm, yarn, or bun, and it
  does not follow pnpm's `savePeer`.
- `remove` removes one declaration, not every section that names the
  package.

## Troubleshooting

**The tree is `approximate`, or says the lockfile is out of date.** The
lockfile is missing or does not fit `package.json`. Run `npm install`,
`pnpm install`, `yarn install`, or `bun install` in the workspace root.

**The tree says `package-lock.json` version 1 has no packages map.** Run
`npm install` with npm 7 or later to upgrade the lockfile.

**The tree says `bun.lockb` is a format version Guget does not read, or
that it is damaged.** Run `bun install --save-text-lockfile` to write
`bun.lock`, or `bun install` to write `bun.lockb` again.

**A private registry refuses access.** Check that the credential's key
matches the registry URL exactly, including the port and path, such as
`//npm.corp.example/npm/:_authToken=...`. Under yarn 4, the token belongs in
`.yarnrc.yml`, not `.npmrc`. Check that every `${NAME}` the credential uses
is set. Under pnpm 11, a `${NAME}` in the workspace's own `.npmrc` is not
replaced: move that line to `~/.npmrc` or pass the token in
`pnpm_config_//<host>/:_authToken`. `guget sources --ecosystem npm` shows
whether Guget found a credential for each registry.

**Search finds only one package, or nothing.** The registry has no search,
so Guget looks up the exact name. Type the package's full name, with its
scope.

**`add` says the package is already in another section.** Your package
manager refuses or cannot do that move. Remove the package from that
section first, then add it.

**A frozen install fails after a change.** The lockfile was not updated:
Guget left it to the restore, and the status line said why. Run
`guget restore --file <manifest>`, or the command in
[restore and update the lockfile](#restore-and-update-the-lockfile).
