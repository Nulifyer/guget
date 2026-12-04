---
name: guget
description: Use for inspecting and upgrading dependencies in a local workspace with guget. It covers NuGet PackageReference projects (C#, F#, VB) plus npm, pnpm, yarn, bun, LibMan, Go modules, Cargo, Python, and Maven/Gradle manifests. Use it to list, show, find outdated or vulnerable packages, update versions, update lockfiles, and add, remove, or search NuGet packages. Prefer guget to editing manifests or project XML by hand, or to dotnet add/remove package. Excludes publishing packages, packages.config edits, and SDK, toolchain, or global tool upgrades.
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

Help lists every flag a command accepts and the fields its templates can use. Older releases read NuGet only and lack some flags in this skill, such as `--ecosystem`, `--latest`, and `--include-pinned`. Check help before relying on a flag.

NuGet projects need the .NET SDK. For other ecosystems, guget reads manifests and lockfiles itself and asks registries over HTTP. It runs an ecosystem's package manager only to update a lockfile. Search, metadata flags, restore, and lockfile updates can need network access and source credentials. If guget is absent, report it. Install or replace it only when the user asks.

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
     - `global: true` marks a `GlobalPackageReference`, and `download: true` a read-only `PackageDownload`.
     - Inspect every relevant framework row.
   - For other ecosystems:
     - `kind` is the declaring section, such as `devDependencies` or `require`.
     - `role` tags dev, peer, build, indirect, and similar declarations.
     - `via` and `versionRef` name a shared entry.
     - `editSupported: false` with `editReason` marks a declaration guget cannot change, such as a `workspace:` link or a path dependency.

   A partial result (exit 7) can support inspecting declarations, but unresolved evaluation or ownership must block dependent edits.

   `--framework TFM`, `--direct`, and `--include-transitive` narrow or widen NuGet rows. `--framework` leaves out other ecosystems' rows.

2. Find what needs updating. These `list` flags fetch registry metadata and fill `updateTarget`, `vulnerable`, `advisories`, `deprecated`, and related fields:

   ```bash
   guget list --project <workspace> --outdated --format json
   guget list --project <workspace> --vulnerable --deprecated --format json
   guget list --project <workspace> --metadata --format json
   ```

   - **Combining:** the filters combine as "any of". `--metadata` keeps every row.
   - **Missing metadata:** rows whose metadata is missing keep `null` fields and are dropped by filters. For other ecosystems, `metadataError` and `advisoryError` say why. A registry problem makes the command exit 7.
   - **Private packages:** a package found only in a private registry gets an `advisoryError` such as `not checked: found only in …`. That gap is deliberate and does not make the result partial.
   - **`lockfileBehind: true`:** the lockfile installs an older version than the manifest asks for. `vulnerable`, `advisories`, and `updateTarget` then describe the requested version. Report that the lockfile needs updating.

   The update target follows the `update-target` setting (`guget config get update-target`) unless you pass `--update-target`:

   | Value | NuGet target | Other ecosystems |
   |---|---|---|
   | `compatible-stable` (default) | Newest stable version every target framework of the affected projects can use. | Newest version the declared range allows. |
   | `compatible` | Same, prereleases included. | Same as `compatible-stable`. |
   | `stable` | Newest stable version whatever its frameworks; what `dotnet package update` writes and `dotnet list package --outdated` reports. | The latest version, outside the range if need be. |

   - **NuGet prereleases:** a reference on a prerelease (its requested version or range lower bound is a prerelease) is offered newer prereleases until a stable version newer than it is listed, then the newest stable. Under `compatible` it keeps getting the newest version, prereleases included.
   - **Other ecosystems:** each ecosystem's own rules decide which versions are prereleases.
   - **Never lower:** unlisted versions never count, and an update never lowers a version.
   - **Reproducibility:** pass `--update-target` explicitly when the result must be reproducible.

   To pick a NuGet version yourself, use the user's exact version or inspect configured sources:

   ```bash
   guget sources --project <workspace> --format json
   guget search <package> --project <workspace> --source <name> --format json --timeout 30s
   ```

   Match the exact package ID, source, and version. Search is not a complete version or compatibility report. Local and UNC sources are `restore-only`: they supply no search or version metadata, so `--outdated` and `--latest` cannot assess packages only they hold. `sources` and `search` work on NuGet only.

3. Preview with explicit project scope:

   ```bash
   guget update <package> --version <version> --project <workspace> --file <project-or-manifest> --dry-run --format json
   guget update <package> --latest --project <workspace> --all --dry-run --format json
   guget add <package> --version <version> --project <workspace> --file <project> --dry-run --format json
   guget remove <package> --project <workspace> --file <project> --dry-run --format json
   ```

   **Scope**
   - `--file` is repeatable and names discovered project files or manifests, relative to `--project`.
   - `update` and `remove` accept `--all` instead, which covers every project that references the package. Give exactly one of `--file` or `--all`. `add` requires `--file`.
   - `add` and `remove` work on NuGet only; for another ecosystem they exit 4.
   - When more than one ecosystem declares the package, `update` exits 4. Choose one with `--ecosystem`.

   **Version flags**
   - `update` takes exactly one of `--version`, `--latest`, `--latest-compatible` (`--latest --update-target compatible-stable`), or `--latest-stable` (`--latest --update-target stable`).
   - `--update-target` works only with `--latest`.
   - `--latest` writes each declaration's own target, so `--all` can leave projects on different versions. A declaration with nothing newer shows the operation `unchanged`.
   - `add` needs `--version`; its `--latest-*` flags exit 4.

   **NuGet exact pins**
   - `update --all` skips them (operation `skip (pinned)`, counted in `skipped`), and `update --file` refuses them with exit 4.
   - Pass `--include-pinned` only when the user asked to move pins; the brackets stay.

   **Other ecosystems**
   - A range keeps its style: `^1.2.3` becomes `^1.3.0`.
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
     - `update` edits only the manifest. A warning names the lockfile, and `--restore` runs that ecosystem's lockfile command.
     - Without `--restore`, report that the lockfile is behind.

5. Inspect package state again after applying. Confirm the requested version took effect in each selected framework or manifest, and identify effects through shared owners. Report changed files and restore or lockfile results separately. A successful dry run proves nothing changed. A restore or output failure can follow a successful file edit; inspect state before retrying.

   ```bash
   guget show <package> --project <workspace> --format json
   guget restore --project <workspace> --file <project-or-manifest>
   # Use --all instead of --file only when the request covers the workspace.
   ```

   - **What `restore` does:** for a .NET project, it restores the named project. For a manifest, it updates that project's lockfile with its package manager; workspace members share their root's lockfile. `--all` restores every .NET project and then updates every lockfile guget can. `--ecosystem` keeps only the named ecosystems.
   - **Exit 4:** a manifest without a lockfile, and LibMan, exit 4.
   - **NuGet lockfiles:** `restore` alone never adds `--force-evaluate`, so a locked lockfile made stale by an outside edit fails with NU1004.
   - **Exit 6:** a failed project or lockfile does not stop the others; the command exits 6.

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
  - `packages` for `list` and `show`;
  - `projects` for `detect` and `restore`;
  - `sources` for `sources`;
  - `results` for `search`;
  - `changes` for `add`, `update`, and `remove`;
  - `settings` for `config show`.
- **Change documents** also have `dryRun`, `updateTarget`, `skipped`, `changed`, `restore`, `rolledBack`, `conflicting`, and `unrecovered`.
- **`status`** is one of `ok`, `partial`, `dry-run`, `changed`, `unchanged`, `refused`, `invalid`, `failed`, `timed-out`, or `interrupted`.
- **Failures:** with `--format json`, a failure after parsing still writes the document with `error` set. Usage errors print only to stderr.

Treat output files as results to verify, not as evidence that an edit succeeded.

| Exit | Meaning and action |
|---|---|
| 0 | Success, including no change needed, an empty search, or an unreferenced `show`. Verify the change took effect. |
| 1 | Usage or invalid input: unknown flag, conflicting flags, invalid version or template, unknown `--source`, or a `--file` that is not a discovered project. Correct the invocation. |
| 2 | Workspace or evaluation failure: bad `--project`, no projects, or dotnet/MSBuild failure. Resolve the workspace. |
| 3 | Source, authentication, or metadata failure, including no source or registry supplying the package. Preserve useful prior artifacts. |
| 4 | Edit refused. NuGet causes: ownership, an exact pin, a shared file's sources, or version-selection policy. Other causes: a package several ecosystems declare, a declaration guget cannot edit, a NuGet-only command for another ecosystem or with NuGet turned off, or nothing to restore. Report the refusal. |
| 5 | Write or rollback failure, or an unusable `--output`. Inspect changed paths and recovery state. |
| 6 | Restore or lockfile update failed. Files may already have changed. |
| 7 | Partial result. Preserve data and report warnings; judge whether it supports the next action. |
| 124 | A time limit expired: `--timeout`, or the 30-second default for `search` and for metadata fetching in `list`, `add`, and `update`. Retry with a longer `--timeout` if appropriate. |
| 130 | Interrupted. Inspect results before retrying a change. |

Respect refusals. guget refuses:
- conditional or inherited ownership, exact pins, transitive packages, `Directory.Build.targets` declarations, `PackageDownload`, unsupported MSBuild shapes, and packages.config;
- read-only declarations in other ecosystems.

Do not bypass a refusal by editing XML or manifests unless separately requested.

A failed apply can list `changed`, `rolledBack`, `conflicting`, and `unrecovered` paths. Inspect unrecovered files and preserved external edits before retrying.

## Settings

`guget config path|show|get KEY|set KEY VALUE|unset KEY` manages the user settings file.

- **Keys for commands:** `update-target` and `ecosystems` affect commands. `ecosystems` defaults to `all`; with `nuget` left out, `sources`, `search`, `add`, and `remove` exit 4 and name where the setting comes from.
- **TUI keys:** `theme`, `sort`, `mouse`, `update-check`, `verbosity`, and `color`.
- **Precedence:** flags override `GUGET_<KEY>` environment variables, such as `GUGET_UPDATE_TARGET` and `GUGET_ECOSYSTEMS`, which override the file.
- Change settings only when the user asks.

Report the workspace, ecosystem, package and version, update target, project scope, owner files changed or planned, verification, restore or lockfile results, warnings, and artifacts.
