---
name: guget
description: "Use to inspect, add, update, or remove package dependencies in a local workspace with guget: NuGet PackageReference, npm, pnpm, yarn, bun, LibMan, Go, Cargo, Python, Maven, or Gradle. Prefer it to editing manifests by hand or running a package manager's own commands. Edits packages.config projects too. Do not use for publishing packages, or SDK, toolchain, or global tool upgrades."
license: GPL-3.0-only
---

# guget

Reads/edits manifests, project files, lockfiles itself; asks registries over HTTP. Runs package manager (`dotnet restore`, `npm install`, `uv sync`, ...) only to restore. Bare `guget` = interactive TUI; agents use subcommands.

`command -v guget` once. Missing: report; install only when asked. Anything beyond below: `guget help <command>` (flags, JSON fields, per-ecosystem behavior, exit codes). Help disagrees with skill: help wins for installed version.

## Common tasks

Always `--project <workspace>` and `--format json`.

```bash
guget list --project W --format json                  # declared packages, every ecosystem
guget list --project W --outdated --format json       # updateTarget filled
guget audit --project W --format json                 # vulnerable, transitive included
guget show PKG --project W --versions --format json   # published versions
guget why PKG --project W --format json               # paths to a transitive package
guget graph [PKG] --project W --format json          # nodes + requires; which projects share a package
guget add PKG --project W/app --dry-run --format json
guget update PKG --project W --dry-run --format json
guget update --project W --dry-run --format json      # every outdated package, Go // indirect too
guget remove PKG --project W --dry-run --format json
guget restore --project W
```

- Default scope: every project under `--project`. `--file F` (repeatable) narrows; F = project name from `list`, folder, or manifest path relative to `--project`. Name in several folders: exit 1 with paths.
- `add`: project in `--project` itself, else only one below; several, or root manifest over projects of other ecosystems = exit 4 + `couldTake`; then `--ecosystem` or `--file`. `search` over several ecosystems: exit 4 + `couldSearch`; then `--ecosystem`.
- `remove` from several projects: exit 4 + `removesFrom`; `--all` = yes to all, `--file` = choose. Asked for one project only: `--file`.
- `update`/`remove --kind SECTION`: that section only. `remove` of a package in several sections of one project: exit 4 + `removesFromSections`.
- No version flag: `add`/`update` write update target, newest stable version project's frameworks or platform can use. User gave exact version: `--version`.
- `--ecosystem ID` (`nuget`, `npm`, `libman`, `go`, `cargo`, `pypi`, `maven`) narrows. Package declared in several ecosystems: required for `update`/`remove`.
- Vulnerable transitive package: `update PKG --dry-run` plans fix (`fixes` best first, `chosen` = applied). Report `major` or `override` fix before applying. `--version V` = exactly V (lockfile move, else override) or exit 4.

## Change safely

1. Preview `--dry-run`. Read every path in `changes`. Shared file (`Directory.Packages.props`, npm catalog, parent POM, `[workspace.dependencies]`) changes every project using it (no question; `changes` rows with `projectPath` name them): say so; stop on scope user did not ask for.
2. Apply only when user asked for change: same scope and flags, no `--dry-run`. Files changed since preview: preview again.
3. Verify with `list`/`show`. Report changed files, restore results, warnings separately.

Judgment calls:

- **Restore.** Edits write existing lockfiles too (package-lock, pnpm, bun.lock, yarn.lock, deno.lock, Cargo.lock, go.sum, uv/poetry/pdm/pip-compile, gradle.lockfile, packages.lock.json): `update lockfile` rows, not in `lockfilesBehind`. Never creates one. Can't match tool → stderr "X is left to restore: why"; without `--restore` it stays behind (`lockfilesBehind` names each + fixing command). In-range update in a left lockfile changes nothing without `--restore`: exits 0. `--version` writes the declaration too; exit 4 when the declaration already says it. That move is the asked update/fix: pass `--restore` for Cargo, Go (restore runs no package code). npm-family, Python: restore runs install scripts and builds; only when user asked to install or update lockfiles, else report move not made.
- **Must move together.** `update PKG` exits 4 when new version needs other declared packages newer (vitest + `@vitest/*`), or when other packages take version from same property/catalog version; JSON `alsoUpdates` lists each `from`/`to`/`pinned` (`projectPath`: project not asked for), in dry run too. Never prompts under `--format json` or without terminal. Tell user the set; asked for the update and set is related: rerun with `--include-needed` (`pinned: true` also needs `--include-pinned`, see Pins).
- **Pins.** Exact pins (`[1.2.3]`, `=1.2.3`, `===1.2.3`) and narrowed ranges (`held: true`, e.g. `~1.2.3`; any npm `peerDependencies` range) set on purpose. `update` skips. `update PKG`: exit 4 + `alsoUpdates` rows for PKG itself (`pinned: true`), nothing written; dry run exits 0 + same rows + note. `--include-pinned` (moves every pin + held range in scope past itself, `update` and `update PKG` alike) only when user asked to move them; else `--file` the other projects.
- **Linked .NET projects.** `--file` moves only named projects; warning names `ProjectReference`-linked projects left lower, restore can refuse (NU1605). Tell user, suggest leaving out `--file`.
- **Refusals.** Exit 4 = guget declined unsafe edit. Report; no hand-editing around it unless user asks.
- **packages.config.** Listed (`kind: packages.config`). `add`, `update`, `remove` write it + project `Reference`s, `Import`s, content files + items, config transforms, existing binding redirects. Warnings, exit 0: "install.ps1 not run", "analyzers not added", "FILE changed, kept", "binding redirects not checked": tell user. Not written whole → exit 4 with reason; bare `update` skips that package. First package of old-style .NET Framework project → new packages.config; `--kind PackageReference` for the other. `restore` exits 4; warning "restore with nuget.exe or Visual Studio": packages missing on disk, tell user. Project uses PackageReference → file not read, warning only.
- **Partial.** Exit 7 = some sources/files failed, warnings say which; rest usable. `update` leaves package with failed source unchanged.
- **Credentials, settings.** `--interactive` lets credential providers prompt: only when user authorized and terminal attached. Change `guget config` only when asked.

## Exit codes

0 ok, incl. nothing to change · 1 bad invocation, fix command · 2 workspace: bad `--project`, no projects, unreadable project file · 3 source/registry failed or none has package · 4 edit refused, report · 5 write failed, inspect `changed`, `rolledBack`, `unrecovered` before retry · 6 restore failed, files may be edited · 7 partial, read warnings · 124 timeout (`--timeout`, default 30s metadata) · 130 interrupted, check state before retry

Report: workspace, packages + versions, files changed/planned, restore + lockfile state, warnings.
