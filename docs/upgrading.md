# Upgrade from 1.12

Guget 2.0 reads npm, LibMan, Go, Cargo, Python, Maven, and Gradle packages
besides NuGet. It keeps your settings file, and `guget self-update` moves
1.12 to it. This page lists what works differently from v1.12.0, mostly for
scripts.

`list`, `show`, `search`, `sources`, `remove`, and `restore` take the flags
they took in v1.12.0, as do `add --version` and `update --version`. What they do in some cases has
changed: see [update](#update), [add and remove](#add-and-remove), and
[list and show](#list-and-show). The
`--latest-stable` flag [is gone](#the---latest-stable-flag-is-gone). Exact pins
still stay unless you pass `--include-pinned`, and
[exit codes](cli.md#read-exit-codes) mean the same.

## Every ecosystem is on

`guget update` in a .NET repository now also edits its `package.json`,
`libman.json`, and other manifests. To keep a script on NuGet, pass
`--ecosystem nuget`. To turn the others off everywhere, set
[`ecosystems`](settings.md) to `nuget`, or `GUGET_ECOSYSTEMS=nuget`:

```bash
guget update --ecosystem nuget --dry-run
```

`guget search` searches [one ecosystem at a
time](cli.md#search-configured-sources). It searches NuGet as before when only
.NET projects are found, or when the workspace directory itself has a .NET
project and no other. In a
script for a repository with other projects too, pass `--ecosystem nuget`: when
several ecosystems could be meant, `search` asks, or exits 4 with no terminal.

A query in another ecosystem's form, such as `@scope/name`, `group:artifact`,
or `example.com/mod`, is no longer sent to the NuGet sources. `search` exits 4
when the workspace has no project of that ecosystem. `--ecosystem nuget`, or
`--source` with the name of a NuGet source, sends it to NuGet all the same.

## The `--latest-stable` flag is gone

`update PACKAGE --latest-stable` wrote the latest stable version even when the
project could not use it. `update` now exits 1 with
`unknown flag --latest-stable`. Use one of these instead:

| To write | Use |
| --- | --- |
| The newest stable version the project can use | No version flag |
| One version, whatever the project can use | `--version VERSION` |
| The latest stable version, as `dotnet package update` chooses it | `--update-target stable` |

In v1.12.0 `--latest-stable` was short for `--latest --update-target stable`,
so that is the direct replacement in a script. It can still
[hold back](#updates-that-hold-back) when other packages must move too.
`--version` writes only the package you name.

The `a` and `A` keys, which wrote the same version, are gone too. In the TUI,
press `v` and pick a version.

## Commands that failed and now work

| Command | In v1.12.0 | Now |
| --- | --- | --- |
| `update PACKAGE` with no version flag | Exit 1 | Writes the [update target](cli.md#let-guget-choose-the-version), as `--latest` does |
| `update PACKAGE` and `restore` with no `--file` or `--all` | Exit 1 | Cover [every project](cli.md#choose-project-scope) |
| `add PACKAGE` with no `--file` | Exit 1 | Adds to the project in the directory, or the only one below it. When several could take it, asks, or exits 4 with no terminal |
| `remove PACKAGE` with no `--file` or `--all` | Exit 1 | Removes it from the project that has it; asks first when several do |
| `update` with no package | Exit 1 | Updates [every outdated package](cli.md#update-every-outdated-package) |
| `add PACKAGE` with no version flag, or with `--latest` | Exit 1 | Adds the update target. It [passes over a version](cli.md#add-a-package) that needs a package the project declares lower, or one no source has |
| `add PACKAGE --latest-compatible` | Exit 4 | Adds the update target |
| `update` of a version that a property sets, such as one in `Directory.Build.props` | Exit 4 | Edits the property |
| `remove` of a package whose version a property sets | Exit 4 | Removes the reference and leaves the property |
| `update` of a package with one version per target framework | Exit 4 | Edits each to its own target. `changes` has a row for each, with the framework in the new `targetFramework` key |
| `update` of a package that no project references directly | Exit 4 | [Fixes a vulnerable one](cli.md#fix-a-vulnerable-transitive-package), or updates the [central version that pins it](cli.md#nuget-transitive-pins) |

## Updates that hold back

- An update that needs other packages moved too no longer writes the one
  package alone. The TUI asks once and lists them all. The CLI writes nothing,
  exits 4, and lists them in `alsoUpdates`. Pass `--include-needed` to move
  them too. A script that updates one package at a time meets this most. See
  [packages that must move too](cli.md#packages-that-must-move-too).
- A floating version such as `2.8.*` stays as it is. When no project has
  anything newer to move to, `update PACKAGE` exits 4 until you pass
  `--include-pinned`, where v1.12.0 exited 0. When another project can move,
  only that one does, and the command exits 0. Pass `--include-pinned` to move
  both, as v1.12.0 did without it.
- A float or range keeps its form when it moves: `3.*` becomes `4.*`, where
  v1.12.0 wrote the version itself. This holds for `--version` too:
  `--version 7.2.3` turns `[7.0.0,8.0.0)` into `[7.2.3,8.0.0)`.
- A range with an upper bound moves inside the bound. For
  `System.IdentityModel.Tokens.Jwt`, `[7.0.0,8.0.0)` becomes `[7.7.3,8.0.0)`,
  where v1.12.0 wrote `8.26.0`. With nothing newer inside the bound, or with a
  `--version` past it, `update PACKAGE` writes nothing and exits 4, also with
  `--include-pinned`. v1.12.0 wrote the newer version and exited 0. Edit such a
  range by hand to go past it. See [pinned ranges](cli.md#pinned-ranges).
- The update target skips a version that
  [dropped its build for your .NET](settings.md#versions-without-a-build-for-your-net).
  A `net8.0` project gets a 10.x `Microsoft.Extensions` package where v1.12.0
  offered 11.x.
- Without `--file`, projects linked by `ProjectReference` move to one version they
  can all use.

## Lockfiles

Guget updates an existing `packages.lock.json` itself, together with the
project file, and lists it in `changed`. Each package that moves in it has an
`update lockfile` row in `changes`, for `add` and `remove` too. A lockfile it leaves to a restore is
in the new `lockfilesBehind` array. See
[lockfiles follow a restore](cli.md#lockfiles-follow-a-restore).

## Update

`update PACKAGE` follows the same rules in a .NET project as in every other
ecosystem, and as in the TUI. For a script written against v1.12.0, besides
[updates that hold back](#updates-that-hold-back):

| Case | In v1.12.0 | Now |
| --- | --- | --- |
| `--all` with an exact pin such as `[1.0.0]` in one project | Updates the others, adds a `skip (pinned)` row, and exits 0 | Exit 4, nothing written, and the pin in `alsoUpdates`. `--include-pinned` moves it too, and `--file` updates the other projects alone |
| `--dry-run --file` for a project with an exact pin | Exit 4 | Exit 0. The plan has the pin, `alsoUpdates` lists it, and `notes` names `--include-pinned` |
| `--all --dry-run` with an exact pin | A `skip (pinned)` row, exit 0 | An `update version` row, exit 0. The same command without `--dry-run` exits 4 until you pass `--include-pinned`, as `alsoUpdates` and `notes` say |
| A version from an MSBuild property | Exit 4, edit the property yourself | Updates the property. When other packages use it, exit 4 and those packages in `alsoUpdates`, until you pass `--include-needed` |
| `--version` with a version from an MSBuild property | Exit 4 | Updates the property for every package that uses it, with a row for each |
| Several `--file` projects, where one does not have the package | Updates the others, exit 0 | Exit 4, `A is not declared in two/two.csproj`, nothing written |
| A package a project has only as a `PackageDownload` | Exit 4, `package "A" is not installed in the selected scope` | Exit 4, `A is read-only here` |
| `--file` for one of several projects that share a central version | One row for `Directory.Packages.props` | Also a row for each other project, with `projectPath` |
| `--version` with the version the project has | No row | An `unchanged` row |
| `skipped` | Counts exact pins left where they are | Counts declarations with nothing newer |
| `--version` with an unlisted or deprecated version | Written | Written, with a warning |
| `--version` with a version the sources of a project do not have | Written | Exit 4, nothing written in any project |
| `--version` with a version that needs a package the project declares lower, or that no source has | Written | Written, with a [warning](cli.md#name-a-version-the-project-cannot-meet) |
| `--version` when a source that may have the version does not answer | Written, exit 0 | Written, with a warning, and exit 7 |
| `--file` for a project that another one references, or that references another | No warning | A warning names each linked project that stays on an older version, or that now needs another package newer |
| `update` without `--restore` | No warning | `warnings` names the projects to restore and the `guget restore` command for them, or counts them when you name no package. The exit code is still 0 |
| No source has the package or answers | Exit 3, `no source supplied metadata for A` | Exit 3, `no registry supplied metadata for A` and the reason |
| One source fails and another answers | Writes the update and exits 0, with a warning | Writes the update and exits 7, with a warning |
| A `package.json` or another ecosystem's manifest that Guget cannot read, for `update`, `remove`, and `restore` | Not looked at, exit 0 | The .NET projects are changed and a warning names the file. The exit code is 7, or 0 when `--file` names the .NET projects. `--ecosystem nuget` leaves the file out |
| `package` in a `changes` row | As you typed it | As the project spells it |

## Add and remove

`add` and `remove` follow the same rules in a .NET project as in every other
ecosystem, and as in the TUI. For a script written against v1.12.0:

| Case | In v1.12.0 | Now |
| --- | --- | --- |
| `remove --all` of a reference that projects get from an imported file, or of a `GlobalPackageReference` | Exit 4, nothing written | Removes it from that file |
| `remove` of a package a project has only as a `PackageDownload` | Exit 4 for that project alone. Beside a project with a reference, exit 0 and no word about it | Exit 4 for that project alone, or exit 7 with a warning when a reference was removed too |
| `remove` without `--restore` | No warning | `warnings` names the projects to restore and the `guget restore` command for them. The exit code is still 0 |
| `remove` of a package the `--file` project does not have | Exit 4, `package "A" is not installed in the selected scope` | Exit 4, `A is not declared in App/App.csproj` |
| `package` in a `changes` row of `remove` | As you typed it | As the project spells it |
| `add --version` with a version no source has, or a range none is in | Written without asking the sources | Exit 4, nothing written |
| `add --version` with an unlisted version | Written | Written, with a warning that the version is unlisted |
| `add --version` with a version that needs a package the project declares lower, or one no source has | Written | Written, with a warning that restore may fail |
| `add --version` when no source answers or none has the package | Written without asking the sources | Exit 3, nothing written |
| `add --version` to several projects, where the sources of one do not have the version | Written to all of them, except when they share a central file | Adds it to the others, names each project it left in `warnings`, and exits 7 |
| `add --version` when a source is a folder and no other source has the version | Written | Written, with a warning that Guget cannot look in the folder |
| `add` to a project that has the package, itself or from an imported file | Exit 0 and no change | Exit 4, `App.csproj already references A` |
| `add` to several projects, where one has the package or shares another central version of it | Exit 0 when one has the package, exit 4 with nothing written for the central version | Adds it to the others, names each project it left in `warnings`, and exits 7 |
| `add` without `--restore` | No warning | `warnings` names the projects to restore, as for `remove` |
| `add` to a project with a `packages.config` and no `PackageReference` | Writes a `PackageReference` | Writes `packages.config` and the project file. See [packages.config projects](project-support.md#packagesconfig-projects) |
| `add` to a .NET Framework project that is not SDK-style and has no packages | Writes a `PackageReference` | Creates a `packages.config`, as Visual Studio does. `--kind PackageReference` writes a `PackageReference` |
| `restore` of a project with a `packages.config` and no `PackageReference` | Runs `dotnet restore`, which leaves its packages out, and reports `succeeded` | Exit 4, or a warning when other projects are restored |
| `add --kind Directory.Build.props` | No such flag | Adds the reference to that imported file |

## List and show

`updateTarget` in `list` is now the version `update PACKAGE` writes, and
`--outdated` lists the rows that have one. `show PACKAGE` prints the same rows
as before. For a script written against v1.12.0:

| Case | `list` in v1.12.0 | Now |
| --- | --- | --- |
| A range with an upper bound, or a float such as `1.*` | `updateTarget` is the newest version, even past the range | The newest version inside the range, or `null` |
| Another package in the project allows only older versions | The newest version | The newest version that package allows |
| Projects linked by `ProjectReference`, where one cannot take the newest version | The newest version for each project | The version they can share |
| A central version shared by projects with different sources | Each project's row has the newest version its own sources list, in `latestStable` too | The newest version the sources of all of them list |
| A package with one version per target framework | One `updateTarget` that has to suit every framework, or `null` | Each framework's row has its own |
| A project restored at a newer version than its file asks for | `null` | The version `update` writes to the file |
| A new version that needs a package, or a version of one, that no source has | The new version | The newest version that can be restored, or `null` |
| A version an MSBuild expression computes | The newest version. `requestedExpression` has the computed version | The newest usable version once the project is restored, `null` before. `requestedExpression` has the expression as written |
| A target framework Guget cannot read | The newest version | `null` |
| A source's vulnerability data cannot be read | `vulnerable` is `false` | `vulnerable` is `null` when no other source reports an advisory. `advisoryError` has the reason, and `--vulnerable` counts these packages in a warning. The exit code is 7, where it was 0 |
| A source fails | `source NAME unavailable: ...` and `metadata for A unavailable: ...` in `warnings` | One line for each reason, starting with `nuget:` and naming the packages. The row of each package the source was asked for has the reason in `metadataError`. The exit code is still 7, or 3 with no rows when every source fails |
| A project with a `packages.config` | A warning, `packages.config mutation is not supported`, and no rows for its packages | A row for each package, and no warning. `add`, `update`, and `remove` write `packages.config`, the project file, and the content files. If the project uses `PackageReference`, no rows, and a warning that Guget did not read the file. See [packages.config projects](project-support.md#packagesconfig-projects) |
| `--format table` | VERSION OWNER has absolute paths | Paths relative to the workspace. TSV and JSON still have absolute paths |

## JSON output

No key was removed or changed type, and new keys can appear on every
document. These NuGet values mean something different:

- `versionOwner` and `ownerPath` of a version set by a property name the file
  that defines the property, such as `Directory.Build.props`, because that is
  the file `update` edits. v1.12.0 named the project file. `referenceOwner`
  still names the file with the `PackageReference`.
- `editSupported` is `true` for those versions and for versions per target
  framework. v1.12.0 could not edit them.
- The implicit `NETStandard.Library` row of a `netstandard` project has
  `versionOwner`, `ownerPath`, and `referenceOwner` set to `null`. v1.12.0
  gave the SDK's props file. The row is still `implicit` and read-only.
- `vulnerable` and `advisories` follow the project's `NuGetAuditLevel`, as
  restore does. A project that sets it to `critical` reports a package with
  only high advisories as `vulnerable: false` with no `advisories`. v1.12.0
  reported every advisory whatever the level. `NuGetAudit` and
  `NuGetAuditSuppress` apply the same way. See
  [find outdated, vulnerable, and deprecated packages](cli.md#find-outdated-vulnerable-and-deprecated-packages).
- `list` has a row for each central version that
  [pins a transitive package](cli.md#nuget-transitive-pins). No project
  references that package.
- `updateTargetCompatibility` can also be `dropped`, for a version that
  [dropped its build for your .NET](settings.md#versions-without-a-build-for-your-net).
  v1.12.0 said `compatible`. You meet it with `--update-target stable`.
- `updateTarget` at the top of a document is `null` after a timeout, and after
  an `update` of a package no project has. v1.12.0 gave `compatible-stable`.

Entries in `advisories` gained `id`, `aliases`, `title`, `range`, `fixed`,
and `informational`. On NuGet rows only `id` is filled, from the GHSA ID in
the advisory's `url`.

An invalid `--version` now also prints a document, with `status` set to
`invalid`. The exit code is still 1. Many messages in `error` are worded
differently, so match the exit code or `status` instead.

Standard error has more notes than before, for example about linked projects
and packages left unchanged. Read the `warnings` and `notes` fields instead of
matching that text.

## Keys

- `Esc` no longer quits. It closes a view, stops a running command, or clears
  the status row. `q` and `Ctrl+C` quit.
- `Ctrl+U` updates every outdated package the list shows, after one question.
- `/` on All Projects asks for the projects before the version, so the version
  list fits all of them. In v1.12.0 the version came first. `Esc` goes back one
  step.
- `a` and `A` do nothing. Press `v` to pick a version past the update target.
- `T` draws the [package graph](tui.md#browse-dependencies-and-release-notes).
