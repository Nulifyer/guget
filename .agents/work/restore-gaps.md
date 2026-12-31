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
- [x] Python: Poetry, PDM and pip-compile lockfiles are written when an edit adds or drops packages other than the one edited; `uv.lock` also when the resolution splits by Python
- [x] deno: `deno.lock` is written for packages with peer dependencies and for workspaces
- [x] bun: `bun.lock` is written when a new package's peer has no copy in the tree that fits, for pre-release ranges, and for an override that is added or changed
- [x] pnpm: `pnpm-lock.yaml` is written for the real cases left on 2026-12-30 (MUI's optional `@types/react`, `ajv-formats` in a webpack project, the release-age gate)
- [x] Go: `go.mod` and `go.sum` are written as `go mod tidy` leaves them where an edit needs it
- [x] A bulk update stops at a locked package's peer range where the tool's install would fail, in every npm-family tool
- [x] For each: 0 lockfiles that differ from the tool's in the worker's recorded and random runs and in the supervisor's own run on real packages; what is still left is listed with its reason in [lockfile-refusals.md](../reference/lockfile-refusals.md)
- [ ] Full checks of TESTING.md, the integration build, and the suite in the Windows VM pass on main; then rc.27

## Scope
In: the six items above, one worker each, in `guget/internal/ecosystem/{pypi,npm,gomod}` and the npm adapter's update rules.
Out: `packages.config` editing ([packages-config.md](packages-config.md)); the older counts in lockfile-refusals.md that the supervisor did not list (NuGet package pruning, bun `trustedDependencies`, yarn `resolutions`, Gradle plugins).

## Current state
Phase: the release checks pass on local main (d7d90c65); the push, CI on GitHub and the rc.27 tag remain
Plan: one worker per item in its own worktree; the supervisor reviews each return, reruns real packages against the tool in containers, merges; then the release steps of CONTRIBUTING.md.
Dependencies: none
Integration: nothing after rc.26 is pushed. The owner's word for rc.27 is given for the moment no question or item is open (DECISIONS.md 2026-12-30-follow-the-tools).
Next action: push main, wait for CI, run the Integration workflow on main, then `.scripts/release.sh v2.0.0-rc.27`

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| A peer range of a locked package holds a bulk update only where the tool's install fails over it (pnpm with `strictPeerDependencies`, npm); where the tool warns, the update goes on and says so | The owner's rule to follow the tools for end results; the supervisor's reading of it for this case | DECISIONS.md 2026-12-30-follow-the-tools |
| The older counts in lockfile-refusals.md are out of scope | The owner answered a list of five gaps | the supervisor's message of 2026-12-30 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| Two wrong writes the deno worker found and fixed before merge: deno 2.9 holds back versions under a day old and guget did not; deno walks some tables in an order guget cannot know, so guget tries 64 orders and leaves the file when they disagree | the worker's report on c5e390c8 | fixed |
| guget does not see a deno project without a `package.json`: the `npm:` imports of `deno.json` are not read as dependencies | the supervisor's run: `no .NET projects or package manifests` | open, outside this task; recorded in docs/ecosystems/npm.md Limits |
| Left for deno: jsr packages that need an npm package resolved again; lockfile version 4 (deno 2.2 resolves differently and the file does not say which deno reads it) | the worker's report | open, not planned |
| Three faults already on main that the pnpm worker fixed: a workspace member that took a package from the root got the root's peers; guget applied `overrides` from `pnpm-workspace.yaml` under pnpm 10.4.0, which ignores them; `guget update` did not end on some dependency cycles for pnpm 11.28.0 and later | the worker's report on df7070ed; in rc.26 | fixed |
| Peer-range hold, the supervisor's runs on react 18.2.0 with swagger-ui-react 5.17.14: with `strict-peer-deps` (npm 11) and `strictPeerDependencies` (pnpm 10.34.10) a bulk update stops react at 18.3.1 and names react-debounce-input 3.3.0, and the tool's install accepts the lockfile unchanged; with default settings react moves to 19.3.1 with one warning and the tool accepts it | `peer.sh` in the session scratch, 17cf1863 | done |
| Peer-range hold, reason text: `update react` and the TUI said `Update react-dom first` for a package a locked package's peer range holds, and react-dom said `Update react first`. Every view now names the limit (`react-debounce-input 3.3.0 allows react ^15.3.0 || 16 || 17 || 18 only`) for both; the versions written did not change. Still open: when the root limit is of the form "X at this version allows Y only up to", the waiting package still says `Update X first` | the supervisor's TUI pass and runs against npm 11 and pnpm 10 at 644091b5; `BenchmarkSettle/capped` takes about 26% more allocations, the other cases under 8% | done; the open form is not planned |
| Peer-range hold, open: a project with strict peers and no lockfile is not held (guget knows the peer ranges from the lockfile); no unmet-peer warning when the lockfile is left to restore; yarn 1 records no peers, so guget warns only for packages it has looked up or finds in `node_modules`; with strict set only in `.npmrc` and no pinned pnpm version guget holds as pnpm 10 would | the worker's report on 17cf1863 and the supervisor's first run | open, not planned |
| Python after the worker's four stages: the supervisor's 32 rows on real PyPI (8 cases each for uv, Poetry 2.5, PDM and pip-compile, with the five rows left before) are all written the same as the tool's own lock, 0 left, 0 different. Still left with a reason: some uv markers and an extra that brings in nothing on a package locked at several versions; Poetry where it has several answers, Poetry 2.0 to 2.4 adds and drops (no oracle image cached), Poetry 1; PDM markers that depend on its own Python; pip-compile patch-release markers and markers in a `pyproject.toml` extra | `out-py5.log` in the session scratch; the worker's random sets (uv 6,443 of 7,526 same, 0 different), not rerun | done; the leftovers are open, not planned |
| bun: the three random lockfiles that differed (seeds 26767, 27953, 4266) are now written by rules; four more from a fresh batch (28021, 29330, 31558 on 1.4 and 1.5, 6841 on 1.3) are refused, at a cost of about 0.13% of random rows and no real row; an untuned batch of 2,300 seeds had 0 different | the worker's report on e551f535; not rerun | done |
| bun on real packages after the follow-up: the supervisor's 30 rows on bun 1.5.0 and 1.3.14 (15 cases each, with MUI's bulk update, eslint, and an override added and changed) are 28 written the same as `bun install`, 2 `--include-needed` questions, 0 left, 0 different, and `--frozen-lockfile` accepts each. Still left: an override that is removed or that names a package's peer; on bun 1.3, 4 of the worker's 52 real edits (`bun 1.3 dedupes X's peer Y`) | `out-bun6.log` in the session scratch; the worker's report | open for the leftovers, not planned |
| pnpm, left on real packages: jest (`pretty-format` depends on an `npm:` alias), optional peers in workspaces (MUI, redux), eslint in a workspace on 11 and 12 | the worker's report; not rerun | open, not planned |
| Go, a wrong write the supervisor's first run found: a bulk update of a module that imports viper and cobra added `github.com/stretchr/testify v1.11.1 // indirect`, which `go get` and `go mod tidy` do not; the bulk update raised a module tidy then dropped and its raise stayed. A bulk update is now one joint `go get` | the supervisor's runs before and after | fixed |
| Go, a fault in the first round: a waiting download could start after another had failed (`TestAFailedZipStopsTheOthers`, 17 zips where 16 were expected); `loadAll` now cancels before it frees its slot | the supervisor's race run; the worker's `-race -count=20` | fixed |
| Go, most random edits left are removals of a module the code still imports (1,618 of 2,339) and lower versions another module rules out (634) | the worker's report | by design |
| Release checks on main d7d90c65: gofmt, every vet and the race suite (48 packages ok); the integration build in the .NET SDK container (48 ok); the Visual Studio sample test with real packages (59 subtests); the suite in the Windows VM (48 ok; 31 unchanged packages reused their pass from the run on 4df51cdd). The v1.12.0 comparison ran on 4df51cdd, before three small fixes that touch no CLI path it covers: 423 scenarios, 268 different, 59 same, 96 same but for the restore note, as in the run before | the supervisor's runs of 2026-12-31 | done |
| The first Windows run on 4df51cdd failed in three tests: one real fault (see [packages-config.md](packages-config.md), content file spelling) and two tests that compared paths with `/` (the pnpm peer scenarios' skip list, the JSON output of the peer hold test) | 82ea112c, e012326c | done |
| Where each gap stood on 2026-12-30 | [one-update-flow.md](one-update-flow.md) Findings and Changes; lockfile-refusals.md | input |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| `guget/internal/ecosystem/pypi` (`uvsearch.go` follows uv's own search order, the Poetry, PDM and pip-compile writers, `estimate.go` pre-release choice), `docs/ecosystems/python.md` (2c0757a8..97b82db4) | Python lockfiles are written when an edit adds or drops packages; uv's graph shows no pre-release while a final version fits; adding the first package to an empty `uv.lock` no longer writes `registry = ""` | gofmt, every vet and the race suite at 97b82db4 (48 packages ok); the supervisor's 32 real-PyPI rows |
| `guget/internal/ecosystem/gomod` (`tidysum.go`, `lockwrite.go`, `raise.go`, `modgraph.go`), `ecosystem.WithSettled` and `SettleManifest`, `Raise.Dropped`, `PlanRow.NeededBy`, `filePlan.settle`, `docs/ecosystems/go.md` (13 commits ending at the tip merged on 2026-12-31) | After an edit `go.mod` and `go.sum` end as one `go get` of the updates and `go mod tidy` leave them: indirect lines added and dropped, the `go` line raised, go lines from 1.17; a removed requirement another module needs stays as indirect and the plan says so | gofmt, every vet and the race suite on the rebased tip (48 packages ok, `-p 4`). The supervisor's run on 15 scratch modules of public packages against go 1.27.5 in the container: 15 the same in both files, 0 different. The worker's counts, not rerun: recorded 57 same, 11 left; random seeds 900 to 999, 3,640 same, 2,339 left; public modules 29 same, 1 left; 0 different |
| `guget/internal/ecosystem/npm` (`lockedpeers.go`, `arbor` strict-peer builds with 19 recorded npm 11 scenarios), `guget/internal/model/settle_reasons.go`, `docs/ecosystems/npm.md`, `docs/cli.md` (724bd64f..17cf1863) | The peer range of a package only the lockfile has holds an update where the tool's install fails, and warns elsewhere | gofmt, every vet and the race suite at 17cf1863 (48 packages ok); the supervisor's four runs against npm 11 and pnpm 10; the worker's runs on npm 10 and 11, pnpm 10 to 12, yarn 1 and 4, bun and deno, not rerun |
| `guget/internal/ecosystem/npm/pnpmlock` (`gate.go`, `cycles.go`, `ownpeers.go`, `peers.go`, `overrides.go`), `npm/lock_pnpm.go` (30eadf24..df7070ed) | pnpm-lock.yaml is written under a release-age gate, for a name that is a peer and a dependency, for optional peers picked again, peer cycles and an override that names a peer | gofmt, every vet and the race suite on the rebased tip with bun (48 packages ok). The supervisor's real-registry run on pnpm 10.34.10, 11.29.1 and 12.30.1: 39 rows, 36 written the same as pnpm's install, 3 by-design questions, 0 left, 0 different (webpack and MUI were left before). The worker's counts, not rerun: real projects 161 same, 19 left; random sets 3,828 same, 2,114 left; 0 different |
| `guget/internal/ecosystem/npm/bunlock` (range picking, several versions under 1.3, peer sharing under 1.4, overrides), `docs/ecosystems/npm.md` (e4864b7e..e551f535) | bun.lock is written for pre-release ranges, MUI's bulk update, eslint on bun 1.3, and an added or changed override | gofmt, every vet and the race suite at e551f535 (48 packages ok); the supervisor's 30 real-registry rows; the worker's random and recorded sets, not rerun |
| `guget/internal/ecosystem/npm/bunlock` (`peers14.go`, `peers13.go`, `build.go`, `hoist14.go`), `npm/outdated.go` (ff8db6cf..1e60f20f) | bun.lock is written where bun picks a version for a missing peer | the same suite run. The supervisor's real-registry run on bun 1.5.0 and 1.3.14: 26 rows, 22 written the same as bun's install, 2 by-design questions, 2 left, 0 different. The worker's counts, not rerun: real projects 111 same, 33 left, 0 different; random seeds 27,869 same, 719 left, 3 different |
| `guget/internal/ecosystem/npm` deno files (`deno_graph.go`, `deno_range.go`, `deno_registry.go`, `deno_workspace.go`, `deno_gate.go`, `lock_deno.go`), `docs/ecosystems/npm.md` (63d8dc35..c5e390c8) | `deno.lock` version 5 is written for packages with peers and in workspaces; update targets in deno projects wait one day by default as deno 2.9 does | gofmt, every vet and the race suite on the rebased branch (47 packages ok). The supervisor's real-registry run with deno 2.9.9: 13 single-project cases and 4 workspace cases, 15 written the same as `deno install`, 2 by-design questions, 0 different, `deno install --frozen` accepts each. The worker's counts, not rerun: recorded 77 same, 1 left; 1,750 random projects 1,664 same, 86 left; 1,300 random workspaces 1,138 same, 84 left; 0 different |

## Risks and unknowns
- Each tool's resolver has cases a port will not match; the rule stays that guget leaves a lockfile it cannot write as the tool would.
- deno peers and workspaces, and bun's peer selection, were each judged over 250 lines by the earlier worker; the size is not known.
- Go: writing what `go mod tidy` writes needs the module graph of every package the build imports; whether guget's Go adapter reads enough for that is not checked.
