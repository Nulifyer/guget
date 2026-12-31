# Manage packages from the CLI

Use a command after `guget` to run without opening the TUI. In your project's
directory, the everyday commands need no flags:

```bash
guget list                 # what the project uses
guget outdated             # what has an update
guget audit                # what is vulnerable, transitive packages included
guget update               # update everything that is outdated
guget update vitest        # update one package
guget add zod              # add the newest version that works here
guget remove zod
guget restore              # npm install, dotnet restore, uv sync, ...
```

Each covers the directory you run it in and everything below it: one project
in that project's directory, and all of them at the root of a repository.
[Choose project scope](#choose-project-scope) says how to narrow that. Add
`--dry-run` to see an edit first. The rest of this page is what the flags are
for.

The examples below
assume `./src` is your workspace and `src/App/App.csproj` is a project inside it.
Replace package IDs, versions, and paths with your own.

```bash
guget version
guget help
guget help update
guget update --help
```

`--help` and `-h` print a command's usage on stdout and exit 0 for every
command. The help lists every flag the command accepts, with its default, and
the fields its templates can use. Every command's help has the same sections
in the same order: usage, what the command does, aliases, options, the
command's own topics, what it does in each ecosystem, the TUI keys that do the
same, exit status, and template fields.

On a terminal the help wraps to the window, up to 100 columns, and uses the
theme's colors for headings. Piped or redirected, it is plain text 80 columns
wide with the same layout.

Workspace flags may come before the command. These two lines are equivalent:

```bash
guget --project ./src list
guget list --project ./src
```

Without a command, `guget` and `guget ./src` start the TUI. Guget's
own CLI output is never colored, except help on a terminal. `--no-color` is
accepted everywhere: it turns that off, and asks the tools a restore runs to
print without color too, as `NO_COLOR` and the `color` setting do. Output that
does not go to a terminal is plain without the flag.

Every command also covers npm, LibMan, Go, Cargo, Python, and Maven/Gradle
projects; see [other ecosystems](#other-ecosystems). Each command's help has a
table of what it reads or runs in each ecosystem.

## Commands and aliases

Guget uses one word for each action, in every ecosystem and in the TUI:

| Command | Does | Aliases |
| --- | --- | --- |
| `list` | List the packages of every project. | `ls`; `outdated` is `list --outdated`; `audit` is `list --vulnerable --include-transitive` |
| `show PACKAGE` | Show one package across projects. | `info` |
| `why PACKAGE` | Show the paths from direct packages to a package. | |
| `graph [PACKAGE]` | Draw the package graph: what requires what. | |
| `search QUERY` | Search the workspace's sources. | |
| `add PACKAGE` | Add a package to a project. | |
| `update [PACKAGE]` | Update one package, or every outdated package. | `upgrade` |
| `remove PACKAGE` | Remove a package. | `uninstall`, `rm` |
| `restore` | Make projects ready to build, as `dotnet restore` and `npm install` do. | `install` |
| `sources` | Show the sources each ecosystem uses. | |
| `config` | Show or change settings. | |
| `detect` | Report the ecosystems in the workspace. | |
| `completion SHELL` | Print a completion script for bash, zsh, or fish. | |
| `self-update` | Update the Guget executable. | |
| `version` | Print the Guget version. | |
| `help [COMMAND]` | Show help for Guget or one command. | |

An alias runs its command, with the same flags and help, so
`guget outdated --project ./src` is `guget list --outdated --project ./src`.
`install` restores, as `npm install` with no arguments does; it does not add a
package. Use `add` for that.

## Inspect packages

```bash
guget list --project ./src --format json
guget show Newtonsoft.Json --project ./src --format json
```

`list` returns one row per project, package, and target framework for .NET
projects, and one row per declaration for the projects of
[other ecosystems](#other-ecosystems). Rows are sorted by package ID ignoring
case, then ecosystem, then project path, then framework. Listing
distinguishes the requested version expression from the restored version.
Guget reads both without running `dotnet`: the requested version from the
project files, and the restored version from the `project.assets.json` the
last restore wrote. A project that was never restored, or whose restore is out
of date, has `null` resolved versions; a warning explains why and gives the
`guget restore` command, and the command exits 7. A package that an MSBuild
SDK package adds, such as `MSTest.Sdk`, is read from that SDK's files in the
NuGet package folder and listed with `editSupported: false`; when the SDK
package is not there yet, a warning says to restore. Only `restore` runs
`dotnet`: `list`, `show`, `why`, `graph`, `add`, `update`, `remove`, and their dry
runs read and edit files themselves. Inspect `warnings` before relying on
such a result.

`show` of a package that no project references is not an error. It exits 0
with an empty `packages` array and a warning, so test for emptiness.

Filter a listing by framework, or include transitive dependencies:

```bash
guget list --project ./src --framework net8.0 --format json
guget list --project ./src --direct --format json
guget list --project ./src --include-transitive --format json
```

`--include-transitive` adds a row for each package a project installs but
does not declare, with `direct` set to `false` and `resolvedVersion` set.
Guget runs no package manager for them; see [where a package graph comes
from](#where-a-package-graph-comes-from).

In ecosystems other than NuGet, transitive rows are assessed like declared
ones, through the project's own registries: a package from a private registry
or scope is asked about only there and never reaches a public service or
OSV. `--outdated`, `--vulnerable`, and the other filters apply to them.
Each transitive row has `paths`: up to three shortest chains from a package
the project declares, such as `express 4.17.1 > qs 6.7.0`. A .NET row has
one row per target framework, with that framework's paths. To fix a
vulnerable one, see [fix a vulnerable transitive
package](#fix-a-vulnerable-transitive-package).

### Find why a package is installed

`why` shows how a package reaches each project: one row per path, from a
package the project declares to the package you name, shortest first.

```bash
guget why minimist --project ./src
guget why minimist --project ./src --format json
```

```text
ECOSYSTEM  PROJECT  VERSION  PATH
npm        web      1.2.8    mkdirp 0.5.6 > minimist 1.2.8
npm        web      0.0.10   optimist 0.6.1 > minimist 0.0.10
```

A declared package is a path of one. Each project shows at most 10 paths;
a warning says when there are more. The paths come from the graph `T` shows
in the TUI.

A restored .NET project's paths come from the `project.assets.json` restore
writes, where `dotnet nuget why` reads them: in `obj/`, or wherever the project's
`BaseIntermediateOutputPath`, `MSBuildProjectExtensionsPath`,
`ProjectAssetsFile`, or artifacts output puts it. A project reference is a
step on a path. When a project's target frameworks resolve a package along
different paths, each row names its frameworks in `targetFramework` and the
table adds a `FRAMEWORK` column; when every framework has the same paths,
`targetFramework` is `null`.

Each JSON row has `ecosystem`, `project`, `projectPath`, `package`, `version`,
`targetFramework` (NuGet only), `direct`, `path` (a list of `name` and
`version`, root first), `chain` (the path as text), `from` (the lockfile, or
what Guget built the graph from, such as `go.mod files`, `POM files`, or
`build.gradle and POM files`, or `requirements.txt and package metadata`), and
`approximate` (`true` when Guget resolved the graph itself). A package
no project installs gives an empty `paths` array and a warning.

### Where a package graph comes from

`why`, `graph`, `list --include-transitive`, the fix plan of `update
PACKAGE`, and `T` in the TUI read the same graph, chosen the same way in every
ecosystem. None of them runs a package manager or writes a file.

| The project | Its graph |
| --- | --- |
| Has a lockfile, or a .NET restore, that fits its manifest | Read from it, offline. |
| Has none, or one that is out of date | Guget resolves it from the manifest and the published metadata. Versions an outdated lockfile has are kept where they still fit. The rows are `approximate`, and a warning names the projects. |
| Has an outdated one that Guget cannot resolve, such as offline | The old graph, with a warning that says what no longer fits and how to restore it. The command exits 7. |
| Has none, and Guget cannot resolve it | None. A warning says why, its declarations still appear, and the command exits 7. |

When only some packages cannot be looked up, or no version of one fits every
requirement on it, the graph has the rest, a warning names what is missing,
and the command exits 7. A result that is only `approximate` exits 0. The
package manager can resolve such a graph differently.

Go's graph is always built from `go.mod` files and Maven's from POM files,
as those tools do, so neither is an estimate. A Gradle lockfile lists versions
but not what requires what: Guget takes the versions from it and the lines
from the build script and published metadata.

`list` without `--include-transitive` reads what is on disk and resolves
nothing: an unrestored .NET project has no resolved versions there.

### Draw the package graph

`graph` draws the resolved graph `T` shows in the TUI. Columns run from left
to right, and lines go from each package to the packages it requires. With
several projects, the graph starts at the projects. A package at one version
is one node, so you can see which projects share it. Projects of several
ecosystems are drawn in bands, one per ecosystem under a rule with its name.
With `--file`, or in a workspace of one project, the graph starts at the
packages the project declares.

```bash
guget graph --project ./src
guget graph serde_json --hops 1 --project ./src
guget graph --file web/package.json --format json
```

```text
All Projects · serde_json · 1 hop · 10 of 356
  required by                                      requires
  axum 0.8.9 ━━━━━━━━━┓                        ┏━▶ itoa 1.0.19
  juiced-rust-tests ━━┫                        ┣━▶ memchr 2.8.3
  juiced-service ━━━━━╋━▶›serde_json 1.0.154 ━━╋━▶ serde 1.0.229
  reqwest 0.12.28 ━━━━┛                        ┣━▶ serde_core 1.0.229
                                               ┗━▶ zmij 1.0.23
```

With `PACKAGE`, the drawing is that package and what is `--hops` steps from it
each way (2 by default): what requires it on the left and what it
requires on the right, with its own lines heavy. Names are shortened to fit
`--width` columns, by default the terminal's width; `--width 0` does not
shorten them.

The drawing is the output in a terminal. Files and pipes get one row per
package as TSV, and `--format json` gives the same rows under `nodes`. Each row
has `id`, `ecosystem`, `kind` (`project`, `direct`, `local` for a workspace
project that one graph references, or `package`), `name`, `version` (`null`
for a project), `projects` (the projects whose graphs have it), and
`requires` (the ids of what it requires). JSON rows add `frameworks` for a
package that a multi-targeting project resolves in only some of its target
frameworks. See [where a package graph comes
from](#where-a-package-graph-comes-from) for projects without a current
lockfile or restore. A package that no graph has gives an empty `nodes` array
and a warning.

### Show the published versions of a package

```bash
guget show react --project ./src --versions --format json
```

`show --versions` also asks the sources of the projects that declare the
package which versions they publish. The JSON document then has a
`versions` array with every version the TUI's version picker (`v`) lists, in
the same order, newest first within each ecosystem. Table, TSV, `jsonl`,
and template output print one row per version instead of one per
reference. Version rows have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | Ecosystem of the source that lists the version. |
| `version` | Version as the ecosystem writes it. |
| `published` | Publication time in RFC 3339, or `null` when the source does not say. |
| `deprecated` | Why the version should not be used (a deprecation, yank, or retraction), or `null`. |
| `withdrawn` | `unlisted`, `yanked`, or `retracted`, in the ecosystem's own word, when the registry took the version back, or `null`. |
| `prerelease` | `true` for a version the ecosystem treats as a prerelease. |
| `source` | Source or registry that lists the version. |

`show --versions` leaves out what the picker leaves out: yanked crates, and
yanked Python versions other than the one a project uses.

A source that cannot answer adds a warning that names it, `metadata for
Contoso.Core may be incomplete: source corp wants credentials, and none were
found for it`, and the command exits 7. When no source supplies a version of the
package, it exits 3.

### Find outdated, vulnerable, and deprecated packages

```bash
guget list --project ./src --outdated --format json
guget list --project ./src --vulnerable --format json
guget list --project ./src --deprecated --vulnerable --format json
guget list --project ./src --metadata --format json
```

A plain `list` reads only the workspace. These flags also fetch package
metadata from the configured HTTP sources and fill the update, vulnerability,
and deprecation fields of each row:

| Flag | Rows kept |
| --- | --- |
| `--outdated` | Rows with an `updateTarget`: a newer version that `update PACKAGE` would write, or that a read-only row could take. |
| `--vulnerable` | Rows whose version has a known vulnerability. An informational advisory, such as an unmaintained crate, does not count. |
| `--deprecated` | Rows whose version is deprecated. |
| `--metadata` | Every row; only fills the fields. |

The filters combine as "any of": `--deprecated --vulnerable` keeps rows that
are deprecated, vulnerable, or both. `dotnet list package` accepts only one of
its matching options at a time.

`--vulnerable` and `--deprecated` judge the restored version, as `dotnet list
package` does, or the requested version when the project is not restored.
`--outdated` compares with the version in the project file, because that is the
one `update` changes. A project that asks for 1.0.0 and restores 2.0.0 is
outdated when `update PACKAGE` would write 2.0.0. A row's update target
depends on the [update target](settings.md#update-target) setting; override it
for one run with `--update-target`:

```bash
guget list --project ./src --outdated --update-target stable --format json
```

With `--update-target stable`, `updateTarget` is the `Latest` version that
`dotnet list package --outdated` reports for a stable reference, unless another
package or a linked project keeps `update PACKAGE` below it. For a
reference on a prerelease, it is the `Latest` that
`dotnet list package --outdated --include-prerelease` reports until a stable
version newer than the reference is listed, and then the newest stable. See
[update target](settings.md#update-target). The default, `compatible-stable`, also requires a version that every
target framework of the projects sharing the version can use. Those are all the
projects whose version comes from the same file, such as a shared
`Directory.Packages.props`, because one update changes them together.

For each project, Guget asks every source that the project's own NuGet
configuration and package source mapping allow and merges their versions, as
NuGet does. A project never gets a version from a source that only another
project in the workspace uses. Unlisted versions never count. Vulnerabilities and
deprecation apply to the exact version a row uses. A `PackageDownload` row is
never assessed: its fields stay `null` and no filter keeps it.

Vulnerabilities follow [NuGet audit](sources.md#vulnerability-sources). Each
source's package metadata reports some. Guget adds the vulnerability data of
the `<auditSources>` in NuGet.Config, or of the package sources when there are
no audit sources, as restore does. Then each project's settings apply:

- `NuGetAudit` set to `false` hides every vulnerability of the project's rows.
- `NuGetAuditLevel` (`low`, `moderate`, `high`, or `critical`) hides lower
  severities.
- A `NuGetAuditSuppress` item hides the advisory whose URL it names exactly.

Fetching metadata stops after 30 seconds and the command exits 124, unless
you pass `--timeout`, which then bounds the whole command. When the metadata
of some packages is missing, for example because a package is on no source or
one source failed, those rows keep `null` fields, filters drop them, a warning
names them, and the command exits 7. When every source fails, it exits 3.
When a source's vulnerability data cannot be read, a warning names the source
and the command exits 7. A row with no advisory from another source then has
`vulnerable: null` and the reason in `advisoryError`. An
audit source that publishes no vulnerability data only gets a warning, as in
restore (NU1905).

Sources that need a sign-in, such as Azure Artifacts, get credentials from
NuGet credential providers without prompting. Pass `--interactive` to `list`,
`show`, `search`, `add`, or `update` to let a provider ask you to sign in, as
`dotnet restore --interactive` does. The provider prints a device code and a
sign-in URL on stderr and waits until you finish. With `--interactive`, only
`--timeout` limits the wait.

Package rows have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | `nuget`, or the [other ecosystem](#other-ecosystems) of the row. |
| `project` | Project file name. |
| `projectPath` | Absolute project path, as the workspace scan found it. |
| `package` | Package ID. |
| `requestedExpression` | Version or range as written, or `null` for transitive rows. |
| `resolvedVersion` | Version chosen by the last restore, or `null` when unknown. |
| `versionOwner` | File that owns the version, or `null` when unknown. |
| `ownerPath` | Alias of `versionOwner`, kept for compatibility. |
| `referenceOwner` | File that declares the reference, or `null`. |
| `targetFramework` | Target framework of this row, or `null` when the project declares none. |
| `targetFrameworks` | The same framework as a one-element array, or `[]`. |
| `platform` | What the project declares it runs on, the limit `updateTarget` is judged against, named the same way in every ecosystem: the target framework (once metadata is fetched, every framework the reference applies to, such as `net48, net8.0`), `node >=18`, `python >=3.8`, `rust 1.70`, `go 1.20`, or `java 17` (once metadata is fetched, for a Maven project whose release a parent POM in a repository sets). `null` when the project declares none or Guget cannot read it, and for LibMan, which has no such check. |
| `direct` | `true` for direct references, `false` for transitive packages. |
| `paths` | For a transitive row, up to three chains from a declared package, as text. Left out otherwise. |
| `approximate` | `true` when the row's resolved version comes from a graph Guget [resolved itself](#where-a-package-graph-comes-from), because the lockfile or restore is missing or out of date. Left out otherwise. |
| `implicit` | `true` for references added by the SDK. |
| `editSupported` | `true` when Guget can edit this reference. |
| `editReason` | Why the row is read-only, or `null`. |
| `locked` | `true` for an exact pin, which `update --all` skips: `[1.2.3]` (NuGet, Maven), `=1.2.3` (Cargo), `===1.2.3` (Python), `strictly` or `1.2.3!!` (Gradle). An exact version a tool writes by default, such as npm's `1.2.3` or Python's `==1.2.3`, is not one. |
| `held` | `true` for a range narrowed on purpose, which Guget treats as pinned by its range: a NuGet float such as `1.2.*` or `1.2.*-*`, or a range with an upper bound such as `[1.0,2.0)`. Other ecosystems set it too; see [pinned ranges](#pinned-ranges). |
| `global` | `true` for a `GlobalPackageReference`, which applies to every project importing its file. |
| `privateAssets` | The reference's `PrivateAssets`, such as `All` for a global package, or `null`. |
| `download` | `true` for a read-only `PackageDownload` row. Downloads are restore-only and not dependencies. |
| `kind`, `role`, `via`, `versionRef`, `source` | Set for other ecosystems' rows and `null` for NuGet, except that a [`packages.config`](project-support.md#packagesconfig-projects) row has the `kind` `packages.config`, and the `role` `dev` for a development dependency; see [other ecosystems](#other-ecosystems). |

These fields are `null`, or `[]` for arrays, until metadata is fetched:

| Field | Meaning |
| --- | --- |
| `updateTarget` | Version `update PACKAGE` would write under the update target, or `null` when it would write nothing. It takes the other packages and projects [into account](#other-ecosystems), so projects [linked by `ProjectReference`](#let-guget-choose-the-version) get the version they share. A read-only row has the version it could take. |
| `updateTargetCompatibility` | `compatible`, `fallback` (usable through AssetTargetFallback, restore warns NU1701), `dropped` (usable, but the package [stopped building for the project's .NET](settings.md#versions-without-a-build-for-your-net); only under `stable`, or when the project is already on such a version), `incompatible` (only under `stable`), `unknown` (Guget does not know the project's target framework, so it cannot check; only under `stable`), or `null` without an update target. Other ecosystems fill it when the registry says which platform the version needs, and leave it `null` when it does not. |
| `updateTargetLimit` | Why `updateTarget` is older than `latestStable`, or why there is none while `latestStable` is newer: `platform` (the newer versions need a newer `platform`, or have no build for the project's .NET), `unchecked` (their platform was not checked, or a source failed for a package or project that has a say in the version), `hold` (a [pinned range](#pinned-ranges) keeps the update inside it), `dependency` (another installed package allows only older versions, or the newer versions need a package that the update target keeps back or that no source has, or a package or project that shares the version, or a linked project, cannot take them), `constraints` (a pip constraints file rules them out), or `range` (Go stays on the module's major version). `null` when nothing holds the update back. Under the `stable` update target it is `null` too, except for `dependency` and `unchecked`. |
| `latestStable` | Newest listed stable version, ignoring frameworks. |
| `latestVersion` | Newest listed version, including prereleases. |
| `vulnerable` | `true` when the row's version has known vulnerabilities. Informational advisories do not count. |
| `advisories` | The advisories of the row's version as objects with `id`, `aliases`, `title`, `severity` (`low`, `moderate`, `high`, or `critical`), `url`, `range`, `fixed`, and `informational`. NuGet gives no ID, title, range, or fixed version. On NuGet rows `id` is the GHSA ID in the advisory's `url` (`null` when the URL has none), `title`, `range`, and `fixed` are `null`, and `aliases` is `[]`. `informational` is `null` for a vulnerability; see [other ecosystems](#other-ecosystems). |
| `deprecated` | `true` when the row's version is deprecated. |
| `deprecationReasons` | Reasons the source gives, such as `Legacy` or `CriticalBugs`. |
| `alternatePackage` | Package the source recommends instead, or `null`. |
| `metadataError` | Why no source or registry could answer for the row, or which source failed while another answered, or `null`. |
| `advisoryError` | Why advisories were not checked for the row, or `null`. `vulnerable` is then `null`. |
| `advisoryVersion` | The version `vulnerable` and `advisories` describe when no lockfile has the package: the newest one the declaration allows, which an install would take. Left out otherwise. |
| `lockfileBehind` | `true` when another ecosystem's lockfile resolves an older version than the manifest asks for. Always `false` for NuGet. |

The document's `updateTarget` key names the update target the rows used, or
is `null` when no metadata was fetched.

## Search configured sources

```bash
guget sources --project ./src --format json
guget search Newtonsoft.Json --project ./src --format json
guget search Newtonsoft.Json --project ./src --source nuget.org --format json --timeout 10s
guget search react --project ./src --ecosystem npm --format json
guget search bootstrap --project ./src --ecosystem libman --source unpkg --format json
```

`sources` lists the NuGet sources from NuGet.Config, and the registries the
projects of [other ecosystems](#other-ecosystems) use.

`search` searches one ecosystem at a time, so only that ecosystem's registries
see the query. `--ecosystem` chooses it. Without it, the first of these that
applies decides:

1. A query that can only be one ecosystem's package, in a workspace with a
   project of that ecosystem: `@scope/name` goes to npm, `packageid:NAME` to
   NuGet, `group:artifact` to Maven, and a module path such as
   `example.com/mod` to Go. So does a private NuGet package's ID, as package
   source mapping has it, alone or among other words: it goes to NuGet.
   LibMan's providers serve npm packages, so `@scope/name` goes to LibMan when
   the workspace has a `libman.json` and no npm project. `--source` then names
   a source of that ecosystem.
2. `--source`, in a workspace with .NET projects: it names a NuGet source.
3. A query of one of those forms, in a workspace with no project of its
   ecosystem: `search` sends the query nowhere and exits 4. A query of NuGet's
   form in a workspace with no projects at all still searches NuGet.
4. The only ecosystem the workspace has projects of, or NuGet when it has no
   projects. A `libman.json` counts only when there is nothing else. When a
   .NET project is in the workspace directory itself, only the projects in that
   directory count, so a `package.json` further down does not raise a question.

When several ecosystems are left, `search` asks which one on a terminal. With
no terminal, or with `--format json` or `jsonl`, it searches nothing, exits 4,
and lists them in the message. The JSON document lists them in `couldSearch`
too. Run it again with `--ecosystem`:

```console
$ guget search redis --project ./repo
Search for redis in which ecosystem?
  1  npm
  2  pypi
Number: 2
```

A package with exactly the name you searched for comes first.

Another ecosystem's search uses the registries and credentials its projects
use, once for each distinct set of registries. PyPI has no search service, so
the query is looked up as an exact package name. Go searches pkg.go.dev,
except that a query matching `GOPRIVATE`, `GONOSUMDB`, or `GONOPROXY` is
looked up as an exact module path through the configured proxies and never
sent to pkg.go.dev.
In npm, a query that is a package's exact name lists that package first, even
when the registry's search ranks it lower or leaves it out; guget looks the
name up on the registry the search went to. A private package's name is sent
only to the registry it comes from.

NuGet's search sends the query to every configured source, as `dotnet package
search` does, with one exception: a query that package source mapping gives
only to private sources, such as `Contoso.Secret` under a `Contoso.*` mapping,
is a private package's ID and is not sent to nuget.org. The TUI's search
follows the same rule. An [Azure DevOps
feed](sources.md#azure-devops-feeds)'s results show the versions the feed
serves, also for packages found through its nuget.org upstream.

`--source` takes a configured NuGet source name and can be repeated. Check names
with `sources` first; an unknown name exits 1. A named source is always
searched.

For LibMan and Cargo, whose manifests name where each package comes from,
`--source` searches one of those sources instead: a LibMan provider (`cdnjs`,
`jsdelivr`, or `unpkg`) or a Cargo registry (`crates-io` for crates.io). Name
one at a time, together with `--ecosystem` when the workspace has projects of
several ecosystems. A name the projects cannot use exits 1, and the message
lists the ones they can. Other ecosystems pick their registries from their
configuration, so `--source` with them exits 1. Search stops after 30 seconds
unless you pass `--timeout`. Search returns package results, not a complete
version history or a compatibility guarantee. For NuGet, `version` is the
newest stable version. `--prerelease` includes prereleases, so `version` can be
a prerelease. It is on by default when the [update
target](settings.md#update-target) is `compatible`. Local and UNC sources support
restore but cannot supply search metadata, so search skips them with a warning
and still exits 0. When some sources fail, the results come from the rest and
the command exits 7. When every searched source fails, it exits 3. See [package
sources](sources.md).

Source URLs never show credentials. A NuGet URL such as
`https://user:token@feed.example/index.json` is printed as
`https://user:***@feed.example/index.json` in every format and message.
Another ecosystem's registry URL is printed without its user information,
which is often a token. `authenticated` says only whether Guget found
credentials.

Table and TSV output add an `ECOSYSTEM` column first when a row comes from
an ecosystem other than NuGet, so NuGet-only output keeps its columns.

Source rows have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | `nuget`, or the ecosystem whose projects use the registry. |
| `name` | Source name from NuGet.Config, the registry's configured name (an npm scope, a Cargo registry, a Maven repository ID), or its host. |
| `url` | Source URL with credentials redacted. |
| `capability` | `metadata` for HTTP sources, `restore-only` for local and UNC sources. |
| `mapped` | `true` when package source mapping assigns patterns to the source, or when another ecosystem's registry serves only some packages. |
| `patterns` | Mapped package patterns, the registry's scope (`@corp/*`, `GOPRIVATE=corp.example/*`), or `[]`. |
| `public` | `true` for an ecosystem's public registry, such as nuget.org (its V3 index), registry.npmjs.org, or crates.io. |
| `authenticated` | `true` when Guget found credentials for the source. |
| `configuredIn` | File or environment variable that names the source, relative to the workspace when inside it: for NuGet the `NuGet.Config` whose `<add>` defines it. `null` for a built-in default, such as nuget.org before NuGet creates the user `NuGet.Config`. |

Search rows have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | Ecosystem whose source found the package. |
| `package` | Package ID or name. |
| `version` | Latest version the source reports. |
| `description` | Package description, or an empty string. |
| `authors` | Package authors, or `[]`. Other ecosystems give `[]`. |
| `source` | Name of the NuGet source, or the registry, that returned the package. |
| `deprecated` | Another ecosystem's deprecation of the whole package, or `null`. |
| `downloads` | Total downloads a NuGet source reports, or `null`. nuget.org reports them. |
| `verified` | `true` when a NuGet source reports the package ID prefix as verified (reserved), `false` when it reports it as not verified, `null` when it says nothing. |

## Preview and apply an update

Preview an explicit version and project:

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --dry-run --format json
```

Inspect every path in `changes`, especially shared props files. Then apply the
requested update and restore:

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --restore
```

Apply rereads the workspace and creates a fresh plan. A dry run is a preview,
not a saved plan that a later command applies. If files change between commands,
preview again.

Verify the result:

```bash
guget show Newtonsoft.Json --project ./src --format json
```

An invalid `--version` string exits 1. With `--ecosystem nuget` Guget checks
it before it reads the workspace; otherwise it checks it once it knows the
ecosystem that declares the package.

### Let Guget choose the version

Without `--version`, `update` chooses each project's version:

```bash
guget update Newtonsoft.Json --project ./src --dry-run --format json
guget update Newtonsoft.Json --version 13.0.3 --project ./src
```

| Flag | Writes | TUI key |
| --- | --- | --- |
| none | The update target: the version `list --outdated` shows as `updateTarget`, under the [update target](settings.md#update-target) setting or `--update-target`. | `u` |
| `--latest` | The same as no flag: the update target, the newest version every framework of the project can use under the default setting. `--update-target` works with it. | `u` |
| `--latest-compatible` | The update target under `compatible-stable`, the same as `--update-target compatible-stable`. | `u` |
| `--version VERSION` | That version, even when the project cannot use it. The project's sources [must have it](#name-a-version-yourself). | `v` |

`--update-target` takes the values of the
[`update-target` setting](settings.md#update-target), or their aliases:

| Value | Alias | Meaning |
| --- | --- | --- |
| `compatible-stable` | | The newest stable version the project can use. The default. |
| `compatible` | `prerelease` | The newest version the project can use, prereleases included. |
| `stable` | `latest` | The newest stable version, whether or not the project can use it. |

The update target compares with the requested lower bound, as
`dotnet package update` does, and never lowers a version. A project with
nothing newer keeps its version; the plan lists it with the operation
`unchanged`, and the command still exits 0. When Guget cannot tell whether
there is something newer, a warning says why:
`no source lists a version of Polly`, `Polly has only unlisted versions`, or
`Polly 99.0.0 is not listed by any source`. `--update-target stable` chooses
what `dotnet package update` chooses, except that a reference on a prerelease
moves to a newer stable version once one is listed.

Give at most one of `--version`, `--latest`, and `--latest-compatible`.
`--update-target` works with `--latest` or alone. Other combinations exit 1.
Exact pins follow the same rules as an explicit version. The document's
`updateTarget` key names the policy used, or is `null` for `--version`.

> [!NOTE]
> `--latest` means the update target, as in v1.12.0 and earlier. It is not
> `--update-target latest`, which means `stable`. The 2.0 release candidates
> used `--latest` for the latest stable version. Use `--update-target stable`
> for that, or name the version with `--version`.

With `--all`, each project gets its own target, as with `dotnet package
update`, so projects can end on different versions. Projects linked by
`ProjectReference`, directly or through another project, share the newest
version every one of them can use, as in the TUI, and a note says so:
`Npgsql: linked projects share 8.0.9` on stderr and in the `notes` field.
When no one version fits them all, each gets its own, except that a
referenced project that would end newer than one referencing it stays
(NU1605). An exact pin or a pinned range stays out of the group unless you
pass `--include-pinned`; it then joins the group and keeps its form, so
`[1.0.0]` becomes `[2.0.0]` and `1.*` becomes `2.*`. A range with an upper
bound that the group's version is past, such as `[1.0,2.0)` with the group at
2.0.0, cannot keep its form there and stays out. A pin or range that stays
out keeps the projects it references from moving past it, and a note says
so: `Db: M.csproj stays at 1.0.0: S6.csproj pins Db to 1.*`. A project it
caps still moves up to its version when it can use that version:
`Db: M.csproj stops at 1.5.0: S6.csproj pins Db to [1.5.0]`. The TUI's `U`
chooses for each project in the same way.

With `--file`, the update moves the projects you name only, and a warning
names the projects linked to them by `ProjectReference` that it leaves
lower: `Db: S6.csproj and S8.csproj are linked and stay at 1.0.0; update Db
--all updates them too`, on stderr and in the `warnings` field. Until they
move, restore can refuse a project that builds against a newer version than
its own (NU1605). Without PACKAGE, one warning covers every package:
`S6.csproj is linked and stays lower for Db and Log; update --all updates it
too`.

`--version` writes the version you name into every project in scope, linked or
not, also when it is lower than the one a project has. A version several
projects share, in `Directory.Packages.props` or an MSBuild property, changes
for all of them. With `--file`, the warning then also names linked projects left
higher: `Db: M.csproj is linked and stays at 2.0.0; update Db --version 1.5.0
--all updates it too`.

When the new version needs another package of the project newer, `update`
asks to move that one too; see
[packages that must move too](#packages-that-must-move-too). With `--version`,
Guget writes the version you name and
[warns](#name-a-version-the-project-cannot-meet) instead of asking.

`--update-target stable` warns about a version that a project's platform
cannot use, for `update` and `add` in every ecosystem:
`Microsoft.EntityFrameworkCore 11.0.1 does not support net10.0 (App.csproj)`.
Restore may then fail. A version that stopped building for a target framework, so
that restore falls back to its .NET Standard build, gives `C 11.0.0 has no
net8.0 build (App.csproj)`.

An installed package can allow only some versions of another, such as
`Auto 1.0.0 allows Sub < 2.0.0 only`. Restore checks that range in every
project the move reaches through `ProjectReference`, so the update stops at
the newest version the range allows, and a warning says what it passed over:
`Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0
only (T.csproj)`. This holds for `update PACKAGE`, with `--all` or `--file`,
and for `update` without a package. `--version` and
`update PACKAGE --update-target stable` go past the limit. The `stable` target
does so without a warning.

The same holds when the new version needs a package that the update target
keeps at a [version with a build for the project's
.NET](settings.md#versions-without-a-build-for-your-net):
`Microsoft.Extensions.Http.Polly stops at 10.0.16 in App.csproj, not 11.0.1: it
needs Microsoft.Extensions.Http >=11.0.1, kept at 10.0.16 (App.csproj)`. Guget
follows the dependencies of the versions it is about to write for this. `list`
does too, so its `updateTarget` is the version `update PACKAGE` writes.

A version written to a shared file, such as `Directory.Packages.props` or an
imported props file, applies to every project that takes the package's
version from that file, selected or not. When those projects use different
NuGet sources, Guget writes only a version that the sources of every one of
them list:

- Without `--version`, Guget chooses the target from the versions they all
  have. When they have no newer common version, the file keeps its version and
  the plan lists it as `unchanged`. When no source answers for one of them,
  the command writes nothing and exits 3.
- `--version` checks the version against each project's sources and exits 4,
  naming the projects whose sources lack it. It exits 3 when a source failed
  and the version cannot be checked.
- `add` checks the version against the sources of every target, and with
  `--kind Directory.Build.props` against those of every project that imports
  the file.

When every project sharing the file uses the same sources, `update --version`
checks the version as it does for any other project.

#### Name a version yourself

In every ecosystem, `update PACKAGE --version` asks each project's own
registries whether they have the version, as [`add`](#what-add-checks) does:

- When the registries of a project do not have it, the command exits 4 and
  writes nothing, in any project. The message names each such project and the
  newest version: `edit refused: lodash 99.0.0 is not published in the registries
  web uses; the newest is 4.17.21`. `--file` updates the other projects alone.
- An unlisted, deprecated, or retracted version is written with a warning. A
  yanked one is written too.
- When a registry that may have the version does not answer, the command writes
  it, warns `cannot check that lodash 99.0.0 is published`, and exits 7. Offline,
  that is every `update --version`.
- When a project may get the package from a NuGet source that is a folder,
  which Guget does not read, the command writes the version and warns.

Fetching metadata stops after 30 seconds and the command exits 124, unless you
pass `--timeout`. When no source supplies the package, the command exits 3.
When a source fails but another answers, Guget chooses from the versions it
has, warns, and exits 7 after the edit. On a terminal, `update PACKAGE` asks
before that edit:

```text
$ guget update com.example:a
https://maven.example.com/ did not answer
Newer versions of com.example:a may be missing, and a restore may fail. Update anyway? [y/N]
```

Any answer but `y` writes nothing and exits 4. Without a terminal, and with
`--format json` or `jsonl`, `update` does not ask and writes.

When the update target passes over a version because it needs a package that
is kept back, `update` and `add` read the dependencies of the versions they
are about to write. When a source does not answer for one of them, the command
writes without that check, warns `could not read Polly.Core to check what the
versions to write need: …; restore may fail (NU1605)`, and exits 7. A
reference that a limit keeps from moving at all says so too when you update
without a package: `Polly (nuget) left unchanged in App.csproj: it needs
Polly.Core >=8.6.0, kept at 8.5.0 (App.csproj)`.

When every source answered and none has a package the new version needs, or no
version in the range it asks for, restore would fail. `update` then writes the
newest version that does without, and names what is missing: `Contoso.Web
(nuget) stops at 1.5.0 in App.csproj, not 2.0.0: needs Contoso.Core >=2.0.0,
newest is 1.9.0 (App.csproj)`. When there is no such version, the package stays,
and `update PACKAGE` exits 4: `edit refused: Contoso.Web needs Contoso.Core
>=2.0.0, which no source has (App.csproj)`. A folder source can have packages
Guget does not read, so with one the check counts as not done, with the
`could not read` warning. `--version` writes the version you name, exits 0, and
warns with the same reason.

#### Name a version the project cannot meet

`update PACKAGE --version` warns when the project's own tool would refuse the
version: `react-dom 18.3.1: it needs react ^18.3.1, declared as 17.0.2
(package.json); restore may fail`. Guget still writes the version, and the
warning does not change the exit code. The cases are those in the table for
[`add --version`](#add-a-package). Two more count when you update a package that
the project already declares:

- Cargo: every version of another crate that your requirement allows needs a
  different version of this one, as in `futures-core 0.3.21: futures =0.3.31
  allows futures-core ^0.3.31 only (Cargo.toml); restore may fail`.
- uv, Poetry, PDM: a package in the lockfile allows only older versions, and so
  does its newest version.

Go refuses a `go.mod` that requires a module below the version another module
of the build needs. Guget then writes the lowest version Go accepts and warns:
`golang.org/x/text v0.3.0 (go.mod): example.com/lib v1.0.0 needs v0.14.0, so
go.mod gets v0.14.0`. The plan and the JSON show v0.14.0. When `go.mod` has
that version already, or has no line for the module, the command writes nothing
and exits 4. In a `go.work` workspace, a version below what only another member
needs is written as you name it, with the version builds use:
`golang.org/x/text v0.3.0 (api/go.mod): builds with go.work use v0.14.0, which
example.com/web needs`.

Gradle installs the highest version that anything in the project asks for, so
its warning says what Gradle does with a lower one: `...; Gradle installs
1.2.0`. When only one of Gradle's classpaths gets the higher version, the
warning names it: `...; Gradle installs 1.2.0 on the compile classpath`. An
enforced Gradle platform sets the version whether you name a lower or a higher
one: `...: com.example:bom 1.0.0 sets com.example:leaf 1.2.0 (build.gradle);
Gradle installs 1.2.0`. A Gradle constraint only sets the version of a module
that others bring in, so one that Gradle passes over would do nothing: `update
PACKAGE` writes nothing and exits 4. For a constraint that a root script gives
other projects, it does so when none of them would install the version. [Name a
lower Gradle
version](ecosystems/maven.md#name-a-lower-gradle-version) has the details.

A package that the same command moves far enough gives no warning. NuGet restore
installs a version above the range that another package allows, with a warning
of its own (NU1608), so Guget warns about that only where the project makes it
an error, or where a project that references yours has that other package,
since its restore fails (NU1107). A project whose `NoWarn` lists NU1605, or
whose reference to the package does, accepts a version below what another
package needs, so Guget does not warn there.
When a registry does not answer for what the version needs, Guget writes the
version and warns `could not read`. That does not change the exit code either.

### Packages that must move too

Some packages only move together: `@vitest/ui` 5.1.2 needs `vitest` 5.1.2,
and the other way round. When the version `update PACKAGE` chooses needs
other packages that your project declares at a newer version, it asks once,
listing every one:

```text
$ guget update vitest
vitest 5.1.2 also updates:
  @vitest/browser      4.1.12 -> 5.1.2
  @vitest/coverage-v8  4.1.12 -> 5.1.2
  @vitest/ui           4.1.12 -> 5.1.2
Update all 4? [y/N]
```

`y` writes all of them as one edit. Any other answer writes nothing and
exits 4. A package whose declared range already allows a version that fits is
not listed: only the lockfile moves. When a needed package has no version
that fits, the update exits 4 and names it.

For .NET projects this includes packages needed through ones the project does
not declare: `Microsoft.EntityFrameworkCore.Sqlite` reaches
`Microsoft.EntityFrameworkCore.Relational` through another package. Guget
reads those packages only for an update it is about to write. If a source does
not supply one, the update goes ahead, warns, and exits 7.

It also includes what projects linked by `ProjectReference`
declare: when a library's new version needs a newer `Newtonsoft.Json` than the
app that references the library declares, the question lists the app's
`Newtonsoft.Json` too. With `--file`, Guget moves the named projects only, so
restoring the app can fail (NU1605). A warning, also in the JSON `warnings`,
names what each linked project needs:
`Top: Base 1.0.0 in App.csproj needs >=2.0.0`. `--version` with `--file`, and
`update --file` without a package, say it too. Leave out `--file` to update the
app as well.

Guget asks only when stdin and stderr are a terminal, and never with
`--format json` or `jsonl`. A script, a pipeline, or an agent gets exit 4 at
once instead, with every package in the error and in the document's
`alsoUpdates`, and nothing is written. Preview, then answer in advance with
`--include-needed`:

```bash
guget update vitest --project ./src --dry-run --format json | jq '.alsoUpdates'
guget update vitest --project ./src --include-needed --format json
```

Each `alsoUpdates` entry has `package`, `from`, `to`, `pinned`, and `path`,
the file that sets its version. The dry run plans them in `changes` too, with
`raisedBy` set to the package you named, and `notes` gives the flags the
edit takes. A pinned package (`pinned: true`) also takes `--include-pinned`;
on a terminal, the question marks it and `y` covers it. The question and
`alsoUpdates` also list [pins of the package itself](#exact-pins).

`--version` writes the version you name and does not ask.
`update` without a package moves packages together where every one of them is
outdated, and asks nothing.

### Packages that share a version

`update PACKAGE` also asks when other packages take their version from the
definition it writes, such as an MSBuild, Maven or Gradle property or a Gradle
catalog version, in any project. All of them move to the newest version every
one of them has and can use:

```text
$ guget update com.example:a
com.example:a 1.1.0 also updates:
  com.example:b  1.0.0 -> 1.1.0
Update all 2? [y/N]
```

`--include-needed` answers this question too, and `alsoUpdates` lists the
packages.

Other projects can take the same package from one entry, such as a pnpm catalog
entry, a Cargo workspace dependency, or a version in
`Directory.Packages.props`. They move with it, and `update` does not
ask. When one of them cannot use the newest version, `update` writes the newest
one they all can use and warns: `x stops at 2.0.0 in a, not 3.0.0: it shares
its version with b`. The same goes when a package in one of them allows only
older versions, or would have to move and cannot.

`changes` lists all of it. A row there, and an entry in `alsoUpdates`, has
`projectPath` when its project is not one you asked to update. It is the
manifest of a project that `--file` leaves out, or that does not declare the
package.

With no newer version for all of them, the command writes nothing, exits 4, and
names the package or the project in the way.

When a source fails for one of these packages or projects, the version is not
known to fit, so the command writes nothing, exits 3, and names the project.
The same goes for an npm package that cannot be read, in a project that uses
the entry.

`--version` writes the version you name, for all of them. It asks the
registries about the other packages and warns of one that does not list the
version: `com.example:b has no 1.2.0`.

### NuGet transitive pins

With `CentralPackageTransitivePinningEnabled`, a `PackageVersion` sets the
version of a package even when projects only get it through other packages,
and restore refuses one that is too old (NU1109). When no project references
the package, Guget treats the entry as a declaration of
`Directory.Packages.props`:

- `list` and `show` have a row for it, with `Directory.Packages.props` as the
  project and `PackageVersion` as its `kind`.
- `update` moves it with the other packages.
- `update PACKAGE` moves it by name, and asks about [packages that must
  move too](#packages-that-must-move-too). `--file Directory.Packages.props`
  does the same for one central file.

```bash
guget update Microsoft.EntityFrameworkCore.Relational
```

`update --file App.csproj` leaves pins alone, since other projects share them,
and a package that needs a newer pin stays where it is: `Design (nuget) left
unchanged in App.csproj: Update Relational first: 1.0.0 -> >=2.0.0
(Directory.Packages.props)`.

Without transitive pinning, an entry no project references has no effect. It
gets no row, but `update PACKAGE --version X` still changes it.

### Update every outdated package

Leave out the package to update everything that is outdated:

```bash
guget update --project ./src --dry-run
guget update --project ./src --file App/App.csproj
guget update --project ./src --restore
```

`update` without a package moves every outdated package the projects of the
workspace, or the `--file` targets, declare to its update target: the ones the
TUI's `Ctrl+U` covers on All Projects. Go's `// indirect` requirements are
among them. A package is outdated when a newer version is allowed under the
update target. `--ecosystem` limits the run to some ecosystems. Exact pins are
skipped with a warning unless you
pass `--include-pinned`, a [pinned range](#pinned-ranges) moves only inside
itself and is skipped and counted when nothing newer is inside it, and
read-only declarations are skipped, with one warning for each reason that names
their packages: `6 outdated read-only declaration(s) of a, b, c and 2 more left
unchanged: ...`. A declaration whose version Guget cannot read, such as a
property with several definitions, is not checked, and a warning says so with
the reason: `1 read-only declaration(s) of A not checked: ...`. A package that a
source
failed for is left unchanged, as with the TUI's `Ctrl+U`, because a newer
version may be missing: the other packages still update, a warning names the
skipped ones, and the command exits 7. It stays in every project of the run,
also in those whose own source did answer.

The plan is settled one project at a time, as the TUI's `Ctrl+U` settles it:
a NuGet package whose new version needs another package of the project
newer goes ahead when the same run moves that package far enough in that
project. Otherwise it gets the newest version that works without that move.
Packages that keep each other back come down together in one run: `react` stops
at 18.3.1 because `next` allows no newer one, and `next` takes the version that
needs react 18.
When no version works, or with `--update-target stable`, the package is left unchanged in
that project only, with a warning such as `Core (nuget) left unchanged in
Locked.csproj: Update Cache first: [1.0.0] -> >=3.0.0 (Locked.csproj)`, and so
are that project's packages that need its new version. Projects that keep a
package for one reason share a warning: `left unchanged in Locked.csproj and 3
other projects: ...`. A
[transitive pin](#nuget-transitive-pins) counts too, and moves in the same run. A package left unchanged in a project also stays in the
projects it references, where moving it would leave that project below the
version it gets through the reference (NU1605): `Db (nuget) left
unchanged in M.csproj: S6.csproj references it and stays at Db 1.0.0`.

Packages that take their version from one definition, such as an MSBuild or
Maven property or a Gradle catalog version, get the newest version every one of
them has released and can use: `b (maven) stops at
1.1.0 in pom.xml, not 1.3.0: it shares its version with a`. With no newer
version in common they are left unchanged, with a warning. `update PACKAGE`
[asks first](#packages-that-share-a-version).

One entry that several projects use, such as a pnpm catalog entry, a Maven
property, or a Cargo workspace dependency, gets the newest version all of them
can take. With `--file`, the projects you left out count too, because the edit
moves them as well: `x (npm) stops at 2.0.0 in a, not 3.0.0: it shares its
version with b`. When a source fails for the package in one of these projects,
or an npm package beside the entry cannot be read, the entry
is left unchanged, a warning names that project, and the command exits 7. With
`--update-target stable`, an entry stays when its newest version does not work
with what one of these projects has installed.

A version in `Directory.Packages.props` moves only to one that the NuGet sources
of every project using it have. When there is nothing newer in all of them, it
stays, the command exits 0, and a warning names a project whose sources lack the
newer version: `A (nuget) left unchanged in App.csproj, not 2.0.0: it shares its
version with Lib.csproj`.

Another package of a project can also keep a package below its newest version.
The package then gets the newest version that works with it, and a shared entry
the newest one that works in all its projects: `host (npm) stops at 1.5.0 in b,
not 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only in b`. The reason ends in the
file name, `(package.json)`, when only one project has a file of that name. The
package stays when no newer version works, and always with `--update-target
stable`. `update PACKAGE` first offers to update the other package too.

npm packages with peer dependencies, and Python projects with a uv, Poetry, or
PDM lockfile, are settled the same way. See
[What the rest of the project allows](ecosystems/python.md#what-the-rest-of-the-project-allows).

Guget plans every package before it writes, each on top of the edits before it.
It then writes in groups. The projects that share a manifest, a version file,
or a lockfile Guget writes are one group, and their files are written together
or not at all. `--dry-run` plans the same groups and lists what the real run
would write. The result document holds every change.

When one package fails, for example because its edit is refused, a warning
names it and the others still go on. The command then exits 7. When a group
cannot be written, its files stay as they were, a warning names each package
and file not written, and the other groups are still written. A package that
failed in one group is left out of the groups after it. The command then exits
5, without a restore. A timeout or an interrupt stops the run after the group
it is writing.

With `--restore`, one restore runs at the end, as `guget restore` would, and
makes the moves inside declared ranges. Without `--file` it restores every
project of the edited ecosystems. After `--file` it restores the named
projects, those that share their lockfile or a file the run changed, and for
.NET every project the edit affects. Without `--restore` the run changes
manifests and runs no package manager. It writes each lockfile it can once,
with every update in it, so a lockfile Guget cannot write for one update is
left as it was rather than half updated. It prints one summary of the lockfiles
left behind and the moves that did not run, described in [lockfiles follow a
restore](#lockfiles-follow-a-restore). Each warning prints once for the run.

### Exact pins

A reference pinned to one version, such as `Version="[13.0.1]"`, Cargo's
`=1.2.3`, or Python's `===1.2.3`, moves only when you agree to it. `update`
without a package leaves it alone and counts it in a warning.

`update PACKAGE` asks on a terminal, with `--version` too, as the TUI does:

```text
$ guget update serde
serde is pinned:
  =1.0.0 -> 2.0.0  pinned/Cargo.toml
Move this pin? [y/N]
```

`y` updates the package in every project, the pinned ones included. Any other
answer writes nothing and exits 4. Where nobody can answer, the command exits 4
at once, writes nothing, and lists each pin in `alsoUpdates` with `package` set
to the package you named and `pinned: true`. To leave the pin and update the
other projects, name them with `--file`.

`--dry-run` never asks. It plans what `y` would write and exits 0, lists the
pins in `alsoUpdates`, and adds a note that names them and `--include-pinned`.

Pass `--include-pinned` to say yes in advance, in every ecosystem. The edit
keeps the pin's form, such as the exact-version brackets or Cargo's `=`.

### Pinned ranges

A range narrowed on purpose holds the package inside it, and Guget treats it
as pinned by its range. The `held` field of `list` and `show` marks it.

| Ecosystem | Pinned ranges | Not pinned |
| --- | --- | --- |
| npm, pnpm, Yarn, Bun | `~1.2.3`, `~1.2`, `1.2.x`, `1.x`, `1.2`, `1`, and ranges with an upper bound in every part, such as `>=3.0.0 <3.3.0`, `1.2 - 1.4`, or `<4` | `^1.2.3`, exact `1.2.3`, `>=1.2.3`, `*`, dist-tags, `workspace:`, and git, file, or URL specs; `~` too when the tool's save-prefix is `~` |
| Cargo | `~1.2.3`, `1.2.*`, `1.*`, and upper bounds such as `>=1.2, <1.5` | `1.2.3`, `^1.2.3`, `>=1.2`; `=1.2.3` is an exact pin |
| Python | `~=1.4.2`, `~=1.4`, `==1.4.*`, upper bounds such as `<2` or `>=1.2,<2`, and Poetry's `~1.2` and `1.2.*` | `==1.2.3`, `>=1.2`, Poetry's `^1.2`; `===1.2.3` is an exact pin |
| NuGet | floats such as `1.2.*` and `1.2.*-*`, and ranges with an upper bound, such as `[1.0,2.0)` or `(,2.0)` | `1.2.3`, `[1.0,)`, `*`, `*-*`, `1.2.3-*`; `[1.2.3]` is an exact pin |
| Maven, Gradle | ranges with an upper bound, such as `[1.0,2.0)`, and Gradle's `1.2.+` | `1.2.3`; `[1.2.3]` and `1.2.3!!` are exact pins |

Go and LibMan have no pinned ranges.

A range written in npm's `peerDependencies` is pinned whatever its form. It
says which versions a consumer may bring, so Guget does not raise it inside
itself either: `update react` moves `^17.0.0` in `dependencies` to `^19.3.1`
and leaves `^17.0.0` in `peerDependencies`. The rules below for a version past
a range apply to it. A peer that takes its range from a catalog follows the
[catalog entry](ecosystems/npm.md#catalogs).

Without a version selector, `update` moves a pinned range only inside
itself, to the newest version there the project can use, and keeps its form:
`~5.4.2` becomes `~5.4.5`. A form that already allows that version, such as
`5.4.x`, moves only the lockfile, which Guget writes or leaves for
`--restore` (see
[lockfiles follow a restore](#lockfiles-follow-a-restore)), and has nothing
to do when the project has no lockfile. A NuGet range takes its lowest version at restore, so its lower
bound moves instead: `[1.0.0,2.0.0)` becomes `[1.5.0,2.0.0)`.

A version past the range, from `--version` or because nothing newer is
inside it, is a choice made on purpose. `update` without a package skips the
range and counts it. `update PACKAGE` treats a version past the range as
[an exact pin](#exact-pins) and asks or exits 4. `--version` inside the range is
allowed, but not inside a NuGet float, which restores the newest version it
matches.

`update PACKAGE` offers to go past a range only when no project in scope has
anything newer to move to, or when it asks about an exact pin of the package.
While one has, the others stay: with `~1.0.4` in one project and `~1.0.0` in
another, only the second moves, to `~1.0.4`.

`--include-pinned` moves every pinned range in scope past itself, with or
without `PACKAGE`: `~1.0.4` and `~1.0.0` both become `~2.0.0`. Each gets the
version a range that is not pinned would get, so it stops at an older one when
another package allows no newer. A yes to the question of `update PACKAGE` does
the same, and the question lists each range. Guget cannot rewrite a range with
an upper bound past it. That one moves only inside itself, the package's other
declarations still update, and a warning says so: `1 pinned range(s) kept: Guget
cannot rewrite the range of Polly; edit by hand to go past it`.

Past the range, it is rewritten in its own
form: `~5.4.2` becomes `~7.0.2`, `18.x` becomes `19.x`, `~=1.4` becomes
`~=2.1`, and `1.2.*` becomes `2.1.*`. A range with an explicit upper bound,
such as `>=3.0.0 <3.3.0`, `>=1.2,<2`, or `[1.0,2.0)`, has no form to move:
going past it is refused, and the message says to edit the range by hand.
In `update PACKAGE` that refuses the whole update: `--version 2.0.0` writes no project
when one of them has `>=1.0.0 <1.1.0`.

## Choose project scope

The workspace is the directory you run guget in, or the one `--project` names,
with everything below it, Git submodules and other nested repositories
included. Without `--file`, a command covers these projects
of it:

| Command | Projects |
| --- | --- |
| `update PACKAGE` | Every project that references the package, as `U` does in the TUI. |
| `update`, `restore` | Every project. |
| `remove PACKAGE` | The project that references the package. When several do, it lists them and [asks once](#remove-a-package). |
| `add PACKAGE` | The project in the workspace directory itself, or else the only one below it. When that leaves several, it [asks which](#add-a-package). So does a `package.json` or another manifest at the root of a repository that also has projects of other ecosystems: `--ecosystem` or `--file` says which is meant. A name such as `@acme/ui`, `com.acme:lib` or `example.com/mod` already says it, and so does one that package source mapping makes a private NuGet package: without a project that can take it, `add` exits 4 and asks no registry. |

In a member's directory of an npm, pnpm, Yarn, Bun or Cargo workspace, Guget
finds the workspace above it, and in a .NET project's directory the
`Directory.Packages.props`, so catalogs, central versions and the shared
lockfile are read and updated from there too. Projects outside the directory
are not covered or looked at, though: when `Api.csproj` elsewhere references
the `Lib.csproj` you update, run the command at the root to update both, or
restore can refuse `Api` (NU1605).

`--file` picks a project instead, and can be repeated. It takes the project's
name as `guget list` and `guget detect` show it, its folder, or the path of its
manifest, both relative to the workspace directory:

```bash
guget update Newtonsoft.Json --file Api
guget update lodash --file @acme/web
guget update lodash --file apps/web
guget update lodash --file apps/web/package.json
```

- A path to an existing file always means that file. A folder comes before a
  project of the same name.
- When projects in different folders have the name, the command exits 1 and
  lists their paths.
- When a folder holds several projects, such as `Web.csproj` beside a
  `package.json`, `update PACKAGE` and `remove` take the ones that declare the
  package. `update` without a package, `restore`, and `graph` take all of them.

In a script, a path is the safest: a second project with the same name cannot
change what it means.

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --file Worker/Worker.csproj --dry-run --format json
```

`update`, `remove`, and `restore` also accept `--all`. It is what `update` and
`restore` do without it; for `remove` it answers the question in advance.
Projects without the package are not evaluated, so they cannot stop the plan.

Giving both `--file` and `--all` exits 1. Changes to a shared central version may affect additional projects even when only one reference was
selected. See [CPM and shared props](project-support.md). Review the changed
files afterward.

## Add a package

```bash
guget add Newtonsoft.Json --project ./src --file App/App.csproj --dry-run --format json
guget add Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --restore
guget show Newtonsoft.Json --project ./src --format json
```

When several projects could take the package, `add` lists them and asks for the
number of one, or of several (`1,2`):

```text
Add is-odd to which project?
  1  api/package.json  has it
  2  web/package.json
Number, or several such as 1,2:
```

A POM or a Gradle build is not listed for a name without a group, such as
`is-odd`, nor a `go.mod` for one that does not start with a host.
`--ecosystem` or `--file` still chooses one.

It asks only when stdin and stderr are a terminal, and never with
`--format json` or `jsonl`. Otherwise it changes nothing and exits 4 at once.
The message lists the first 10 projects and the JSON document's `couldTake`
lists all of them. `--file` or `--ecosystem` chooses.

LibMan's providers serve npm packages. A name of npm's form, such as
`@popperjs/core`, goes to a `libman.json` when no `package.json` could take it,
also in a workspace with .NET projects. cdnjs has no scoped names, so a
`libman.json` whose `defaultProvider` is `cdnjs` needs `--source jsdelivr` or
`--source unpkg` for one.

Without `--version`, `add` writes the update target of a new reference: under
the default `compatible-stable` policy, the newest stable version that every
target's frameworks can use, from the versions every target's sources list.
`--latest` writes the same, `--version` writes the version you name, and
`--update-target` and `--latest-compatible` work as for
[update](#let-guget-choose-the-version).
The document's `updateTarget` names the policy. When no source supplies the
package, `add` exits 3. When no version qualifies, it exits 4.

With several projects, `add` leaves one that cannot take the package, such as a
project whose sources do not have the version, that has no such `--kind`
section, or that already declares the package. The others get it, `warnings`
names each project left with the reason, and the command exits 7. When no
project can take it, `add` exits 4 and writes nothing.

In other ecosystems `add` picks the version `update` would: the newest one the
project's platform can use, judged by `engines.node`, `rust-version`,
`requires-python`, the `go` line, or the Java release. Several `--file`
targets get one version that suits them all. When nothing fits, `add` exits 4
and names each target's limit and the version `--version` would add anyway.
A deprecated version is chosen only when no other one fits.
A Go module without a release gets its newest prerelease, or, with no tags, the
pseudo-version of its newest commit.

The update target of a new reference respects
[limits](#let-guget-choose-the-version) as `update` does: when a package
already installed, in the target or in a project its restore reaches, allows
only older versions, `add` writes the newest version it allows and warns:
`Sub stops at 1.5.0, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only
(T.csproj)`. An npm version whose peer dependencies the project's declared
ranges cannot meet is passed over too: `pinia stops at 3.0.4, not 4.1.1: it
needs typescript >=5.6.0, declared as ~5.1.3 (package.json)`. So is a NuGet
version that needs a package [no source has](#let-guget-choose-the-version),
or one your project declares at a lower version, which restore refuses
(NU1605): `X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.1.0
(App.csproj)`. A range, or a floating version such as `8.0.*`, counts as the
version restore takes for it. A project that references yours through
`ProjectReference` counts too, and so does a central version when
`CentralPackageTransitivePinningEnabled` is on. For Cargo, uv, Poetry, and PDM,
`add` passes over a version whose requirements cannot resolve together with the
ones your project declares. When no version fits, `add` writes nothing and
exits 4: `edit refused: no version of newer fits; 2.0.0: it needs typescript
>=5.9.0, declared as ~5.1.3 (package.json); --version 2.0.0 adds it anyway`.
With several projects, `add` leaves only those that no version
fits, and exits 7.

`--version` and `--update-target stable` go past the limit. `--version` warns
when the project's own tool would refuse the result: `X 2.0.0: it needs Y
>=3.0.0, declared as 2.1.0 (App.csproj); restore may fail`.

| Project | `--version` warns when |
| --- | --- |
| NuGet | A package the version needs is missing from every source or declared lower. Or a package your project declares, or one of a project it references, needs a newer version than the one you name (NU1605, unless `NoWarn` lists it). A version above what a declared package allows (NU1608) counts only where the project makes that an error, with `TreatWarningsAsErrors` or `WarningsAsErrors`, or when the package that sets the limit is in a project that references yours (NU1107). |
| npm | A peer dependency is not met, unless `legacy-peer-deps` or `force` is set. For a package only the lockfile has, this counts with `strict-peer-deps` alone. |
| pnpm | The same, only with `strictPeerDependencies: true` in `pnpm-workspace.yaml`, or with `strict-peer-dependencies=true` in `.npmrc` for pnpm 10 and earlier. |
| yarn, bun | Never: they install the package with a warning of their own. |
| Go | Another member of the `go.work` needs a newer version, which builds with `go.work` use instead. A version below what the module's own build needs is refused with exit 4, since the build uses the newer one already. |
| Gradle | Another module, a platform or a constraint on a classpath that gets the declaration asks for a newer version, which Gradle installs instead, or an enforced platform sets another version, lower or higher. Never for a strict version. |
| Cargo, uv, Poetry, PDM | The requirements cannot resolve together with yours, and neither can a newer version that the new requirement allows. |

To check, `add` asks the registries about the packages the project declares,
and about those the new version needs. For NuGet it also asks about what the
declared packages bring in. When one does not answer, `add` writes
the version and warns `could not read`.

In a CPM workspace, `add` writes a reference without a version, and a new
`PackageVersion` goes to the central file the project imports. When the package
already has a central version, request that version and `add` writes only the
reference. A different version exits 4. The message shows an `update --all`
command that changes the shared version for every project, and tells you to
repeat the add after it. See
[add a package under CPM](project-support.md#add-a-package-under-cpm).
Without CPM, `--kind Directory.Build.props` adds the reference to that file,
when the project imports it, for every project that imports it.

### Add to other ecosystems

```bash
guget add zod --project ./src/web
guget add zod --version 3.23.8 --project ./src --file web/package.json --dry-run --format json
guget add vitest --version 2.1.0 --kind devDependencies --project ./src --file web/package.json --restore
guget add serde --version 1.0.210 --project ./src --file crates/api/Cargo.toml
guget add bootstrap --version 5.3.3 --source jsdelivr --project ./src --file Web/libman.json
```

`add` writes the declaration the way the ecosystem's package manager does:
npm's save prefix (`^3.23.8`), a bare Cargo version, a Go `require` line, and
the project's existing style for Python and Gradle. A Gradle project with a
version catalog gets the catalog entry and the build script line together.
One add writes to one ecosystem; `--file` values in several ecosystems exit 1.

`--kind` chooses the section, in the ecosystem's own words: `dependencies`
or `devDependencies` for npm, `dev-dependencies` or `build-dependencies` for
Cargo, a dependency group for Python, `testImplementation` and the other
configurations for Gradle. For a .NET project it is `PackageReference`, the
name of a `.props` file the project imports, or `packages.config` for
[a project that uses one](project-support.md#packagesconfig-projects). Without it, the package goes to the manifest's
regular dependencies. A new Python group, or `optional:<extra>`, is created.
A section that no chosen project can take exits 1, and the message lists the
ones it can. LibMan has one section, `library`.

`--source` chooses where the package comes from, for the ecosystems whose
manifest records it: a LibMan provider (`cdnjs`, `jsdelivr`, or `unpkg`) or a
Cargo registry (`crates-io` for crates.io, or a registry configured in
`.cargo/config.toml`). Without it, the package comes from the manifest's
default source. Guget writes the choice the way the tool does: a LibMan
`provider` field when it differs from `defaultProvider`, or a Cargo
`registry = "name"`. A name the manifest cannot use exits 1, and the
message lists the ones it can. The other ecosystems pick their registries
from their configuration, and a .NET project from its NuGet sources and
package source mapping; `--source` with them exits 1.

### What add checks

In every ecosystem, `add` checks the version against the registries each target
uses, or against the `--source` it names, before it writes:

- A version that is not valid in the ecosystem exits 1. NuGet takes a range or a
  floating version too, such as `[1.0,2.0)` or `1.*`.
- A version the registries do not publish exits 4, and the message names the
  newest one. So does a yanked Cargo or Python version, and a NuGet range that
  allows no published one.
- When no registry answers, or one that failed may have the version, `add` exits
  3.
- Guget does not read NuGet sources that are folders. When a project may get
  the package from one and no other source has the version, `add --version`
  writes it and warns.
- A deprecated version, a retracted Go version, or an unlisted NuGet version is
  added with a warning.

A package already declared in that section exits 4.

`add` edits the manifest and the lockfile and runs no package manager, as
`update` and `remove` do; see
[lockfiles follow a restore](#lockfiles-follow-a-restore).
`--restore` then restores the project with its package manager, as
`guget restore` does: `npm install`, for example, which installs and updates
a lockfile Guget left behind. Without it, a warning names the `guget
restore` command that brings such a lockfile up to date later. LibMan has no lockfile: `--restore`
runs `libman restore`, which puts the library files the manifest names on
disk.

## Remove a package

```bash
guget remove Newtonsoft.Json --project ./src --file App/App.csproj --dry-run --format json
guget remove Newtonsoft.Json --project ./src --file App/App.csproj --restore
```

Removal leaves a shared central version in place. A reference that projects
get from an imported props file is removed from that file with `--all`, for
every project that imports it, and refused with `--file`. The same goes for a
`GlobalPackageReference`. `remove` does not edit a `PackageDownload`.

When `remove` cannot edit some of the projects, it removes the package from the
others, names each project it left with the reason in `warnings`, and exits 7.
When it can edit none of them, it exits 4 and writes nothing.

When several projects reference the package, `remove` lists them and asks once:

```text
$ guget remove left-pad
left-pad is in 2 projects:
  api/package.json
  web/package.json
Remove it from all 2? [y/N]
```

`--all` says yes in advance, and `--file` chooses. As with
[packages that must move too](#packages-that-must-move-too), Guget asks only on
a terminal and never with `--format json` or `jsonl`: there it exits 4, writes
nothing, and lists the projects in the document's `removesFrom`. A dry run
lists them too and plans all of them.

A package in several sections of one project, such as `dependencies` and
`devDependencies`, is asked about the same way: `left-pad is in 2 sections of
web/package.json`. `--kind` removes it from one section, as `d` on that
section's row does in the TUI, and can be repeated. `--all` removes it from
every section. The document lists the sections in `removesFromSections`, as
`path` and `sections`.

`remove` works on whichever ecosystem declares the package, as `update`
does. When more than one ecosystem declares it, the command exits 4 until
`--ecosystem` chooses one:

```bash
guget remove left-pad --project ./src --ecosystem npm --dry-run --format json
guget remove left-pad --project ./src --file web/package.json --restore
```

For another ecosystem, `remove` deletes the declaration from the manifest. A
catalog entry, version property, or workspace dependency that other
declarations still use stays in place. A `--file` manifest that does not
declare the package is left alone, as NuGet's `remove` leaves such a project.
`remove` leaves, in the same way, a declaration it cannot remove by editing the
target's own files, such as a Go module that code still imports, a Maven
parent POM or BOM import, or a vendored client library. Guget writes the
lockfile too, as after `add`, and a warning names one it leaves to a restore.
`--restore` restores the projects.

Plan rows, in `changes`, have these fields:

| Field | Meaning |
| --- | --- |
| `operation` | `add reference`, `add central version` (the version goes to a file for several projects: `Directory.Packages.props`, or a pnpm or Gradle catalog), `update version`, `update property` (the version is in an MSBuild or Maven property or a Gradle variable), `remove reference`, `keep as indirect` (a Go requirement you removed that another module needs), `skip (pinned)` (an exact pin that `update` without a package leaves), or `unchanged` (nothing newer). Other ecosystems have one row per file, `update lockfile` for each declared package, or vulnerable transitive package you asked to fix, that moves in a lockfile, by itself or after an override (the transitive packages that move with it are not listed), written by Guget or, for an update inside the declared range, by the package manager (see [lockfiles follow a restore](#lockfiles-follow-a-restore)), `create file`, `change file`, and `delete file` for the content files of a `packages.config` package, and `delete file` for each installed file a LibMan remove deletes. A table shows more than three such files of one package as one row for each operation, with a count (`44 files in App`). JSON and TSV list every file. |
| `package` | Package ID. |
| `version` | Version written, the current version for a skip or `unchanged`, or an empty string for a removal and for an added reference whose version is in the central file. |
| `path` | File the operation edits: for `update lockfile`, the lockfile. |
| `property` | For `update property`, the property that holds the version. Left out otherwise. |
| `sharedWith` | For `update property`, the other packages whose version that property also sets, separated by commas. Left out otherwise. |
| `raisedBy` | For an `update version`, `add reference`, or `remove reference` row that the edit of another package makes too, that package: Go raises and adds the requirements a new version needs, as `go get` does, and drops those no package needs, as `go mod tidy` does (left out when several updates share a `go.mod`). Other ecosystems move the [packages that must move too](#packages-that-must-move-too) and those that [share a version](#packages-that-share-a-version). Left out otherwise. |
| `neededBy` | For `keep as indirect`, the package that needs the requirement. Left out otherwise. |
| `projectPath` | The manifest of the project whose declaration moves, when [you did not ask to update that project](#packages-that-share-a-version). Left out otherwise. |
| `targetFramework` | The target framework the version is for, when the project has a version of the package for each. Such an update has one row for each version. Several frameworks that share one are separated by commas. Left out otherwise. |

The document also has `lockfilesBehind`, the projects whose lockfiles the
command leaves behind; see
[lockfiles follow a restore](#lockfiles-follow-a-restore). `notes`, present
only when there is one, says how a version was chosen where that is not
plain, such as `Npgsql: linked projects share 8.0.9`, what a Go removal keeps as
indirect, and which old lockfile entries Guget rebuilt.

## Restore projects

```bash
guget restore
guget restore --project ./src --file App/App.csproj --format json
```

`guget install` is the same command. Restore makes each project ready to
build: it runs `dotnet restore` for each .NET project in turn, and each other
project's own install, such as `npm install` or `uv sync`; see
[restore other ecosystems](#restore-other-ecosystems). A failing project does
not stop the others; the command exits 6 when any project failed. The tools'
output goes to stderr, and the result rows go to stdout.

For source authentication that needs a prompt, run in an interactive terminal:

```bash
guget restore --project ./src --file App/App.csproj --interactive
```

On add, update, and remove, `--restore` also restores every project an edit
affects: projects that read a changed shared file, such as
`Directory.Packages.props`, and projects that reference those, directly or
through other projects. Guget restores them in dependency order and prints
each added project and why on stderr. A project whose lockfile is in locked
mode is restored with `--force-evaluate`, so NuGet regenerates its
`packages.lock.json`. `guget restore` on its own restores only the projects
you name and never adds `--force-evaluate`. See
[project support](project-support.md#restore-after-an-edit).

On remove, `--interactive` requires `--restore` as well. On add and update,
`--interactive` also lets credential providers prompt while Guget reads package
metadata.
A failed restore can follow a successful file edit. Check the changed reference
before retrying; restore failure does not roll the edit back.

Restore rows, in `projects`, have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | `nuget`, or the ecosystem of the project restored. |
| `project` | Project file name, or the other ecosystem's project name. |
| `projectPath` | Absolute project or manifest path. |
| `command` | Command Guget ran, such as `dotnet restore App.csproj`, `npm install`, or `cargo update --workspace && cargo fetch`. A variable Guget set that changes the result comes first, as a shell takes it: `CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback cargo update --workspace` (see [Cargo](ecosystems/cargo.md)). |
| `lockfile` | Lockfile the command updates, or `null` for a .NET or LibMan project, and for a project whose install creates its first lockfile. |
| `status` | `succeeded` or `failed`. |
| `error` | Why the restore failed, or `null`. |

## Manage settings

`guget config` reads and changes the user settings file described in
[settings](settings.md):

```bash
guget config path
guget config show --format json
guget config get theme
guget config set theme nord
guget config unset theme
```

`show` is the only subcommand that takes `--format`, `--output`, and
`--no-headers`. Its document has `path`, `settings`, and `warnings` after the
common header. `--output` refuses to replace the settings file. Completion
offers the subcommands, and the setting keys after `get`, `set`, and `unset`.

Setting rows, in `settings`, have these fields:

| Field | Meaning |
| --- | --- |
| `key` | Setting name, such as `theme`. |
| `value` | Effective value: a JSON boolean for `mouse`, `update-check`, and `color`, otherwise a string. |
| `source` | `env`, `file`, or `default`. |
| `default` | Built-in default, typed like `value`. |
| `description` | What the setting controls. |

`set` and `unset` exit 1 for an unknown key or a value that is not allowed,
before touching the file, and exit 5 when the file cannot be written.

## Detect ecosystems

`detect` lists every project Guget recognizes, by ecosystem. It only reads
files: it does not contact a registry, run MSBuild, or start a package
manager. Editors use it to decide which features to enable. `detect` reports
only the ecosystems the [`ecosystems` setting](settings.md#ecosystems) turns
on, and `manifestNames` and `manifestPatterns` list only their files.

```bash
guget detect --project ./src --format json
guget detect --project ./src --format table
```

```text
ECOSYSTEM  TOOL    PROJECT          PATH              PACKAGES
nuget      dotnet  App              App/App.csproj
npm        npm     web              web/package.json  2
go         go      example.com/svc  svc/go.mod        1
cargo      cargo   tool             tool/Cargo.toml   1
```

`detect` accepts `--project`, `--include-ignored`, `--format`, `--output`, and
`--no-headers`. Its rows, in `projects`, have these fields:

| Field | Meaning |
| --- | --- |
| `ecosystem` | `nuget`, `npm`, `libman`, `go`, `cargo`, `pypi`, or `maven`. |
| `project` | Project name: the package or module name, or the file or folder name. |
| `projectPath` | Manifest path relative to the workspace, with `/` separators, or absolute when it lies outside. |
| `tool` | Package manager: `dotnet`, `npm`, `pnpm`, `yarn`, `bun`, `deno`, `libman`, `none` for vendored libraries, `go`, `cargo`, `uv`, `poetry`, `pdm`, `pip-tools`, `pip`, `maven`, or `gradle`. |
| `lockfile` | Lockfile path, in the same form as `projectPath`, or `null`. Always `null` for NuGet. |
| `workspaceRoot` | Manifest of the workspace the project belongs to, or `null` for a standalone project or the root itself. |
| `packages` | Number of declared packages, or `null` for NuGet, whose declarations need project evaluation. |

The document also has `ecosystems`, one summary per ecosystem present, in the
order of the table above, and `elapsedMs`, the time the scan took:

| Field | Meaning |
| --- | --- |
| `ecosystem` | Ecosystem ID. |
| `projects` | Number of its projects. |
| `tools` | Its package managers, sorted. |
| `features` | Commands that support it: `tui`, `list`, `show`, `search`, `sources`, `add`, `update`, `remove`, and `restore` for every ecosystem. |
| `manifests` | File names of its manifests, as globs where a family of names is accepted, such as `*.csproj`. |

Libraries copied into a .NET project's `wwwroot/lib` without a `libman.json`
are listed as a LibMan project with the tool `none` only when the workspace
also has projects of another ecosystem than NuGet.

## Other ecosystems

Every command works on every ecosystem the [`ecosystems`
setting](settings.md#ecosystems) turns on: NuGet, npm, LibMan, Go, Cargo,
Python, and Maven/Gradle. `list`, `show`, `why`, `graph`, `search`, `sources`, `add`,
`update`, `remove`, and `restore` take `--ecosystem`. The pages for
[npm](ecosystems/npm.md), [LibMan](ecosystems/libman.md),
[Go](ecosystems/go.md), [Cargo](ecosystems/cargo.md),
[Python](ecosystems/python.md), and [Maven/Gradle](ecosystems/maven.md) say
what Guget reads and writes for each. For ecosystems other than NuGet, Guget
reads manifests and lockfiles itself and asks registries over HTTP. It runs a
package manager only to restore a project, which also updates its lockfile.
Dependency graphs, for `--include-transitive` and `why`, come from lockfiles or
from Guget's own resolution. The commands offer the same versions as the TUI's
`u`, and restore as `r` and `R` do.

`--ecosystem` keeps one ecosystem, by its ID: `nuget`, `npm`, `libman`, `go`,
`cargo`, `pypi`, or `maven`. Repeat it, or give a comma list:

```bash
guget list --project ./src --ecosystem npm,go --format json
guget list --project ./src --ecosystem cargo --outdated --format json
guget show react --project ./src --format json
```

An `--ecosystem` that the `ecosystems` setting turns off adds a warning, in
the JSON `warnings` too. When it turns off every ecosystem `--ecosystem`
names, the command exits 4. `--ecosystem libman` also lists the client
libraries copied into a .NET project's `wwwroot/lib`, which Guget otherwise
lists only beside another ecosystem's projects.

### List other ecosystems

`list` and `show` work in a workspace without .NET projects, and with NuGet
turned off. An other-ecosystem row describes one declaration:

- `project` is the name the TUI shows: the package or module name, or the
  folder name.
- `projectPath` is the absolute manifest path, such as
  `/path/to/src/web/package.json`.
- `requestedExpression` is the version expression as written, such as
  `^18.2.0` or `catalog:`. It is `null` for a vendored library.
- `resolvedVersion` is the installed version from the lockfile or the
  vendored files, or `null`.
- `versionOwner` is the file whose edit changes the version: the manifest, or
  the file that holds a shared entry such as a catalog.
- `direct` is `false` only for a Go `// indirect` requirement.
- `targetFramework` is `null` and `targetFrameworks` is `[]`, so
  `--framework` leaves these rows out. `platform` names what the project
  declares instead: `engines.node`, `requires-python`, `rust-version`, the
  `go` and `toolchain` lines, or the Java release.
- `locked` is `true` for the ecosystem's exact pin: Cargo `=1.2.3`, Python
  `===1.2.3`, Maven `[1.2.3]`, Gradle `strictly` or `1.2.3!!`.
- `implicit`, `global`, and `download` are `false`, and `privateAssets` and
  `alternatePackage` are `null`.

These fields describe the declaration, and are `null` for NuGet rows:

| Field | Meaning |
| --- | --- |
| `kind` | Declaring section in the ecosystem's own words, such as `devDependencies` (npm), `require` (Go), `dev-dependencies` (Cargo), a dependency group (Python), `testImplementation` (Gradle), `library` (LibMan), or `vendored`. |
| `role` | `dev`, `peer`, `optional`, `build`, `compile`, `indirect`, `platform`, `managed`, `parent`, or `vendored`; `null` for an ordinary runtime dependency. These are the TUI's [tags](tui.md#read-the-package-list). |
| `via` | `catalog`, `property`, `workspace`, or `override` when the version comes from a shared entry, or `null`. |
| `versionRef` | Name of that shared entry, such as a catalog key or a property, or `null`. |
| `source` | Registry URL or LibMan provider, or `null` for a workspace link or a path dependency. With metadata, a Maven row shows the repository that answered. |

`--metadata`, `--outdated`, `--vulnerable`, and `--deprecated` assess these
rows too:

- `updateTarget` is the version `update` writes without a selector, under the
  [update target](settings.md#other-ecosystems): the newest version the
  project's platform can use, past the declared range if need be, or under
  `stable` the latest version. When another package or project allows only an
  older version, it is that one, as in the TUI: with `plugin` allowing
  `host ^1.0.0`, `host` has the `updateTarget` `1.5.0` and the `latestStable`
  `2.0.0`. It is `null` when `update PACKAGE` would write nothing, also when a
  source failed for a project that shares the version. A read-only row keeps
  the newest version its project can use, and `editReason` says why `update`
  leaves it. `--outdated` keeps rows that have one.
- `updateTarget` covers every project, as `update PACKAGE` without `--file`
  does. For an exact pin it is the version `--include-pinned` writes, and for a
  package that needs others moved, the one `--include-needed` writes.
- Transitive rows show the newest version their project can use. `update
  PACKAGE` [plans a fix](#fix-a-vulnerable-transitive-package) for those
  instead.
- `latestStable` and `latestVersion` are both the version the registry
  recommends, such as npm's `latest` tag. For a Python package that has
  published only prereleases, both are its newest prerelease, as pip
  installs it. `updateTargetLimit` says why `updateTarget` stops below it or is
  `null`.
- `updateTargetCompatibility` is `compatible` when the registry states the
  platform the version needs and the project's `platform` meets it (npm's
  `engines.node`, Python's `Requires-Python`, Cargo's `rust-version`, Go's
  `go` line, the Java version of a Maven artifact), `incompatible` under `stable` when it does not, and `null`
  when the registry states none.
- `deprecated` is `true` when the installed version is deprecated, yanked, or
  retracted. `deprecationReasons` holds the registry's message.
- `advisories` lists the advisories that affect the installed version,
  with `id` (such as `GHSA-g98v-hv3f-hcfr` or `RUSTSEC-2024-0375`, or `null`),
  `aliases` (the same advisory's other IDs, such as its CVE), `title`,
  `severity` (`low`, `moderate`, `high`, `critical`, or `unknown`), `url`,
  `range` (the vulnerable range the advisory states), `fixed` (the lowest
  fixed version, or `null`), and `informational`. Copies of one advisory in
  several databases are listed once.
- `informational` is `null` for a vulnerability. For a RustSec informational
  advisory it names the kind: `unmaintained`, `unsound`, or `notice`. As in
  `cargo audit`, which reports these as warnings, they do not make
  `vulnerable` true, and `--vulnerable` does not list a row for them alone.
  Withdrawn advisories are left out.
- `metadataError` says why the registry could not answer. The version fields
  then stay `null`. When one source failed and another answered, it names the
  one that failed, and the version fields have what the other one lists, so a
  newer version may be missing. A registry that limits requests, with a 429 or with a 403
  or 503 that says so, is named as a rate limit, such as
  `403 Forbidden (rate limited)`. When the wait it asks for outlasts the time
  limit, Guget reports the rate limit rather than a timeout, and the command
  exits 7.
- `advisoryError` says why advisories were not checked. `vulnerable` is then
  `null`.
- `advisoryVersion` is set when no lockfile has the package. `vulnerable` and
  `advisories` then describe the newest version the declaration allows, and
  one warning per project names the packages and the `guget restore` command
  that locks them. This does not make the result partial.
- `lockfileBehind` is `true` when `resolvedVersion` is older than the version
  `requestedExpression` asks for. `vulnerable`, `advisories`, `deprecated`,
  and `updateTarget` then describe the requested version, as the TUI's row
  does, until `restore` updates the lockfile.

A row without a `source` is never assessed. A vendored library whose folder
names no npm package is left unassessed, and one warning counts such
libraries.

Guget sends a package name to the public OSV database only when the package
came from the ecosystem's public registry. A private package gets an
`advisoryError` such as `not checked: found only in nexus.example.com`. That
gap is deliberate, so it does not make the result partial. Any other
`metadataError` or `advisoryError` adds one warning per registry problem,
naming up to three packages, and the command exits 7. When every NuGet
source fails and no other ecosystem's projects are listed, `list` exits 3.
See [vulnerabilities and privacy](tui.md#vulnerabilities-and-privacy).

The table adds an `ECOSYSTEM` column when a row is not NuGet, so a
NuGet-only listing looks as it always has.

A row of `list --metadata --format json`:

```json
{
  "ecosystem": "npm",
  "project": "web",
  "projectPath": "/path/to/src/web/package.json",
  "package": "typescript",
  "requestedExpression": "^5.4.0",
  "resolvedVersion": "5.4.5",
  "ownerPath": "/path/to/src/web/package.json",
  "referenceOwner": "/path/to/src/web/package.json",
  "versionOwner": "/path/to/src/web/package.json",
  "targetFramework": null,
  "targetFrameworks": [],
  "platform": "node >=18",
  "direct": true,
  "implicit": false,
  "editSupported": true,
  "editReason": null,
  "locked": false,
  "held": false,
  "global": false,
  "privateAssets": null,
  "download": false,
  "kind": "devDependencies",
  "role": "dev",
  "via": null,
  "versionRef": null,
  "source": "https://registry.npmjs.org/",
  "updateTarget": "5.9.3",
  "updateTargetCompatibility": "compatible",
  "updateTargetLimit": null,
  "latestStable": "5.9.3",
  "latestVersion": "5.9.3",
  "vulnerable": false,
  "advisories": [],
  "deprecated": false,
  "deprecationReasons": [],
  "alternatePackage": null,
  "metadataError": null,
  "advisoryError": null,
  "lockfileBehind": false
}
```

### Update other ecosystems

`update` finds the ecosystem that declares the package. `--file` takes a
manifest, and `--all` covers every declaration of the package in that
ecosystem:

```bash
guget update react --project ./src --dry-run --format json
guget update serde --project ./src --file tool/Cargo.toml
guget update left-pad --version 1.3.0 --project ./src --file web/package.json --restore
```

A package in several sections of a manifest moves in all of them, each as its
own range allows. `--kind devDependencies` updates that section only.

| Flag | Writes | TUI key |
| --- | --- | --- |
| none, `--latest` | The newest version the project's platform can use, past the declared range if need be, or the latest under the `stable` [update target](settings.md#other-ecosystems) or `--update-target stable`. | `u` |
| `--latest-compatible` | The newest version the project's platform can use, under the `compatible-stable` update target. | `u` |
| `--version VERSION` | That version. It must be valid in the ecosystem, and the project's registries [must have it](#name-a-version-yourself). | `v` |

The range keeps its style: `^1.2.3` becomes `^2.0.0`, and an exact npm
version stays exact. A version from a shared
entry, such as a catalog, a property, or `[workspace.dependencies]`, is
changed in that entry, and [moves whatever else uses
it](#packages-that-share-a-version). Each other declaration
moves to its own target, and a declaration already at or past its target is
left alone, so `update` never lowers a version. Exact pins, such as Cargo's
`=1.2.3`, Python's `===1.2.3`, Maven's `[1.2.3]`, or Gradle's `1.2.3!!`,
follow the TUI: `update` without a package leaves them where they are, and
`update PACKAGE` [asks, or exits 4](#exact-pins) when nobody can answer, unless
you pass `--include-pinned`. A [pinned range](#pinned-ranges), such as npm's
`~1.2.3` or Python's `~=1.4`, moves inside itself without a question; going past
it takes the same answer as an exact pin.

When more than one ecosystem declares the package, such as a NuGet package
and an npm package with the same name, `update` exits 4 and asks for
`--ecosystem`. A declaration Guget cannot edit, such as an npm `workspace:`
link or a Cargo path dependency, is left out with a warning that gives the
reason, as in the TUI's [read-only rows](tui.md#read-only-rows). When no
selected declaration can be edited, the command exits 4.

`update PACKAGE --version VERSION` writes the version you name into the
declaration and the lockfile, in every ecosystem. Inside the declared range it
raises the range's floor: `log = "0.4.20"` with `--version 0.4.25` becomes
`log = "0.4.25"`, and `idna>=3.6` with `--version 3.7` becomes `idna>=3.7`.
The declaration stays, and only the lockfile moves, when it says the version
already, as `0.4.20` does for 0.4.20 and `0.4.*` for 0.4.25, or, for npm,
Poetry, and PDM, when the version is the one the tool's own update would
choose. Those three take no version, so Guget asks the registry what the tool
would choose, but only for a version inside the range above the locked one; if
the registry does not answer, the manifest is edited, with a warning. A Maven
or Gradle range such as `[1.0,2.0)` is read-only.

Without `--version`, an update inside the declared range is the package
manager's own one-package move in the lockfile, when the lockfile records the
package, and the manifest stays as it is: `cargo update --precise`,
`uv lock --upgrade-package`, `poetry update`, `pdm update`, and `npm update`.
The
[TUI](tui.md#update-a-package-in-another-ecosystem) lists the commands. The
plan lists such a move with the operation `update lockfile` and the lockfile
as its path. Guget writes the move into a lockfile it writes; in one it
leaves to the package manager, the move is made only with `--restore`, as
part of the project's restore. Without it nothing changes, the plan has no
row for the move, and the command exits 0, or 4 when you named a version that
only the lockfile can hold. See
[lockfiles follow a restore](#lockfiles-follow-a-restore).

Every other `update` edits the manifest and the lockfile and runs no package
manager, as the TUI's `u` does; see
[lockfiles follow a restore](#lockfiles-follow-a-restore). A warning names a
lockfile left behind and suggests `--restore`, which restores the project
after the edit, as `r` does: `npm install`, for example. A failed restore
exits 6 after the edit. When no registry supplies the package for one of the
declarations, `update PACKAGE` changes none of them and exits 3. The error
names the project, and `--file` can update the others.

`add` and `remove` edit other ecosystems' manifests too; see
[add to other ecosystems](#add-to-other-ecosystems) and
[remove a package](#remove-a-package).

### Fix a vulnerable transitive package

`update PACKAGE` on a package that no project declares, but one resolves,
plans its fix instead of refusing. It takes every project, or those of
`--file`, finds the package in each one's resolved graph, and moves each
installed version past its known vulnerabilities. With `--version`, it moves
them to exactly [the version you name](#name-the-version-of-a-transitive-package):

```bash
guget list --project ./src --include-transitive --vulnerable --format json
guget update qs --project ./src --dry-run --format json
guget update qs --project ./src
```

The plan lists every way to move the package, best first:

1. Move it in the lockfile alone, to a fixed version every package requiring
   it allows.
2. Update a package that requires it to its lowest version inside the range
   the project declares for that package whose requirement allows a fixed
   version.
3. Update that package past its declared range, to its lowest such version.
4. Override the version for the whole project. The override's note names the
   packages whose requirements it overrides.

A fix that crosses a major version is labelled `major`: it may break code that
uses the package.

Each fix moves the package as little as fixes it, as `npm audit fix` without
`--force` and Dependabot do: to the lowest version that fixes every known
vulnerability in the installed minor version, else in the installed major
version, else the lowest fixed version of all. A fix that crosses a major
version is labelled `major`. A NuGet requirement such as `8.0.0` allows every
later version, so `System.Text.Json 8.0.0` with a fix in `8.0.5` gets
`override System.Text.Json 8.0.0 → 8.0.5`, not the newest major.

`update` applies the first fix the project's package manager can make, and a
dry run shows the plan and changes nothing. The JSON plan has a `fixes` array
with one row per fix: `package` and `version` (the transitive package and its
installed version), `kind` (`lock-move`, `bump-parent`, or `override`),
`moves`, `from`, and `to` (what the fix changes), `major`, `description`,
`chosen` (the fix applied), `refused` (why the package manager cannot make
it, or `null`), and `note`. The table lists the same rows. An applied
lockfile move is a change with the operation `fix: move in lockfile`, a parent
update `fix: update parent`, and an override `fix: override`, with an `update lockfile` row for the lockfile
Guget writes after it. Guget writes
the lockfile with any of them, as the tool's own move would, for
`package-lock.json`, yarn 4's `yarn.lock`, `Cargo.lock`, `uv.lock`,
`poetry.lock`, and `pdm.lock`. In any other lockfile, a move is made only with `--restore`, as
part of the project's restore, as an update inside the declared range is;
without it, it changes nothing and `lockfilesBehind` names the command that
makes it. A parent update or an override writes the lockfile as other edits
do (see [lockfiles follow a restore](#lockfiles-follow-a-restore)).

What each ecosystem can do:

| Ecosystem | Lockfile move | Parent update | Override |
| --- | --- | --- | --- |
| npm | Written by Guget to `package-lock.json`, as `npm update NAME` would (npm); when Guget leaves the lockfile to npm, `npm update NAME`, made inside the restore's own `npm update NAME... --no-save --no-audit --no-fund`; written by Guget to `yarn.lock`, as `yarn up -R NAME --mode=update-lockfile` would (yarn 2+). pnpm, bun, and yarn 1 update only declared packages. | Yes | `overrides` (npm, bun), `resolutions` (yarn), `pnpm.overrides` or the `overrides` of `pnpm-workspace.yaml` (pnpm). pnpm 11 reads only `pnpm-workspace.yaml`, which must exist. |
| Cargo | Written by Guget to `Cargo.lock`, as `cargo update -p NAME@LOCKED --precise VERSION` would | Yes | None. `[patch]` replaces where a crate comes from, and the replacement must still match every requirement. |
| Go | None. `go.sum` only checks module contents. | Declared parents only | A `require` in `go.mod`, as `go get MODULE@VERSION` writes it. Minimal version selection then takes it everywhere. |
| Python | Written by Guget, as `uv lock --upgrade-package NAME==VERSION` (uv), `poetry update NAME --lock` (Poetry), or `pdm update NAME --no-sync` (PDM) would. pip has no lockfile. | Yes for uv, Poetry, and PDM; declared parents only for pip | `override-dependencies` in `[tool.uv]` (uv), `[tool.pdm.resolution.overrides]` (PDM). Poetry and pip have none; pin the package in a constraints file. |
| Maven/Gradle | None. Maven keeps no lockfile, and Gradle's lock records its own resolution. | Declared parents only | A `<dependencyManagement>` entry (Maven), a `constraints` block in `dependencies` (Gradle). |
| NuGet | None. Restore takes the lowest version every requirement allows. | Declared parents only | A direct `PackageReference`, as `add` writes it, with its `PackageVersion` under central package management. With `CentralPackageTransitivePinningEnabled`, the `PackageVersion` alone, which pins the package for every project that uses that `Directory.Packages.props` with pinning on; the version must then be available from each one's sources. When `Directory.Packages.props` already has the package at another version, which every project using it shares, the override is refused with the `update --all` that changes it there. |
| LibMan | None | None | None. LibMan has no transitive packages. |

`npm update`, `yarn up`, `poetry update`, and `pdm update` take no version: each moves the
package to the newest version every requirement allows, so their lockfile
moves (and a transitive parent's update) name that version instead, unless
the registry publishes a newer one meanwhile. A move to the `--version` you
name is the exception. NuGet
plans from each project's [graph](#where-a-package-graph-comes-from), so a
project need not be restored first; `--restore` restores every project the fix changes,
including each project that reads a changed `Directory.Packages.props`.

Once an override sets a package, `update PACKAGE` moves that override, also
when the version in it does not exist.

A package with no known vulnerability is left alone with a warning, and the
command exits 0; pass `--version` to move it anyway. A package that no
project in scope resolves exits 4, as does one whose every fix is refused.
With `--restore`, a failed restore, and with it a failed lockfile move,
exits 6.

#### Name the version of a transitive package

`guget update qs --version 6.9.0` writes 6.9.0, higher or lower than the
installed version, or refuses. It makes the first of these that gives exactly
that version, and never updates a package that requires it:

1. A lockfile move, when every package requiring it allows the version and
   Guget can write the lockfile. `npm update` and the others that take no
   version are not run for it.
2. An override, whose note names the packages that do not allow the version.

When neither can, it exits 4 with the reason and writes nothing:

```text
guget: edit refused: no fix gives bytes 0.5.0: bytes 1.5.0 in app: 0.5.0 is not allowed by tokio-util 0.7.20 (^1.5.0)
```

- Go and Gradle take the highest version anything asks for, so a version below
  what another package needs is refused. So is a Gradle version that an enforced
  platform or the BOM of Spring's plugin overrides.
- NuGet restore can fail with NU1605 on a version below what another package
  needs. Guget writes the reference and warns.
- Cargo, Poetry, and pip have no override, so Cargo and Poetry write only a
  version every requirement allows, and pip none.

A version no registry has exits 4 and names the newest one. When a registry
does not answer, the version is written unchecked and the command exits 7. A
lockfile move that needs that registry then waits for `--restore`, or is
refused where the tool's command takes no version. In a project already at the
version nothing changes. With several projects, the ones that refuse get a
warning and the others are written.

### Lockfiles follow a restore

`add`, `update`, and `remove` change manifests and write each edited
project's lockfile, as its package manager would after the edit; the
[TUI](tui.md#lockfiles-follow-a-restore) lists the lockfiles Guget writes.
Guget never creates a lockfile. Without `--restore` they run no package
manager, as the TUI's edits run none. A written lockfile's plan rows are
`update lockfile`, one for each lockfile and version of a declared package,
also for `update` without a package, and one for a transitive package that a
[fix](#fix-a-vulnerable-transitive-package) overrides. The transitive packages
that move with them have no row, so `git diff` on the lockfile can show many
more changes than the plan. A written lockfile is not in `lockfilesBehind`. A dry run
writes and runs nothing.

After `--version`, a lockfile Guget writes holds the version you name, higher
or lower than the locked one, with the transitive packages the tool's own
command moves with it: `npm install NAME@VERSION`, `cargo update -p NAME
--precise VERSION`, or `uv lock --upgrade-package NAME==VERSION`. When the
declared range already admits the version as written (`^7.3.0` for 7.3.0),
only the lockfile changes. If Guget cannot write it, nothing is written and the
command exits 4, in every ecosystem:

```text
edit refused: serde "1.0.150" already allows 1.0.150, and Cargo.lock is left to restore: the resolution needs Cargo's backtracking; --restore asks cargo to move it
```

The last part is there when the package manager has a command for the move.
With `--restore`, Guget then leaves the move to that command.

`Cargo.lock` and `gradle.lockfile` keep the locked version when another
package needs a newer one, because Cargo and Gradle do. The package then gets
no `update lockfile` row, and a warning gives the reason:

```text
log stays at 0.4.35 in Cargo.lock: lib needs ^0.4.20
```

When old entries of a lockfile conflict with the edit, Guget rebuilds them and
names their packages on stderr and in `notes`, as in `guget: Cargo.lock: old
entries removed to resolve: b, c`.

When Guget cannot write a lockfile the way its tool would, a warning says
why, as in `bun.lockb is left to restore: binary format`, and the
lockfile is left to the package manager. After `--version`, the warning also
says when the restore may keep the locked version, because the new range
admits it. For Cargo and uv, a version you pick inside the range gets a warning
with the command that locks exactly it, which `--restore` runs:

```text
restore alone may lock another log than 0.4.25; to lock 0.4.25, run: cargo update --workspace && cargo update -p log@0.4 --precise 0.4.25
```

Without `--restore` the lockfile stays behind, and a warning on
stderr names it and how to bring it up to date:

```text
Guget runs no package manager; to bring web/package-lock.json up to date, pass --restore, or run guget restore --file web/package.json later
```

A .NET edit says `Guget changes project files only; restore App, Other with
--restore, or later with guget restore --file …`, or the number of projects
when there are more than three. When Guget wrote a `packages.lock.json` too, the
line names it, or counts them: `Guget changes project files and
App/packages.lock.json only; …`.

An update inside the declared range is a move in the lockfile alone. Guget
writes it into a lockfile it writes. In one it leaves to the package
manager, only the tool makes the move, so without `--restore` it writes
nothing and the plan has no row for it. After `--version` it is refused, as
above. Otherwise a warning names the command that makes it:

```text
serde 1.0.200 is inside the declared range, so only Cargo.lock moves; Guget runs the package manager only with --restore, so nothing changed for it. Make the move with: guget update serde --file Cargo.toml --restore
```

When an update is only such moves, it prints `no files changed: the update
moves only lockfiles, which takes --restore`, its `status` is `unchanged`,
and it exits 0. A later `guget restore` does not know the move, because the
CLI keeps no state between commands: run the update again with `--restore`,
as the `command` field of the move says.

With `--restore`, Guget makes the edit, then restores each project it
touched once, as `guget restore` does, and makes the moves as part of that
restore, as the TUI's `r` does. npm runs one
`npm update NAME... --no-save --no-audit --no-fund` in place of
`npm install --no-audit --no-fund`, and uv one
`uv sync --upgrade-package NAME==VERSION`, with one `--upgrade-package` per
move. Cargo, Poetry, and PDM run the moves first (`cargo update -p
NAME@INSTALLED --precise VERSION` per crate, `poetry update NAME... --lock`,
`pdm update NAME... --no-sync`), then the restore. The lockfiles the restore
changed are listed in `changed`. A failed restore exits 6, and `restore` is
`failed`, as for any restore.

Another requirement of the project can rule out the version a move asks for.
`click<8.1` beside `flask>=2.0` keeps flask below 2.3, for example. The other
changes still reach the lockfile. When uv refuses the version, Guget runs
`uv sync` again with `NAME<=VERSION`, which takes the newest version that
fits. When Cargo refuses it, Guget leaves that crate out. Poetry, PDM, and npm
leave the package where it is. A warning names the package:

```text
flask stays at 2.2.5 in uv.lock: the project's other requirements rule out 3.0.3
```

Its plan row then has the version the lockfile holds, with the operation
`unchanged` when the package did not move at all. `update` without a package
still exits 0. `update PACKAGE` exits 6. The package stays outdated in `list`,
because Guget does not read the requirements of each newer Python or Cargo
version.

`guget update` without a package runs no tool without `--restore` either. It
prints one summary for the run, dry run or not:

```text
Guget runs no package manager: 2 lockfiles are behind and 1 project without a lockfile needs a restore; pass --restore, or run guget restore later
3 updates inside the declared range move only the lockfile and did not change: a 1.2, b 3.4, c 5.6; run the command again with --restore to make them
```

The first line counts the .NET projects to restore too, as in `2 .NET projects
need a restore`. The second line appears only when moves wait. With `--restore`, it restores
once at the end and makes the moves.

The JSON document's `lockfilesBehind` lists the lockfiles the command leaves
behind, one entry per project. It is always present, and `[]` when nothing
is behind. With `--restore` it lists only the projects whose restore failed
after an `update` without a package. A .NET project is listed when it has a
`packages.lock.json` and the command edits its project file or a file it takes
the package's version from, such as `Directory.Packages.props`. Projects with
nothing to restore, such as a Maven project, are left out. `guget update`
without a package merges every project's entries.

```json
{
  "ecosystem": "npm",
  "project": "web",
  "projectPath": "/abs/web/package.json",
  "lockfile": "/abs/web/package-lock.json",
  "edited": true,
  "pendingMoves": [
    {"package": "left-pad", "version": "1.3.0",
     "command": "guget update left-pad --version 1.3.0 --file web/package.json --restore"}
  ],
  "restore": "guget restore --file web/package.json"
}
```

| Field | Meaning |
| --- | --- |
| `ecosystem` | The project's ecosystem. |
| `project` | The project's name. |
| `projectPath` | Absolute manifest path. |
| `lockfile` | Absolute lockfile path, or an empty string for a project without one: LibMan libraries, or an npm project before its first install. |
| `edited` | `true` when the command edited the project's manifests. |
| `pendingMoves` | The moves inside the declared range that did not run, each with `package`, `version`, and `command`, the `guget update … --restore` that makes the move. When moves of several packages wait in one lockfile, which can need one another, `command` is the same for all and makes them together. `[]` when none wait. |
| `restore` | The `guget restore` command that brings the lockfile up to date, or an empty string after an `add` of a Go module no code imports, which a separate restore would drop. |

Some tools load code the project provides while they resolve, also in a
restore: pnpm loads the project's `.pnpmfile.cjs`, and `yarn` hands the
command to the Yarn release a `yarnPath` (or Yarn 1's `yarn-path`) names.
npm, pnpm and Yarn run without their audit, update-check and telemetry
requests; see [npm](ecosystems/npm.md#restore-and-update-the-lockfile).

### Restore other ecosystems

`restore` makes other ecosystems' projects ready to build with their own
package managers, as each tool's users would:

```bash
guget restore --project ./src
guget restore --project ./src --file web/package.json
guget install --project ./src --ecosystem npm,cargo --format json
```

| Ecosystem | Command |
| --- | --- |
| npm | `npm install --no-audit --no-fund`, `pnpm install`, `yarn install` (Yarn 1 and 2+), or `bun install`, once at a workspace root. It fills `node_modules`, updates the lockfile when the manifests changed, creates one when there is none, and runs the packages' install scripts. With `--restore` on an update whose moves wait, npm runs `npm update NAME... --no-save --no-audit --no-fund` instead, which installs the same way and makes the moves. A Deno project has no restore. |
| Python | `uv sync` (`uv sync --all-packages` in a uv workspace), `poetry lock` then `poetry install`, or `pdm install`. Each locks when the lockfile is missing or behind, then syncs the project's environment, building packages that need it. Poetry locks with its own `poetry lock` first (`poetry lock --no-update` for a Poetry 1 lockfile), because `poetry install` refuses a `poetry.lock` the manifest has moved past. `poetry install` gets `--no-root` when Poetry would find no package for the project, where it would fail after installing the dependencies. A project with requirements files only gets its lockfile update: `pip-compile` or `uv pip compile` for a `requirements.in`. |
| Cargo | `cargo update --workspace`, then `cargo fetch`, which downloads every crate into Cargo's cache without building: no build script runs. Without a `Cargo.lock`, `cargo fetch` alone, which creates it. |
| Go | `go mod tidy`, then `go mod download`, which fills the module cache; no code runs. `go mod tidy` drops a module no package needs. With `--restore` on `add` or `update`, `go get` puts back the module that command wrote; a separate `guget restore` does not. A vendored module runs `go mod vendor` or `go work vendor` instead. |
| Maven/Gradle | `gradle dependencies --write-locks`, or `--update-locks` for the changed packages, when the build keeps lockfiles. Maven keeps none, so nothing runs. |
| LibMan | `libman restore`, which puts the library files on disk. |

The npm-family and Python installs run code from the packages and the
project, as `npm install` and `uv sync` do on their own; run `restore` on a
project you trust. Opening a workspace runs none of them.

`restore` restores every project Guget can, as `R` does in the TUI. `--file` with
a manifest restores that project, as `r` does. Members of a workspace share
one run, in the root's directory. `--ecosystem` keeps only the named
ecosystems. .NET projects are restored first, then the others, and the package
managers' output goes to stderr.

A project Guget has no restore for, such as a Deno project or requirements
files without a lockfile, and a LibMan project of copied libraries without a
`libman.json`, exit 4 with the reason. When there is nothing to restore at
all, the command exits 4. A failed restore does not stop the others; the
command exits 6. A manifest Guget cannot read is named in a warning and the
others are restored; the command exits 7, or 0 when `--file` names only other
projects.

A restore that succeeded can still leave something to do. Guget then warns
after the tool's output, and in the JSON `warnings`, for `restore` and for
`--restore` alike. It names install scripts that npm, pnpm, or Bun skipped, and
peer requirements that npm overrode:

```text
guget: warning: web: npm skipped esbuild's install script (allowScripts); npm install-scripts ls reviews them
```

Each restore or lockfile command has a time limit, 10
minutes unless the `tool-timeout` setting gives another; see
[settings](settings.md#keys). A command that passes it is stopped, together
with the processes it started, and counts as failed. On Linux and macOS a
process that left the command's process group, as a daemon does, keeps
running. The tools get no input,
so a tool that reads an answer from it fails instead of hanging; only `dotnet
restore --interactive`, which `--interactive` asks for, gets the terminal's
input to sign in. A program that opens the terminal itself, as `ssh` does for
a passphrase, can still ask there.

### NuGet turned off

With `nuget` left out of the `ecosystems` setting, a command that would work
on NuGet exits 4: `add` to a .NET project, and any command whose
`--ecosystem` names only `nuget`. The message names where the setting comes
from and how to change it, for example:

```text
guget: NuGet is turned off by GUGET_ECOSYSTEMS=npm; unset it or add nuget to it
```

Every command works on the ecosystems that are turned on. A value of
`ecosystems` that Guget does not understand adds a warning to every command
that reads a workspace.

## Choose an output format

Every command that produces rows accepts `--format`, `--output`, and
`--no-headers`. That covers `list`, `show`, `why`, `graph`, `sources`, `search`, `add`,
`update`, `remove`, `restore`, `detect`, and `config show`. `--format` takes one of these values:

| Format | Output |
| --- | --- |
| `table` | Aligned columns with a header row. File paths inside the workspace are shown relative to it. |
| `tsv` | Tab-separated columns with a header row. File paths are absolute, as in JSON. |
| `json` | One document with the rows, warnings, and status. |
| `jsonl` | One JSON row per line. |
| A Go template | One line per row, rendered from the template. |

The default is `table` only when stdout is a terminal and no `--output` file is
named (`--output -` means stdout). Otherwise the default is `tsv`, so redirected
output and files are tab-separated. Pass `--format` explicitly in scripts.

`--no-headers` omits the header row of `table`, `tsv`, and table templates.

### Templates

A template uses Go [text/template](https://pkg.go.dev/text/template) syntax.
Its fields are the JSON keys of one row, exactly as in `json` and `jsonl`
output, so `{{.package}}` reads the `package` key. A key that some rows
leave out, such as `paths`, is `null` on those rows. Type `\t` for a tab.

```bash
guget list --project ./src --format '{{.package}} {{.requestedExpression}}'
guget list --project ./src --format '{{.package}}@{{.resolvedVersion}}'
guget search Serilog --project ./src --format '{{.package}}{{"\t"}}{{.version}}'
guget restore --project ./src --format '{{.project}} {{.status}}'
```

A `table ` prefix aligns the columns and adds a header row of the field names
in upper case:

```bash
guget list --project ./src --format 'table {{.project}}\t{{.package}}\t{{.resolvedVersion}}'
```

```text
PROJECT     PACKAGE          RESOLVEDVERSION
App.csproj  Newtonsoft.Json  13.0.4
```

A `null` value prints as empty text and is false in `{{if}}`. Templates can
call four functions: `json` (encode a value as JSON, so `null` stays `null`),
`join` (join a list with a separator), `lower`, and `upper`:

```bash
guget list --project ./src --format '{{.package}} {{join .targetFrameworks ","}} {{json .resolvedVersion}}'
```

Guget checks the template and its field names before it reads the workspace,
runs MSBuild, or contacts a source. A syntax error or an unknown field exits 1 and
lists the valid fields. Guget also runs the template once on a sample row with
every field empty and one item in each list. An error such as reading a field
of a text value, for example `{{.status.x}}` on a `restore` row, exits 1 as
well. A template can still fail on real values in a branch the sample skips.
If that happens after an edit or restore has run, the command exits 5 and the
change stays in place.

For add, update, and remove, a dry run renders the plan rows. Applying renders
the one result document, so its fields are the document's top-level keys such
as `status` and `changed`.

### Output files

Save output with `--output`, or capture stdout:

```bash
guget list --project ./src --format json --output packages.json
guget list --project ./src --format json > packages.json
```

`--output` never overwrites a workspace input such as a project, a props file,
a NuGet.Config, a solution file, a `global.json` in or above the workspace, or
a project's `packages.lock.json`. Guget checks the destination before any
evaluation, network request, or edit, and exits 5 if it is unusable. The file
is replaced atomically after the result renders.

Every format sends warnings to stderr; JSON also includes them in `warnings`.
If writing the result fails after an edit, the command exits 5 and explains
that changes were already applied. Inspect the project before retrying.

## Read JSON documents

Every JSON document starts with the same keys:

```json
{
  "schemaVersion": 1,
  "command": "list",
  "status": "ok",
  "error": null,
  "workspace": "/path/to/src",
  "packages": [],
  "warnings": []
}
```

Every key is always present. Arrays are `[]` when empty, and unknown values are
`null`. `schemaVersion` stays 1 while changes only add keys.

The rows sit under a key named for the command:

| Command | Rows | Other keys |
| --- | --- | --- |
| `list`, `show` | `packages` | `workspace`, `updateTarget`, `warnings`; `versions` with `show --versions` |
| `why` | `paths` | `workspace`, `package`, `warnings` |
| `graph` | `nodes` | `workspace`, `package`, `hops`, `warnings` |
| `sources` | `sources` | `workspace`, `warnings` |
| `search` | `results` | `workspace`, `query`, `warnings`, `couldSearch` (when [`search`](#search-configured-sources) cannot ask which ecosystem) |
| `add`, `update`, `remove` | `changes` | `workspace`, `dryRun`, `updateTarget`, `skipped`, `changed`, `restore`, `rolledBack`, `conflicting`, `unrecovered`, `warnings`, `lockfilesBehind`, `notes` (when there is one), `alsoUpdates` (for [packages that must move too](#packages-that-must-move-too) and [pins](#exact-pins)), `removesFrom` and `removesFromSections` (when a [removal](#remove-a-package) asks), `couldTake` (when [`add`](#add-a-package) cannot ask which project), `fixes` (for a [transitive fix](#fix-a-vulnerable-transitive-package)) |
| `restore` | `projects` | `workspace`, `warnings` |
| `detect` | `projects` | `workspace`, `ecosystems`, `manifestNames`, `manifestPatterns`, `elapsedMs`, `warnings` |
| `config show` | `settings` | `path`, `warnings` |

`status` is one of these values:

| Status | Meaning |
| --- | --- |
| `ok` | The read finished with complete data. |
| `partial` | Some requested data could not be produced; see `warnings`. |
| `dry-run` | A mutation plan was previewed. |
| `changed` | A mutation edited files, listed in `changed`. |
| `unchanged` | A mutation found nothing to edit. |
| `refused` | The edit policy refused the change. |
| `invalid` | Input such as a `--source` name or `--file` path was not valid for the workspace. |
| `failed` | Workspace, source, write, or restore failure. |
| `timed-out` | `--timeout` expired. |
| `interrupted` | The command was interrupted. |

For a mutation, `restore` is `not-requested`, `skipped-dry-run` for a dry run
with `--restore`, `skipped` when no edit was needed, `succeeded`, or `failed`.
For `update`, the number `skipped` counts declarations left unchanged. Without a
package these are every outdated one the run leaves, such as a pin, a held range,
or a read-only one, and in the packages it does update, those with nothing newer.
The warnings give the reasons.
A failed edit can list `rolledBack`, `conflicting`, and `unrecovered` paths.
Inspect unrecovered files and preserved external edits before retrying.

Paths in every command except `detect` use the absolute form of the
workspace scan. Guget does not resolve symbolic links in output, so `list`,
`show`, plans, and `restore` report one file the same way. `detect` reports
paths relative to the workspace, with `/` separators.

For the values that changed since v1.12.0, see
[JSON output](upgrading.md#json-output) in the upgrade guide.

### Errors

With `--format json`, a command that fails after its arguments are parsed still
writes one document to stdout, or to `--output`. The document has the failing
`status`, a message in `error`, and whatever data the command had gathered. If
the `--output` file itself was refused, the document goes to stdout. The exit
code is the same as without JSON.

Usage errors, such as an unknown flag or a missing argument, print only to
stderr. With `jsonl` and templates, failures also print only to stderr.

```bash
guget update Example --project ./src --file App/App.csproj --version 2.0.0 --format json
```

```json
{
  "schemaVersion": 1,
  "command": "update",
  "status": "refused",
  "error": "Example is not declared by any project in the selected scope, nor in their resolved graphs",
  "workspace": "/path/to/src",
  "dryRun": false,
  "updateTarget": null,
  "changes": [],
  "skipped": 0,
  "changed": [],
  "restore": "not-requested",
  "rolledBack": [],
  "conflicting": [],
  "unrecovered": [],
  "warnings": [],
  "lockfilesBehind": []
}
```

## Read exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success, including no change needed, an empty search, an unreferenced `show` package, or an update inside the declared range without `--restore`, which changes nothing. |
| `1` | Usage or invalid input: unknown flag, conflicting flags, invalid version string or template, unknown `--source` name, a `--file` that is not a discovered project. |
| `2` | Workspace failure: bad `--project`, no projects, or a project file Guget cannot read. For a manifest outside .NET, `update`, `remove`, `add`, and `restore` exit 2 when no other project has or takes the package, or can be updated or restored, or `--file` names that manifest; `list`, `why`, and `graph` when they read no other project, and `graph` when `--file` names it. Beside projects they can work on, they print a warning, and exit 7 only as that row says. |
| `3` | Source, authentication, or metadata failure. |
| `4` | Refused: an edit refused by ownership, pin, or version-selection policy; a package that more than one ecosystem declares, without `--ecosystem`; an update that moves other packages too, without a yes or `--include-needed`; a removal from several projects, without a yes or `--all`; an `add` that several projects could take, or a `search` where several ecosystems have projects, with nobody to ask; a `--version` that no registry of a project has; nothing to restore; or a command or `--ecosystem` that the [`ecosystems` setting](settings.md#ecosystems) turns off. |
| `5` | File write or rollback failure, or an unusable `--output`. Inspect changed files before retrying. |
| `6` | Restore failure. An edit may already be present. |
| `7` | Partial result: some requested data could not be produced, `add` or `remove` left a project it could not edit, or a manifest the command was asked about could not be read: any in the workspace for `list`, and for `graph`, `update`, and `restore` without `--file`; for `why`, and for `update PACKAGE` and `remove` without `--file`, one that may have the package; and one in a folder `--file` names. Inspect warnings before using it. `update PACKAGE` exits 3 and writes nothing when no registry answers for one project. |
| `124` | A time limit expired: `--timeout`, or the 30-second default for `search` and for fetching package metadata. Guget prints `guget: timed out after` and the duration, and names the metadata sources it was still waiting for, if any. |
| `130` | Interrupted. Check the current state before retrying a mutation. |

Warnings about permanent conditions do not change the exit code. Examples are a
restore-only source skipped by search and a package file Guget does not read,
such as a `packages.config` beside a project that uses `PackageReference`.

Codes each command can return besides 0, 1, and 130. Every command that
accepts `--timeout` can also return 124.

| Command | Other codes |
| --- | --- |
| `list` | 2, 3, 4, 5, 7 |
| `show` | 2, 3, 4, 5, 7 |
| `why` | 2, 4, 5, 7 |
| `graph` | 2, 4, 5, 7 |
| `sources` | 2, 4, 5 |
| `search` | 2, 3, 4, 5, 7 |
| `add` | 2, 3, 4, 5, 6, 7 |
| `remove` | 2, 4, 5, 6, 7 |
| `update` | 2, 3, 4, 5, 6, 7 |
| `restore` | 2, 4, 5, 6, 7 |
| `detect` | 2, 5 |
| `config` | 5 |
| `self-update` | 3, 4, 5 |
| `completion`, `version`, `help` | none |

## Use the CLI in CI and agents

Fail a pipeline when a package has a known vulnerability, or when Guget
could not check one. `--vulnerable` lists only packages found vulnerable.
A package whose vulnerabilities were not checked is left out, so an empty
list alone does not mean a clean result. Fail on exit 7 and on any warning
too:

```bash
status=0
guget list --project ./src --vulnerable --format json > vulnerable.json || status=$?
if [ "$status" -ne 0 ]; then
  jq -r '.warnings[]?' vulnerable.json 2>/dev/null
  exit "$status"
fi
if jq -e '.warnings | length > 0' vulnerable.json > /dev/null; then
  jq -r '.warnings[]' vulnerable.json
  exit 1
fi
if jq -e '.packages | length > 0' vulnerable.json > /dev/null; then
  jq -r '.packages[] | "\(.project) \(.package) \(.resolvedVersion): \([.advisories[] | select(.informational == null) | .severity] | join(","))"' vulnerable.json
  exit 1
fi
```

Exit 7 means a source or the advisory service failed. A warning that
starts with `vulnerabilities not checked:` counts the packages Guget did
not check, including private packages it never sends to a public advisory
service. Each row's `advisoryError` or `metadataError` in
`list --metadata --format json` says why.

Preview every available update, then apply them:

```bash
guget update --project ./src --dry-run --format json
guget update --project ./src --format json
```

Fail a pipeline when an edit is refused, and keep the refusal for the log:

```bash
if ! guget update Newtonsoft.Json --version 13.0.4 --project ./src --all --format json --output update.json; then
  jq -r '.status + ": " + (.error // "")' update.json
  exit 1
fi
```

Preview, check the plan, then apply:

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --all --dry-run --format json > plan.json
jq -r '.changes[] | "\(.operation)\t\(.path)"' plan.json
guget update Newtonsoft.Json --version 13.0.4 --project ./src --all --format json
```

`guget restore` and `--restore` update a lockfile that is behind, also where
`CI` is set and the package manager alone would refuse to. To check that a
lockfile is current, run the package manager's own frozen install, such as
`npm ci` or `pnpm install --frozen-lockfile`.

Guget never waits for an answer here: an update that moves other packages
too exits 4 and lists them in `alsoUpdates`, and `--include-needed` moves
them too. See [packages that must move too](#packages-that-must-move-too).
One that moves a [pin](#exact-pins) exits 4 the same way, and
`--include-pinned` moves it.

List references whose restored version is unknown:

```bash
guget list --project ./src --format json | jq -r '.packages[] | select(.resolvedVersion == null) | "\(.project) \(.package)"'
```

Stream rows for line-oriented tools:

```bash
guget list --project ./src --format jsonl | jq -c 'select(.locked)'
guget list --project ./src --format '{{.package}}' --no-headers | sort -u
```

Treat exit code 7 as usable but incomplete. In Python:

```python
import json
import subprocess

result = subprocess.run(
    ["guget", "list", "--project", "./src", "--format", "json"],
    capture_output=True,
    text=True,
)
if result.returncode not in (0, 7):
    raise SystemExit(result.stderr or f"guget exited {result.returncode}")

data = json.loads(result.stdout)
for warning in data["warnings"]:
    print(warning)
for package in data["packages"]:
    print(package["package"], package["requestedExpression"])
```

Set `--timeout` on commands that read the workspace or contact sources, so a slow
SDK or source cannot stall a job. A timeout exits 124, which is distinct from an
interrupt.

## Complete commands in your shell

```bash
source <(guget completion bash)
source <(guget completion zsh)
guget completion fish | source
```

Completion offers commands, each command's flags, and fixed values such as
`--format` choices. In bash, flags are offered once you type `-`; otherwise
bash completes file and directory names, for example after `--project` or
`--output`.

To update the Guget executable, use `guget self-update` as described in
[installation and updates](installation.md#update-guget).
