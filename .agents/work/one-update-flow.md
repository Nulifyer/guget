# One update flow

Status: active
Owner: nulifyer
Repository: this one (Go module in guget/, docs/, skills/guget)
Base: main
Project: none; runs beside [best-in-class](best-in-class.md), whose stable gate it changes
Request source: user, 2026-12-28: "we should really make a simple to understand logically flow for how the versions and file edits are made cohesively to disk"; then "Our goal is to have the best default behavior so that in most cases devs can come into guget and mostly press u or ctrl+u and not worry about it and only review exceptions"

## Goal
Every update, add and remove takes one path from the package indexes to the files on disk, in the TUI and the CLI, so `u` and `Ctrl+U` write what builds and the user reviews only the exceptions: pins, read-only rows, and what could not move.

## Acceptance checks
- [x] `Ctrl+A`, `a`, `A` and `--latest-stable` are gone from keys, flags, help, completion, docs and the skill; docs/upgrading.md names `v` and `--version` as the replacement.
- [ ] Every entry point (`u`, `U`, `v`, `Ctrl+U`, `update PACKAGE`, `update`, `add`, `remove`, a transitive fix) settles through one function into one move list; a test gives one fixture to the TUI and the CLI and gets the same versions. (Done for updates outside the CLI's NuGet path: `model.Settle`, `TestCtrlUAndUpdateWriteTheSameVersions`, `single_same_versions_test.go`. Add, remove and a transitive fix choose no version to settle.)
- [ ] The question, the dry run, the log and the JSON read that move list; none computes its own. (Done outside the CLI's NuGet path.)
- [x] No status or warning asks for another press or another run: two edits of one file are planned together or are an error.
- [ ] A test shows that `update --dry-run` plans the bytes the real run writes. (Done for all but NuGet.)
- [ ] CLI `update` without a package plans once and writes through the planner `Ctrl+U` uses; the nested runs and the runtime fields that carry their state are gone. (Done for all but NuGet; `settled` is gone, the rest wait for step 6.)
- [ ] One write boundary in TUI and CLI: each group of projects that share a file is one transaction, manifests and lockfiles together. (Done for `Ctrl+U` and CLI `update` outside NuGet; single updates are one transaction each.)
- [ ] The CLI plans NuGet through `nuget.Adapter`; `cli_linked.go` and `settleSharedProperties` are gone.
- [ ] The full checks of [TESTING.md](../TESTING.md) pass, the built binary is run on a real project per ecosystem touched, and the NuGet review against v1.12.0 is repeated.

## Scope
In: guget/ update, add and remove planning and writing in TUI and CLI; `internal/model` settling; the update part of the adapter contract; docs and the skill for what changes.
Out: how adapters read registries (Assess); lockfile writers' own resolution; restore; the VS Code extension beyond wording that names a removed key or flag.

## Current state
Phase: steps 1 to 5 and 7 are on main for every path but the CLI's NuGet one; step 6 is in work, before 2.0 stable, by the owner's word of 2026-12-28
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Done: adapter contract. `UpdateVersion`, `AddDependency`, `RemoveDependency`, `Override` and `OverrideFrameworks` take the pending edits and `filePlan` (guget/file_plan.go) plans them; `JointUpdater` stays (`TestUpdateVersionsLowersNoPlace`).
3. Done for bulk: `writeUpdateBatch` (guget/update_batch.go) plans every package once on one `filePlan` and writes each group of projects that share a written file or a lockfile as one transaction; a nil apply is the dry run. `Ctrl+U` and CLI `update` (`updateTogether`, guget/cli_update_together.go) both call it. Single updates keep one all-or-none transaction.
4. Done outside the CLI's NuGet path: `model.Settle` (guget/internal/model/settle.go) returns one move per declaration with the reason it stays; `SettleRequest.Needs` says whether a move that needs another package is held back (`Ctrl+U`, `update`), takes it along (`u`, `U`, `update PACKAGE`), or is written as picked (`v`, `--version`). guget/ecosystem_settle.go adapts it for every caller; `withNeeded` and `model.Together` remain for the NuGet CLI only.
5. Done outside NuGet. CLI `update` routes by ecosystem: NuGet, central versions no project references included, is nested one package at a time, because its bulk path writes `Directory.Packages.props` before the adapter's guards are read; all others go through `updateTogether`.
6. In work: CLI NuGet through the adapter. `add` and `remove` are done (`planEcoAddCommand`, `planEcoRemoveCommand`; `planNuGetMutation` plans `update` only); `update PACKAGE`, `update`, `list` and `show` follow, in the stages of the [NuGet report](one-update-flow/nuget-cli-gap.md) section 5; `list` and `show` move too, and the old path is deleted. Where the two paths differ the shared path's behaviour wins (DECISIONS.md 2026-12-28-two-interfaces), and docs/upgrading.md names each change from v1.12.0.
7. Done: B1 to B5 of that report are fixed, each with a test that failed first (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: none.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks of TESTING.md, and fast-forwards local main. Nothing is pushed.
Next action: review step 6's `update PACKAGE` stage and the Go hash worker (both started 2026-12-28, from a111df20 and 242ca39e); then step 6's `update` without a package, `list` and `show`, the deletion of the old path, and rows 7, 9 to 20, 22 and 25 of the [differences list](one-update-flow/tui-cli-differences.md).

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| The flow has ten steps: read (load, assess, build rows), decide (request, choose, settle into the move list, ask once), write (plan files in memory, write, report). A dry run stops before the write | Owner, 2026-12-28: "I agree with the visual HTML flow you made" | the page was not kept |
| Each group of projects that share a file is one transaction | Drawn so in the flow the owner agreed to | same |
| `Ctrl+A`, `a`, `A` and `--latest-stable` are removed everywhere | Owner, 2026-12-28 | DECISIONS.md 2026-12-28-no-latest-stable-action |
| A newer stable version an update will not take is still shown (the `⇑` marker, the Available column), and the user can pick any version by hand; the picker keeps marking vulnerable and unusable versions | Owner, 2026-12-28: "we can continue to indicate when there is a newer stable version that we won't target automatically"; "users can always manually select whatever version" | |
| The prerelease rule stays | Owner, 2026-12-28: "that can stay" | DECISIONS.md 2026-12-04-prerelease-rule |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| For NuGet, CLI `update` still runs `update PACKAGE` once per package: each plans and writes alone, lock files are one more write, the dry run plans from the files as loaded, and `cliRuntime` fields carry state into the nested runs | guget/cli_update_outdated.go at 1bd641cf | open; step 6 |
| NuGet's versions are chosen twice: the TUI through `internal/model`, the CLI through `cli_linked.go`, `settleSharedProperties` and `nugetMoveNeeds`. Through the adapter in a throwaway copy, 206 of 236 tests passed | NuGet report sections 2 to 4 | open; step 6 |
| The NuGet CLI still passes a linked project's limit unwarned on `update --file` | a test on the step 4 branch records it | open; step 6 |
| Transitive fixes in one run: of two projects that need different versions of one shared override the second is refused though the first applies to it; a refused parent update can fall through to an override an earlier fix made unneeded | `TestTransitiveFixThatConflictsWithAnotherIsRefused`; the second read, not run | open; step 4 |
| Add and remove on pending edits: a Cargo workspace root entry planned before its members is refused; a Python requirements file and its include both get the line; `ecosystem.PendingAt` needs identical declarations in file order | the step 2 worker's report | open; none blocks |
| NuGet plans 100 projects with 20 packages in 1.29 s, 0.92 s before: each step reads the project again through the pending edits | the step 2 worker's measurement, not repeated | open; measure on a large solution before stable |
| For NuGet `u` reads some dependencies only after the key press, so it can write lower than the row shows; a read-only row still shows its own target; one slow registry delays every row's settled version; when one of several sources failed for a user outside a single update's scope the TUI writes without a word (the CLI warns); some reasons still end in a bare manifest name | the rows and settle workers; partly read only | open; before stable |
| NuGet differs between TUI and CLI: with `Sub` pinned and `Auto` 2.0.0 needing it, `Ctrl+U` moves `Auto` to 1.5.0 and CLI `update` leaves it with a warning; both docs say so | a worker's throwaway test on a7143c6e | open; step 6, then the docs |
| With 300 projects an All Projects rows rebuild takes about 0.4 s on the event loop and a detail draw about 50 ms, both before this work too | `TestSettledRowTimes`, `TestDetailDrawTimes` | open; measure on a real solution before stable |
| `settleSharedProperties` ignores a property only unreferenced central versions use and holds one shared with a reference though a common version exists | the batch worker, run on a94cdd40 | open; step 6 |
| CLI `update` gives a framework definition in a shared file less than the newest it supports: `packageAssessor` (guget/cli_assessment.go) and `cli_limits.go` count every sharer's frameworks | `TestCLIUpdateGivesEachFrameworkDefinitionItsOwnNewest`, skipped; `cli_limits.go` read only | open; step 6 |
| An entry no project references, whose package the feed lacks, keeps the packages on its property from updating | a worker's one-off probe on 8fdb4c92; no committed test | open; before stable |
| Planning a Go update fetches module zips one at a time to hash them, in a dry run too: `update --dry-run` with 300 indirect modules at 20 ms an answer takes about 10 s, 1.0 s before efa31489, which made CLI `update` cover them as `Ctrl+U` did; an indirect module no source answers for makes the run exit 7 | `TestIndirectUpdateTimes` (guget/cli_update_indirect_times_test.go) | in work, before stable |
| `U` past a range with an upper bound depends on the row it is pressed on: refused from the project with the range, written for the other project from that one's row | the rows 1 to 5 worker's report, 2026-12-28; no test | open; before stable |
| `update --include-pinned` without a package takes `~1.0.0` to `~2.0.0` while `update PACKAGE --include-pinned` and `u` write `~1.0.4` | the same report; `settleOnce` picks `UpdatePastHolds` | open; the owner decides |
| CLI `remove --all` refuses a `GlobalPackageReference` or a reference from an imported file, where the TUI's `d` on All Projects removes it in the shared file | the add and remove worker, from the code, not run | open; with step 6's `update PACKAGE` stage |
| `update --version` with an unlisted NuGet version is refused when the version sits in a file shared by projects with different sources; `add` writes it with a warning | the same worker; `VersionListed` skips unlisted versions | open; with step 6's `update PACKAGE` stage |
| The version picker marks an unlisted NuGet version and a Go `+incompatible` one with `~`, whose legend reads `~ depr`; the TUI's add default ignores limits of installed packages and does not check every target's sources; `AddDependency` never calls `sharedOwnerProblem` (the CLI's `AddProblem` covers it) | the same worker; the last three from the code, not run | open; before stable |
| `SearchNote` names pkg.go.dev also for a Go search only the proxies answered, in the CLI and the TUI | the small-differences worker, from the code | open; none blocks |
| Eleven main-package tests have no fake for a public registry they would ask (npm, crates.io, the Go proxy, PyPI, Maven Central); `refusePublicHosts` (guget/main_test.go) now fails the connection and they pass. Integration builds, child processes and other packages' tests are not guarded | the same worker ran each test with loopback only | open; give them fakes gradually |
| Under the `stable` update target a package another one limits stays where it is, also when a lower version fits; `Offer.LatestCapped` has no reader | the step 1 worker's probe; left so on purpose in 3665bb4e | open; goes with the `stable` question |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| Steps 1, 2, 3, 5 and 7: e308e0b5, 9175babe to d1b3a24f, d812c78e to 070b5207, 50f70695 to 1bd641cf, ddff1a57 to 17ca34ff | The keys and the flag are gone; every edit plans on top of pending edits; one batch writer for `Ctrl+U` and CLI `update`; B1 to B5 of the NuGet report fixed | full checks on each; README demo recordings not checked for the old footer |
| Step 4: a452011e to cf627ae4, fee3332c to 95107086, ebc34b00 | `model.Settle` for bulk and single updates; a capped declaration moves to the newest version that fits; a row offers the version `u` writes, settled off the event loop (guget/tui_settled_rows.go) | full checks at each tip; `BenchmarkSettle` (200 projects, 40 entries) 118 ms uncapped, 349 ms capped; the binary moved a peer-capped eslint to 8.57.1 with one reason line, in the row, the dry run and the run |
| NuGet reading: 3c1adc93 to 98eb3cf9, 98d64c6f, 79e77272, b84d73b0 to 6bb4eb9e | An imported file lists each framework entry once (`A #1`); no false NU1010; a framework's version from a property is the property's entry, and `u` asks about the other package | full checks; `dotnet restore` in a container agreed on the reading fixes and restored what `U` wrote; the property work has no built-binary run |
| Differences list, efa31489, 57e43ae9 to 0f55f4ca, 5b62aa27 to 577e904c | Outside NuGet: CLI `update` takes its scope from `packageListRows`, as `Ctrl+U` (Go `// indirect` too); `list` gives the version `update PACKAGE` writes as `updateTarget` (`settleRow`, guget/ecosystem_settle.go), a read-only row keeps its own; `updateOne` decides for `u`, `U`, `v` and `update PACKAGE`: pins are asked about or exit 4 with the data, `--include-pinned` stays inside a range, a failed source is asked about on a terminal | full checks on each; built binaries on scratch Go, npm and Cargo projects: an indirect module moved to its own target and `go build` passed in a container; `list --outdated` showed eslint 8.57.1 `dependency` 10.17.0 as `update` wrote; a Cargo pin gave exit 4 with `alsoUpdates`, a dry run exit 0 with the plan, `--include-pinned` wrote both. The y/n questions were not run on a terminal by the supervisor |
| Step 6 stages 1 to 3, e3b6163c to 5332485a | NuGet `add` and `remove` plan through the shared planners; refused targets are named and the rest written (exit 7) in every ecosystem; `add --version` asks the sources, refuses a version none has and writes an unlisted one with a warning; `ecosystem.ErrPackageNotFound` and `ErrNoSource` replace NuGet's errors in the planner; docs/upgrading.md "Add and remove" compares each case with v1.12.0 | full checks at 5332485a; that binary added and removed in a plain and a central-version workspace of public packages and `dotnet restore` in a container restored each project. Not run: the integration-tagged tests (`package_declarations_dotnet_integration_test.go` adds from a folder feed with real `dotnet`; run it in a container before a release) |
| Small differences, e0a34f21 to 242ca39e | The CLI warns with `noticeOf`'s text after a restore (skipped install scripts, npm's peer overrides), on stderr and in `warnings`; the TUI's search shows the Go note the CLI has (`searchNotes`); `TestSettledRowTimes` loads 100 projects under `-race` (300 took 14 s of its 20 s limit) | full checks at 242ca39e; no built-binary run |
| Built binary, e597d5e5 and cf627ae4 | One scratch workspace of public packages: npm, pnpm, bun, Go and Cargo with lockfiles, Maven with a shared property, Gradle with a catalog, LibMan | The dry run listed what `update` wrote and a second run found nothing; each lockfile's own tool accepted it in a container; `Ctrl+U` wrote the same bytes as `update`. Not run: NuGet bulk, Python lockfiles, yarn, LibMan restore, integration-tagged tests |
| .agents/work/one-update-flow/nuget-cli-gap.md, update-paths.md, tui-cli-differences.md | What step 6 takes; every update path at 89149d40; where TUI and CLI differ at 0b411e67 | read-only workers; line references unchecked |

## Risks and unknowns
- The [differences list](one-update-flow/tui-cli-differences.md) has 25 places outside the CLI's NuGet path where the TUI and the CLI differed at 0b411e67; rows 1 to 5, 8, 21, 23 and 24 are fixed. Rows 6 (`--version` writes a version no registry has), 20 (plain `restore` knows no earlier edits) and 22 (the TUI has no key to apply a transitive fix) need the owner's word, as does row 5 without a terminal (the CLI writes, warns and exits 7 where every other question exits 4).
- The owner confirmed the 2026-12-28 decisions on 2026-12-28 and noted that `update PACKAGE` may ask y/n instead of needing `--include-needed`: it does on a terminal (`confirmNeeded`, `canAsk` in guget/cli_scope.go; read, not run), and exits 4 with the data only when nobody can answer.
- Open: the definitions of the update-target names (DECISIONS.md 2026-12-28-update-target-names). Today: `compatible-stable`, `compatible` (prereleases count), `stable` (ignores what the project can use). A proposal is with the owner.
- Step 6 is sized at 1,300 to 1,900 lines added and 2,300 to 2,800 deleted, which its author says could be off by half. Its four open points are settled by 2026-12-28-two-interfaces: `skipped`, `add --version`, `add` of a package already there and a target without metadata behave as on the shared path.
- Decided by the supervisor from the group rule, 2026-12-28, not yet confirmed by the owner: in CLI `update` a group's manifests and its lockfile are one transaction, so a failed manifest write rolls the group back whole. Read-only guards do not join groups. When one group fails the others go on and the exit code stays `ExitWrite`. The TUI writes buffered and the CLI flushed, as before.
- In a batch a package that failed in one group is left out of later groups and keeps what earlier groups saved, so the result depends on group order (`TestBatchLeavesAFailedPackageOutOfLaterFiles`). A failed NuGet write still stops CLI `update` before the other ecosystems, until step 6.
- Decided by the supervisor for step 4, 2026-12-28, not yet confirmed by the owner: a package a source did not answer for stays in every project in scope (2026-12-17-unchecked); unlinked projects with different registries each move to their own newest.
- `Ctrl+U`, `u` and `U` settle on the TUI's event loop, once per press and once more after each read: about 0.1 to 0.35 s at 200 projects in `BenchmarkSettle`. Not measured on a real large solution.
