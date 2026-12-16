---
name: guget
description: Use for inspecting and upgrading dependencies in a local workspace with guget. It covers NuGet PackageReference projects (C#, F#, VB) plus npm, pnpm, yarn, bun, LibMan, Go modules, Cargo, Python, and Maven/Gradle manifests. Use it to list, show, find outdated or vulnerable packages, explain why a package is installed, search registries, add, update, or remove packages, and update lockfiles. Prefer guget to editing manifests or project XML by hand, or to a package manager's add and remove commands such as dotnet add package, npm install, or cargo add. Excludes publishing packages, packages.config edits, and SDK, toolchain, or global tool upgrades.
license: GPL-3.0-only
---

# guget

Use headless commands for agent work. Bare `guget` or `guget DIR` starts the TUI.

Check the installed command once per task, then read the help for the commands you need:

```bash
command -v guget
guget version
guget help update
```

Help lists every flag a command accepts, the fields its templates can use, what the command does in each ecosystem, and its aliases. Older releases lack some commands and flags in this skill, such as `why`, `--ecosystem`, `--include-pinned`, and `--kind`. Check help before relying on one. A release whose `guget help add` has no `--kind` searches, adds, and removes NuGet packages only.

`--latest` writes the update target, as `update` with no version flag does; `--latest-stable` writes the latest stable version, as the TUI's `a` does. The 2.0 release candidates used `--latest` for the latest stable version. If `guget help update` describes `--latest` as the latest stable version, use `--latest` only for that and leave the flag out for the update target.

The commands are `list`, `show`, `why`, `search`, `add`, `update`, `remove`, `restore`, `sources`, `config`, `detect`, and `version`. Words from other package managers are aliases of them: `ls`, `outdated` (`list --outdated`), `audit` (`list --vulnerable`), `info`, `upgrade`, `uninstall`, `rm`, and `install` (`restore`, not add). Write the canonical names in commands you run; older releases lack the aliases.

NuGet projects need the .NET SDK only to restore: guget reads and edits project files and `project.assets.json` itself, and runs `dotnet` only for `restore`. For other ecosystems, guget reads manifests and lockfiles itself and asks registries over HTTP. It runs an ecosystem's package manager only to restore a project (`npm install`, `uv sync`, `libman restore`), which also updates its lockfile; dependency graphs come from lockfiles or guget's own resolution. `add`, `update`, and `remove` edit manifests only unless you pass `--restore`. Search, metadata flags, restore, and lockfile updates can need network access and source credentials; guget reads credentials where each package manager does. If guget is absent, report it. Install or replace it only when the user asks.

## Inspect, change, verify

1. Choose an explicit workspace root. `detect` lists its projects by ecosystem from local files only:

   ```bash
   guget detect --project <workspace> --format json
   guget list --project <workspace> --format json
   guget show <package> --project <workspace> --format json
   ```

   `list` and `show` cover every ecosystem the `ecosystems` setting turns on. `--ecosystem ID` keeps some of them; repeat it or give a comma list. The IDs are `nuget`, `npm`, `libman`, `go`, `cargo`, `pypi`, and `maven`. Each row has `ecosystem`, `project` (name), and `projectPath` (manifest or project file).

   - `requestedExpression` is the version as written.
   - `resolvedVersion` is the installed version: from the last restore for NuGet, from the lockfile or vendored files otherwise. It is `null` when unknown.
   - `versionOwner` is the file whose edit changes the version. `referenceOwner` is the file that declares the package. They differ under CPM and for shared entries such as npm catalogs, Maven properties, or `[workspace.dependencies]`.
   - For NuGet:
     - `locked: true` marks an exact pin such as `[1.2.3]`, not a lockfile.
   - `held: true`, in every ecosystem, marks a range narrowed on purpose, which guget treats as pinned by its range: npm `~1.2.3` or `18.x`, Cargo `~1.2.3`, Python `~=1.4` or an upper bound, NuGet `1.2.*`, `1.2.*-*`, or `[1.0,2.0)`. Older releases lack the field.
     - `global: true` marks a `GlobalPackageReference`, and `download: true` a read-only `PackageDownload`.
     - Inspect every relevant framework row.
   - For other ecosystems:
     - `kind` is the declaring section, such as `devDependencies` or `require`.
     - `role` tags dev, peer, build, indirect, and similar declarations.
     - `via` and `versionRef` name a shared entry.
     - `editSupported: false` with `editReason` marks a declaration guget cannot change, such as a `workspace:` link or a path dependency.

   A partial result (exit 7) can support inspecting declarations, but unresolved evaluation or ownership must block dependent edits.

   `--framework TFM` and `--direct` narrow NuGet rows; `--framework` leaves out other ecosystems' rows. `--include-transitive` adds installed but undeclared packages (`direct: false`) in every ecosystem: from restore output for NuGet, otherwise from the lockfile or guget's own resolution (Go's `go.mod` files, Maven's POMs, and an estimate for a Gradle project without `gradle.lockfile`, whose rows have `approximate: true`). A project whose graph cannot be read adds a warning and exits 7. Outside NuGet, transitive rows are assessed through the project's own registries (private names stay private), the filters such as `--vulnerable` apply to them, and each has `paths`: up to three chains such as `express 4.17.1 > qs 6.7.0`.

   To fix a vulnerable transitive package, preview `update` on it; it plans the fix instead of refusing:

   ```bash
   guget update <package> --project <workspace> --all --dry-run --format json
   ```

   The plan's `fixes` lists each way, best first: `lock-move` (in the lockfile alone), `bump-parent` (update the package requiring it, past its declared range if need be; `major: true` when it crosses a major version), and `override`. `chosen` marks the one `update` applies; `refused` says why the package manager cannot make one. A chosen `lock-move` is made only with `--restore`; without it nothing changes and `lockfilesBehind` names the command that makes it. Report the plan, especially a `major` or `override` fix, before applying it. Cargo, LibMan, Poetry, and pip have no override, Go, Maven, Gradle, and NuGet no lockfile move, and pnpm, bun, yarn 1, PDM, and pip no lockfile move of one package. NuGet's `update` takes declared packages only: suggest `guget add` at the fixed version, which overrides it. A package with no known vulnerability is left alone (exit 0, a warning); every fix refused exits 4.

   To learn why a package is installed, ask for the paths from each project's declared packages to it:

   ```bash
   guget why <package> --project <workspace> --format json
   ```

   Each row in `paths` is one path, root first, with `direct`, `path` (`name` and `version` per step), and `chain` as text. Paths come from the lockfile or guget's own resolution; `approximate: true` marks an estimated Gradle graph, which build scripts can change, so say so when reporting it. NuGet paths come from the `project.assets.json` restore writes; a project with several target frameworks names them in `targetFramework` when their paths differ. A NuGet project that was never restored has no graph: a warning says to restore it, and only a direct package gets a path. A project whose graph cannot be read is named in a warning and the command exits 7.

2. Find what needs updating. These `list` flags fetch registry metadata and fill `updateTarget`, `vulnerable`, `advisories`, `deprecated`, and related fields:

   ```bash
   guget list --project <workspace> --outdated --format json
   guget list --project <workspace> --vulnerable --deprecated --format json
   guget list --project <workspace> --metadata --format json
   ```

   - **Combining:** the filters combine as "any of". `--metadata` keeps every row.
   - **Missing metadata:** rows whose metadata is missing keep `null` fields and are dropped by filters. For other ecosystems, `metadataError` and `advisoryError` say why. A registry problem makes the command exit 7.
   - **Private packages:** a package found only in a private registry gets an `advisoryError` such as `not checked: found only in …`. That gap is deliberate and does not make the result partial.
   - **Informational advisories:** an advisory with `informational` set (such as RustSec `unmaintained` or `unsound`) is a warning, not a vulnerability; it does not set `vulnerable`. Mention it, but do not call the package vulnerable.
   - **NuGet audit settings:** NuGet vulnerabilities follow each project's `NuGetAudit`, `NuGetAuditLevel`, and `NuGetAuditSuppress`, from `<auditSources>` when configured. A source whose vulnerability data cannot be read makes the command exit 7.
   - **`--interactive`** on `list`, `show`, `search`, `add`, and `update` lets NuGet credential providers prompt (up to five minutes). Use it only when authorized and attached to a terminal.
   - **`lockfileBehind: true`:** the lockfile installs an older version than the manifest asks for. `vulnerable`, `advisories`, and `updateTarget` then describe the requested version. Report that the lockfile needs updating.

   The update target follows the `update-target` setting (`guget config get update-target`) unless you pass `--update-target`:

   | Value | NuGet target | Other ecosystems |
   |---|---|---|
   | `compatible-stable` (default) | Newest stable version every target framework of the affected projects can use. | Newest stable version the project's platform can use (`engines.node`, `rust-version`, `requires-python`, the `go` line, the Java release), past the declared range and across majors; the range keeps its style (`^4.18.0` becomes `^5.3.0`). A pip constraints file still limits it; Go stays on the module's major. |
   | `compatible` | Same, prereleases included. | Same, prereleases included. |
   | `stable` | Newest stable version whatever its frameworks; what `dotnet package update` writes and `dotnet list package --outdated` reports. | The latest version, whatever the project's platform can use. |

   - **NuGet prereleases:** a reference on a prerelease (its requested version or range lower bound is a prerelease) is offered newer prereleases until a stable version newer than it is listed, then the newest stable. Under `compatible` it keeps getting the newest version, prereleases included.
   - **Other ecosystems:** each ecosystem's own rules decide which versions are prereleases.
   - **Never lower:** unlisted versions never count, and an update never lowers a version.
   - **Reproducibility:** pass `--update-target` explicitly when the result must be reproducible.

   To pick a version yourself, use the user's exact version, or inspect sources and published versions:

   ```bash
   guget sources --project <workspace> --format json
   guget search <package> --project <workspace> --ecosystem <id> --format json --timeout 30s
   guget show <package> --project <workspace> --versions --format json
   ```

   - **Match exactly:** the package name, ecosystem, source, and version. Search is not a complete version or compatibility report.
   - **`sources`** lists NuGet sources and every other ecosystem's registries, with `public`, `authenticated`, and `configuredIn`. It never shows credentials.
   - **`search` scope:** without `--ecosystem`, it searches NuGet when the workspace has .NET projects, else the one other ecosystem present. Several other ecosystems and no .NET projects exit 4 until `--ecosystem` names one. PyPI has no search service, so the query is looked up as an exact name. Go searches pkg.go.dev, except that a private module path is looked up exactly through the configured proxies. `--prerelease` includes NuGet prereleases (on by default under `compatible`); NuGet results carry `downloads` and `verified`, `null` when the source reports nothing.
   - **`--source`** names a NuGet source (repeatable), a LibMan provider (`cdnjs`, `jsdelivr`, or `unpkg`), or a Cargo registry (`crates-io` or one from `.cargo/config.toml`). Other ecosystems pick registries from their configuration, and `--source` with them exits 1. An unknown name exits 1.
   - **`show --versions`** adds a `versions` array for a declared package, newest first per ecosystem, with `published`, `prerelease`, `source`, and `deprecated` (a deprecation, yank, or retraction). For a package not declared yet, use `search`.
   - **Restore-only:** NuGet local and UNC sources supply no search or version metadata, so `--outdated` and `update` without `--version` cannot assess packages only they hold.

3. Preview with explicit project scope:

   ```bash
   guget update <package> --version <version> --project <workspace> --file <project-or-manifest> --dry-run --format json
   guget update <package> --project <workspace> --all --dry-run --format json
   guget update --project <workspace> --all --dry-run --format json
   guget add <package> --version <version> --project <workspace> --file <project-or-manifest> --dry-run --format json
   guget add <package> --version <version> --kind <section> --source <name> --project <workspace> --file <manifest> --dry-run --format json
   guget remove <package> --project <workspace> --file <project-or-manifest> --dry-run --format json
   ```

   **Scope**
   - `--file` is repeatable and names discovered project files or manifests, relative to `--project`.
   - `update` and `remove` accept `--all` instead, which covers every project that references the package. Give exactly one of `--file` or `--all`. `add` requires `--file`, and one add writes to one ecosystem.
   - When more than one ecosystem declares the package, `update` and `remove` exit 4. Choose one with `--ecosystem`.

   **Add**
   - Without `--version`, `add` writes the update target of a new reference: the newest stable version every target's frameworks or other platform can use, as `update` picks it. When nothing fits, it exits 4 naming each target's limit. A Go module without a tagged release gets its newest commit's pseudo-version. `--latest-stable` writes the latest stable version whatever the platform. Prefer the user's exact version when they gave one. guget checks the version against the registries the manifest uses: an invalid version exits 1, one the registries do not publish exits 4 naming the newest, and no registry answering exits 3. A deprecated, yanked, or retracted version is added with a warning. A package already declared in that section exits 4.
   - Other ecosystems get the declaration their package manager would write: npm's save prefix (`^1.2.3`), a bare Cargo version, a Go `require` line, the project's existing style for Python, and a Gradle version catalog entry together with the build script line.
   - `--kind` chooses the section in the ecosystem's words, such as `devDependencies`, `dev-dependencies`, a Python dependency group or `optional:<extra>`, or `testImplementation`. Without it, the package goes to regular dependencies. Guget creates a Python group or extra that does not exist yet. Any other section the manifest cannot take exits 1 and lists the valid ones.
   - `--source` applies to LibMan and Cargo only (see above); guget writes a LibMan `provider` or a Cargo `registry = "name"` when it differs from the default.

   **Remove in other ecosystems**
   - It deletes the declaration. A shared catalog entry, version property, or workspace dependency that other declarations use stays.
   - A `--file` manifest that does not declare the package is left alone.
   - It exits 4 when removal needs more than the target's own files: a Go module that code still imports, a Maven parent POM or BOM import, or a vendored client library.
   - When two declarations share one file, a warning says to run the command again for the second.
   - LibMan remove also deletes the library's files and the folders it empties, as `libman uninstall` does; each deleted file is a `delete file` row in `changes`.

   **Version flags**
   - `update` takes at most one of `--version`, `--latest` (the update target, like `u` and like no flag), `--latest-stable` (the latest stable version, like `a`, even when the frameworks cannot use it), or `--latest-compatible` (`--update-target compatible-stable`). With none, it writes the update target, like `u`.
   - `--update-target` works alone or with `--latest`.
   - Each declaration gets its own target, so `--all` can leave projects on different versions; NuGet projects linked by `ProjectReference` share the newest version all of them can use (the `notes` field says so). With `--file`, only the named projects move, and a warning names linked projects left lower, which restore can refuse (NU1605) until they move; tell the user, and use `--all` when they want the group moved. A declaration with nothing newer shows the operation `unchanged`.
   - `update` without a package updates every outdated direct package of the `--file` targets or `--all`, one package at a time, and skips exact pins unless `--include-pinned`; a pinned range moves only inside itself and is skipped and counted when nothing newer is inside it. A package that fails is named in a warning and the rest go on (exit 7). With `--restore`, one restore runs at the end and makes the moves inside declared ranges: after `--all`, of every project of the edited ecosystems; after `--file`, of those targets and the projects their edits affect. Without it, one warning counts the lockfiles left behind and another names the in-range updates that did not change; `lockfilesBehind` merges every project's entries. Preview it with `--dry-run` and confirm the user wants every package moved.
   - In a NuGet or npm project, or a Python one with a uv, Poetry, or PDM lockfile, `update --all` leaves out a version the project's other packages rule out, and warns with the package and its range. In such a Python project, updating one package that needs another moved first exits 4 and names it: update that one first, or use `--all`.

   **Exact pins** (NuGet `[1.2.3]`, Cargo `=1.2.3`, Python `===1.2.3`, Maven `[1.2.3]`, Gradle `strictly` or `1.2.3!!`). An exact version a tool writes by default, npm `1.2.3` or Python `==1.2.3`, is not a pin: it moves with every update and stays exact.
   - `update --all` skips them in every ecosystem (operation `skip (pinned)`, counted in `skipped`).
   - `update --file` refuses a pin with exit 4, in every ecosystem.
   - Pass `--include-pinned` only when the user asked to move pins; the pin's form stays.

   **Pinned ranges** (`held: true`; the full list is in `guget help update`). Someone narrowed the range on purpose, so treat it as a pin.
   - Without a version flag, `update` moves it only inside the range and keeps its form (`~5.4.2` to `~5.4.5`), or moves only the lockfile when the range already allows the version, which takes `--restore`.
   - A version past the range (`--latest-stable`, `--version`, or nothing newer inside) is skipped by `--all` (`skip (pinned)`) and refused with exit 4 for `--file`. `--include-pinned` rewrites the range in its own form (`~5.4.2` to `~7.0.2`). Use it only when the user asked to go past the range.
   - A range with an explicit upper bound, such as `>=3.0.0 <3.3.0` or `[1.0,2.0)`, cannot move past itself: report the refusal and that the range must be edited by hand.

   **Updates in other ecosystems**
   - A range keeps its style: `^1.2.3` becomes `^2.0.0`.
   - A version from a shared entry is changed in that entry.
   - A declaration guget cannot edit is left out with a warning; when none can be edited, the command exits 4.

   **Check the plan.** Inspect every path in `changes`.
   - A version in a shared file such as `Directory.Packages.props`, an imported props file, a catalog, or a parent POM applies to every project that takes it from there, selected or not. That includes projects outside the workspace. Refuse an unexplained expansion of ownership or scope.
   - When the NuGet projects that share a file use different NuGet sources, guget writes only a version every one of their sources lists. `--version` and `add` exit 4 naming the projects that lack it, or 3 when a source failed and the version cannot be checked.

   **Central package management (CPM)**
   - `add` writes a versionless reference and a new `PackageVersion` in the project's central file.
   - If a central version exists, request that version and only the reference is added.
   - A different version exits 4, and the message suggests `guget update <package> --version <version> --all --project <central file's directory>`, then repeating the add. If no project references the package yet, `update` has nothing to change, so edit the central `PackageVersion` instead. Run that only when the user wants the shared version changed for every consumer, and preview it first.
   - `remove` keeps the central `PackageVersion`, and exits 4 for a reference inherited from an imported file or for a `GlobalPackageReference`.

4. When the user requested the change and the preview matches, rerun with identical scope and version flags and remove `--dry-run`. A request for a plan only stops at the preview.
   - Apply rescans, replans, and commits without showing a second preview.
   - If you notice edits made since the preview, run another dry run and inspect it before applying. The CLI cannot bind apply to the exact plan you previewed.

   Add `--restore` when restoring is part of the requested work.
   - **NuGet:**
     - It also restores every workspace project the edit affects: projects that read a changed file, and projects that reference those through `ProjectReference`. guget prints each added project and why on stderr.
     - A project whose `packages.lock.json` is in locked mode is restored with `--force-evaluate`, which regenerates the lockfile. Report regenerated lockfiles as changed.
     - On a change, `--interactive` requires `--restore`. Use interactive authentication only when authorized and attached to a terminal.
   - **Other ecosystems:**
     - Without `--restore`, `add`, `update`, and `remove` edit manifests only and run no package manager. The lockfile of each edited project stays behind, and a warning names it and the `guget restore` command that brings it up to date.
     - Read `lockfilesBehind` in the JSON document: one entry per project left behind, with `ecosystem`, `project`, `projectPath`, `lockfile` (empty for a project without one, such as LibMan), `edited` (the command edited its manifests), `pendingMoves`, and `restore` (the command that brings the lockfile up to date). It is always present, and `[]` when nothing is behind. With `--restore` it lists only the projects whose restore failed after an `update` without a package. A .NET project appears when it has a `packages.lock.json`.
     - An `update` inside the declared range of a Cargo, uv, Poetry, PDM, or npm project whose lockfile records the package is the package manager's one-package move (`cargo update --precise`, `uv lock --upgrade-package`, `poetry update`, `pdm update`, `npm update`). It changes only the lockfile and leaves the manifest unchanged; the plan row's operation is `update lockfile`. Without `--restore` it writes nothing, prints `no files changed: the update moves only lockfiles, which takes --restore`, has `status` `unchanged`, and exits 0. Each such move is in `pendingMoves`, with the `command` that makes it. A later `guget restore` does not make the move, because the CLI keeps no state: rerun the update with `--restore`. For Poetry, PDM, and npm, which take no version, `update --version` asks the registry first whether the tool would choose that version.
     - Pass `--restore` to update lockfiles and install: guget edits, then restores each touched project once, as `guget restore` does, and makes the waiting moves as part of it. The changed lockfiles are listed in `changed`. A failed restore exits 6. A warning `NAME stays at VERSION in LOCKFILE` means another requirement rules out the version a waiting move asked for; the other changes are in the lockfile. Report that package as not updated. `update PACKAGE` then exits 6, and `update` without a package exits 0. For npm-family and Python projects that install runs the packages' install scripts and builds; ask before adding `--restore` there unless the user asked to install or to update the lockfile. For LibMan, which has no lockfile, `--restore` runs `libman restore`, which puts the library files on disk.
     - Without `--restore`, report that the lockfiles in `lockfilesBehind` are behind and the packages are not installed (no `node_modules` or environment update), and report every move in `pendingMoves` as not made, with its `command`.

5. Inspect package state again after applying. Confirm the requested version took effect in each selected framework or manifest, and identify effects through shared owners. Report changed files and restore or lockfile results separately. A successful dry run proves nothing changed. A restore or output failure can follow a successful file edit; inspect state before retrying.

   ```bash
   guget show <package> --project <workspace> --format json
   guget restore --project <workspace> --file <project-or-manifest>
   # Use --all instead of --file only when the request covers the workspace.
   ```

   - **What `restore` does:** it makes each project ready to build with its own package manager. For a .NET project, `dotnet restore`. For npm, pnpm, Yarn, and Bun, the tool's `install`, once at a workspace root, which fills `node_modules`, updates the lockfile when needed, and runs install scripts. For uv, Poetry, and PDM, `uv sync`, `poetry lock` then `poetry install`, or `pdm install`, which build packages as needed. For Cargo and Go, the lockfile update then `cargo fetch` or `go mod download`, which run no code. A requirements-only Python project gets its lockfile update, and a Gradle build its lockfile and dependency verification metadata update when it keeps them; Maven runs nothing. For a `libman.json`, `libman restore`. `guget restore --help` lists the commands. `--all` restores every project; `--ecosystem` keeps only the named ecosystems. Because npm-family and Python restores run project code, run them only when the user asked to install or restore.
   - **Exit 4:** LibMan libraries copied without a `libman.json`, a project whose package manager guget has no restore for (Deno, requirements files with no lockfile), or nothing to restore at all.
   - **NuGet lockfiles:** `restore` alone never adds `--force-evaluate`, so a locked lockfile made stale by an outside edit fails with NU1004.
   - **Exit 6:** a failed project does not stop the others; the command exits 6.

## Output and failures

Pass `--format json` for agent work.

- **Other formats:**
  - `table`, `tsv`, and `jsonl` (one row per line, no document);
  - Go templates such as `--format '{{.package}}'`. Fields are the JSON keys of one row, and a `table ` prefix adds a header.
- **Default:** without `--format`, a terminal gets `table` and redirected output gets `tsv`. `--no-headers` drops header rows.
- **`--output FILE`:** writes the result atomically. It refuses workspace inputs such as projects, manifests, props, NuGet.Config, solution files, `global.json`, and lockfiles.
- **Templates:** guget checks templates before any work and exits 1 for unknown fields.

Every JSON document has `schemaVersion`, `command`, `status`, `error`, and `warnings`.

- **Where rows sit:**
  - `packages` for `list` and `show`, plus `versions` for `show --versions`;
  - `paths` for `why`;
  - `projects` for `detect` and `restore`;
  - `sources` for `sources`;
  - `results` for `search`;
  - `changes` for `add`, `update`, and `remove`;
  - `settings` for `config show`.
- **Change documents** also have `dryRun`, `updateTarget`, `skipped`, `changed`, `restore`, `rolledBack`, `conflicting`, `unrecovered`, and `lockfilesBehind`.
- **`status`** is one of `ok`, `partial`, `dry-run`, `changed`, `unchanged`, `refused`, `invalid`, `failed`, `timed-out`, or `interrupted`.
- **Failures:** with `--format json`, a failure after parsing still writes the document with `error` set. Usage errors print only to stderr.

Treat output files as results to verify, not as evidence that an edit succeeded.

| Exit | Meaning and action |
|---|---|
| 0 | Success, including no change needed, an empty search, an unreferenced `show`, or an update inside the declared range without `--restore`, which changes nothing. Verify the change took effect. |
| 1 | Usage or invalid input: unknown flag, conflicting flags, invalid version or template, unknown `--source` or `--kind`, `--source` for an ecosystem without sources to choose, or a `--file` that is not a discovered project. Correct the invocation. |
| 2 | Workspace failure: bad `--project`, no projects, or a project file guget cannot read. Resolve the workspace. |
| 3 | Source, authentication, or metadata failure, including no source or registry supplying the package. Preserve useful prior artifacts. |
| 4 | Edit refused. NuGet causes: ownership, an exact pin, a shared file's sources, or version-selection policy. Other causes: a version past a pinned range without `--include-pinned`, a package several ecosystems declare, a declaration guget cannot edit or remove, an add of an unpublished version or an already declared package, a search that needs `--ecosystem`, a command for NuGet with NuGet turned off, or nothing to restore. Report the refusal. |
| 5 | Write or rollback failure, or an unusable `--output`. Inspect changed paths and recovery state. |
| 6 | Restore failed. Files may already have changed. |
| 7 | Partial result. Preserve data and report warnings; judge whether it supports the next action. |
| 124 | A time limit expired: `--timeout`, or the 30-second default for `search` and for metadata fetching in `list`, `add`, and `update`. Retry with a longer `--timeout` if appropriate. |
| 130 | Interrupted. Inspect results before retrying a change. |

Respect refusals. guget refuses:
- a NuGet version not written in any file it can edit (a property function, a version built from parts like `$(Major).0.0`, a property no file defines, or a property such as `$(TargetFramework)` that also decides the build), exact pins without `--include-pinned`, direct edits of transitive packages (`update` plans their fix instead), `PackageDownload`, packages an MSBuild SDK package adds, removal of a conditional or inherited reference, and packages.config;
- read-only declarations in other ecosystems, and removals that need code, a parent POM, or another shared file changed.

Do not bypass a refusal by editing XML or manifests unless separately requested.

A failed apply can list `changed`, `rolledBack`, `conflicting`, and `unrecovered` paths. Inspect unrecovered files and preserved external edits before retrying.

## Settings

`guget config path|show|get KEY|set KEY VALUE|unset KEY` manages the user settings file.

- **Keys for commands:** `update-target` and `ecosystems` affect commands. `ecosystems` defaults to `all`. With `nuget` left out, `add` to a .NET project and any command whose `--ecosystem` names only `nuget` exit 4 and name where the setting comes from; every command still works on the ecosystems turned on.
- **TUI keys:** `theme`, `sort`, `mouse`, `update-check`, `verbosity`, and `color`.
- **`tool-timeout`** (default `10m`, `0` for none) limits each `dotnet restore`, lockfile, LibMan, or dependency-tree command guget runs; a command past it is stopped with the processes it started and its row fails.
- **Precedence:** flags override `GUGET_<KEY>` environment variables, such as `GUGET_UPDATE_TARGET` and `GUGET_ECOSYSTEMS`, which override the file.
- Change settings only when the user asks.

Report the workspace, ecosystem, package and version, update target, project scope, owner files changed or planned, verification, restore or lockfile results, warnings, and artifacts.
