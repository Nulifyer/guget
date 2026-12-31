# Restore gaps

Status: active
Owner: nulifyer (the supervisor session reviews and merges)
Repository: guget (Go module in `guget/`)
Base: main at 6dde22bd
Project: none; [one-update-flow](one-update-flow.md) holds the release state
Request source: the owner in chat, 2026-12-30, answering the supervisor's list of open decisions: "I think we should follow the tools for the end results. / Finish the restore gaps. / RC when we don't have more questions and items."

## Goal
Guget writes the lockfile itself in the cases the supervisor listed as left to restore on real projects, with the file the ecosystem's own tool writes, and holds an update where the tool's install would fail.

## Acceptance checks
- [ ] Python: Poetry, PDM and pip-compile lockfiles are written when an edit adds or drops packages other than the one edited
- [ ] deno: `deno.lock` is written for packages with peer dependencies and for workspaces
- [ ] bun: `bun.lock` is written when a new package's peer has no copy in the tree that fits
- [ ] pnpm: `pnpm-lock.yaml` is written for the real cases left on 2026-12-30 (MUI's optional `@types/react`, `ajv-formats` in a webpack project, the release-age gate)
- [ ] Go: `go.mod` and `go.sum` are written as `go mod tidy` leaves them where an edit needs it
- [ ] A bulk update stops at a locked package's peer range where the tool's install would fail, in every npm-family tool
- [ ] For each: 0 lockfiles that differ from the tool's in the worker's recorded and random runs and in the supervisor's own run on real packages; what is still left is listed with its reason in [lockfile-refusals.md](../reference/lockfile-refusals.md)
- [ ] Full checks of TESTING.md, the integration build, and the suite in the Windows VM pass on main; then rc.27

## Scope
In: the six items above, one worker each, in `guget/internal/ecosystem/{pypi,npm,gomod}` and the npm adapter's update rules.
Out: `packages.config` editing ([packages-config.md](packages-config.md)); the older counts in lockfile-refusals.md that the supervisor did not list (NuGet package pruning, bun `trustedDependencies`, yarn `resolutions`, Gradle plugins).

## Current state
Phase: five workers run
Plan: one worker per item in its own worktree; the supervisor reviews each return, reruns real packages against the tool in containers, merges; then the release steps of CONTRIBUTING.md.
Dependencies: none
Integration: local main is 54 commits ahead of origin/main; nothing after rc.26 is pushed. The owner's word for rc.27 is given for the moment no question or item is open (DECISIONS.md 2026-12-30-follow-the-tools).
Next action: review each worker's return (Python, deno, bun, pnpm and Go run since 2026-12-30); then brief the peer-range hold, which waits for the pnpm worker

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| A peer range of a locked package holds a bulk update only where the tool's install fails over it (pnpm with `strictPeerDependencies`, npm); where the tool warns, the update goes on and says so | The owner's rule to follow the tools for end results; the supervisor's reading of it for this case | DECISIONS.md 2026-12-30-follow-the-tools |
| The older counts in lockfile-refusals.md are out of scope | The owner answered a list of five gaps | the supervisor's message of 2026-12-30 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| Where each gap stood on 2026-12-30 | [one-update-flow.md](one-update-flow.md) Findings and Changes; lockfile-refusals.md | input |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |

## Risks and unknowns
- Each tool's resolver has cases a port will not match; the rule stays that guget leaves a lockfile it cannot write as the tool would.
- deno peers and workspaces, and bun's peer selection, were each judged over 250 lines by the earlier worker; the size is not known.
- Go: writing what `go mod tidy` writes needs the module graph of every package the build imports; whether guget's Go adapter reads enough for that is not checked.
