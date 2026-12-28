# Native lockfile writes

Status: complete
Owner: nulifyer (owner); Claude implements
Repository: this one (Go module in guget/)
Base: main
Project: part of [best-in-class](../work/best-in-class.md)
Request source: user, 2026-12-20, after `u` on vscode-guget failed with no npm installed (only bun): "We should be able to update those files anyway and still use npm or bun as the runtime." / "I only want guget using the runtime for restore type operations not for anything else, if you think otherwise ask for that specific action" / for `r`: "It should find the runtime npm or bun and use it".

## Goal
Every lockfile change guget makes (lock-only moves, manifest edits that leave the lockfile behind, fix plans) is written by guget itself, with no package-manager process. Ecosystem tools run only for restore/install (r, R, CLI --restore). r picks a runtime that can install the lockfile (npm or bun for package-lock.json) instead of failing when the lockfile's own tool is missing. Where a native write is impractical, ask the owner about that specific action before keeping the tool.

## Acceptance checks
- [x] package-lock.json (v2 and v3, workspaces): u, Ctrl+U/U, CLI update and fix write package.json + package-lock.json natively; the result matches `npm install --package-lock-only` (oracle in a container) on the scenarios and vscode-guget; no `lock` tag remains after u.
- [x] r on a package-lock.json project with only bun installs with bun and leaves no second lockfile; with neither tool, the error names both.
- [x] bun.lock, pnpm-lock.yaml written natively, each with its oracle (bun.lockb refused: binary).
- [x] yarn.lock (v1, berry 4.1 and later 4.x), deno.lock v5 written natively, with oracles (103 scenarios; real projects identical).
- [x] Cargo.lock, go.sum, uv.lock, poetry.lock, pdm.lock, pip-compile output, NuGet packages.lock.json, gradle.lockfile written natively, each with its oracle.
- [x] Never creates a lockfile; refuses with a short why ("X is left to restore: why").
- [x] Ctrl+U/Ctrl+A write each lockfile once with every move; NuGet CPM edits write every sharer's lockfile; CLI writes NuGet lockfiles.
- [x] No tool runs outside restore: a refused lockfile is left to the restore the owner allowed, so nothing needed asking.
- [x] Docs (tui.md, cli.md, project-support, troubleshooting, ecosystems/*, README) and the guget skill say lockfiles are written by guget.

## Scope
In: guget/internal/ecosystem/* edit, fix and refresh paths; restore runtime choice; docs; skill.
Out: install/restore itself (node_modules, cargo fetch, go mod download, dotnet restore, libman restore) stays with the tools.

## Current state
Phase: done on local main; the 2026-12-20 real-repo fixes and all ten follow-up workers are merged.
Dependencies: none.
Integration: every writer goes through ecosystem.LockWriter from u/a/v/U/A/Ctrl+U/Ctrl+A, add, d, CLI add/update/remove and transitive fixes.
Next action: none. The remaining refusals moved to [lockfile-refusals](../reference/lockfile-refusals.md).

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Lockfiles are guget's to write; tools only for restore/install. | Owner, 2026-12-20 (supersedes the 2026-12-07 "lockfiles included" boundary). | memory guget-no-msbuild-for-edits |
| r uses npm or bun, whichever is installed, for an npm-family lockfile. | Owner, 2026-12-20. | Request source |
| A newer minor/patch of a tool writes as the newest compared; only older releases seen to differ, or another major, are refused. | Owner, 2026-12-21. | memory guget-tool-versions-dont-block |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| Tool calls that change lockfiles today: npm update / npm install --package-lock-only, pnpm install --lockfile-only, yarn install/up, bun install --lockfile-only, cargo update --precise / --workspace, go mod tidy / go get, uv lock --upgrade-package, poetry update --lock. | grep Argv in internal/ecosystem (2026-12-20) | replaced by native writers |
| bun install --lockfile-only on a package-lock.json project writes a new bun.lock and leaves package-lock.json as is; bun never writes package-lock.json. | scratch run, bun 1.4.5, 2026-12-20 | confirmed |
| No LookPath check for npm before a lock move is queued; the error does not say why npm was picked. | grep LookPath (only git, go, cargo, mvn) | fixed: bun fallback; with neither, "neither npm nor bun is installed or on PATH" |
| `bun install --no-save` on a package-lock.json project installs the locked versions and writes no bun.lock. | scratch run, 2026-12-20 | confirmed |
| arbor matches npm 11.21.3 byte for byte on 63 recorded scenarios (random graphs, peers, workspaces, overrides, v2, CRLF/tabs, ERESOLVE) and on vscode-guget's typescript + @types/node update via the CLI. | arbor/testdata, oracle_integration_test.go (GUGET_ORACLE_RECORD=1, podman node:24-alpine); scratch rw2 vs npmo1 | confirmed |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| guget/internal/ecosystem/npm/arbor/ | Arborist reimplementation: load, build ideal tree, place, write | scenario tests vs npm oracle |
| guget/internal/ecosystem/npm/lockwrite.go, edit.go, refresh.go, registry.go | LockWriter adapter; Update.Lock moves/pins; bun fallback for r | lockwrite_test.go |
| guget/internal/ecosystem/ecosystem.go | Update.Lock, LockMove, LockWriter | go vet, tests |
| guget/ecosystem_update.go, ecosystem_manager.go, tui_ecosystem_manage.go, cli_ecosystem_*.go, cli_transitive_fix.go, remediation/plan.go, toolrun | lockfile written in the same change; not "behind"; left-to-r notes; NotFoundError names alternatives | go test ./..., vet -tags=integration, fresh clone |
| docs/ (npm, tui, cli, project-support), skills/guget | package-lock.json written by guget; bun fallback | read through |

## Risks and unknowns
- See [lockfile-refusals](../reference/lockfile-refusals.md).
