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
Phase: steps 1 to 5 and 7 are on main for every path but the CLI's NuGet one; step 6 is not started
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Done: adapter contract. `UpdateVersion`, `AddDependency`, `RemoveDependency`, `Override` and `OverrideFrameworks` take the pending edits and `filePlan` (guget/file_plan.go) plans them; `JointUpdater` stays (`TestUpdateVersionsLowersNoPlace`).
3. Done for bulk: `writeUpdateBatch` (guget/update_batch.go) plans every package once on one `filePlan` and writes each group of projects that share a written file or a lockfile as one transaction; a nil apply is the dry run. `Ctrl+U` and CLI `update` (`updateTogether`, guget/cli_update_together.go) both call it. Single updates keep one all-or-none transaction.
4. Done outside the CLI's NuGet path: `model.Settle` (guget/internal/model/settle.go) returns one move per declaration with the reason it stays; `SettleRequest.Needs` says whether a move that needs another package is held back (`Ctrl+U`, `update`), takes it along (`u`, `U`, `update PACKAGE`), or is written as picked (`v`, `--version`). guget/ecosystem_settle.go adapts it for every caller; `withNeeded` and `model.Together` remain for the NuGet CLI only.
5. Done outside NuGet. CLI `update` routes by ecosystem: NuGet, central versions no project references included, is nested one package at a time, because its bulk path writes `Directory.Packages.props` before the adapter's guards are read; all others go through `updateTogether`.
6. CLI NuGet through the adapter, in the seven stages of the [NuGet report](one-update-flow/nuget-cli-gap.md) section 5; `list` and `show` move too, or `cli_linked.go` cannot go.
7. Done: B1 to B5 of that report are fixed, each with a test that failed first (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: the owner's answers to the open questions below; until then the recommended answers stand as assumptions.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks of TESTING.md, and fast-forwards local main. Nothing is pushed.
Next action: get the owner's answers below; they decide step 6. The findings marked before stable need no answer.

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
| Under the `stable` update target a package another one limits stays where it is, also when a lower version fits; `Offer.LatestCapped` has no reader | the step 1 worker's probe; left so on purpose in 3665bb4e | open; goes with the `stable` question |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| Step 1, e308e0b5 | The keys, the flag and the code only they reached are gone | full checks; goldens not read one by one; README demo recordings not checked for the old footer |
| Step 7, ddff1a57 to 17ca34ff | B1 to B5 of the NuGet report fixed | full checks; `list` and `show` for B3 not tested |
| Step 2, 9175babe to d1b3a24f | Updates, add, remove and transitive fixes plan on top of pending edits; a conflict refuses with a reason | full checks |
| d812c78e to 070b5207 | Refused single updates keep waiting moves; Gradle constraints are never doubled; conditional central entries and framework definitions update one by one | full checks |
| Steps 3 and 5, 50f70695 to 1bd641cf | One batch writer for `Ctrl+U` and CLI `update` | full checks |
| Step 4, a452011e to d0f77796 and f9202c83 to cf627ae4 | `model.Settle` for bulk and single updates; the detail panel keeps a row's settlement until the rows change | full checks at cf627ae4 |
| Settle findings, fee3332c to 95107086 | An entry with a user whose source failed stays; a capped declaration moves to the newest version that fits; `SharedVersions` and npm's `LeaveOut` are gone; `BenchmarkSettle` (200 projects, 40 entries) | full checks at 95107086; the benchmark gave 118 ms uncapped and 349 ms capped, 333 and 348 ms before; that binary moved a peer-capped eslint to 8.57.1 with one reason line where 260537b5 left it, dry run and run alike |
| Rows, ebc34b00 | A row offers the version `u` writes, settled per row off the event loop (guget/tui_settled_rows.go); no golden frame changed | full checks at ebc34b00; that binary showed the peer-capped eslint row as `⇑ 8.57.1` beside 10.17.0, and `u` wrote 8.57.1 with the reason in the status |
| NuGet properties, b84d73b0 to 6bb4eb9e | A framework's version from a property is the property's entry: `u` asks about the other package, and every reader is marked, also from the imported file's row and across two files | full checks at 6bb4eb9e; built binary not run |
| NuGet reading, 3c1adc93 to 98eb3cf9 and 98d64c6f, 79e77272 | An imported file lists each framework entry once, named for its package (`A #1`); no false NU1010 for central versions under framework conditions; a single-value `TargetFrameworks` is evaluated for its framework; `U` gives each framework's definition its newest and writes every central entry | full checks; `dotnet restore` in a container agreed on the first two and restored what `U` wrote |
| Built binary, e597d5e5 and cf627ae4 | One scratch workspace of public packages: npm, pnpm, bun, Go and Cargo with lockfiles, Maven with a shared property, Gradle with a catalog, LibMan | The dry run listed what `update` wrote and a second run found nothing; each lockfile's own tool accepted it in a container, Maven and Gradle resolved; `Ctrl+U` wrote the same bytes as `update`; `update PACKAGE` on the shared property exits 4 with the other package and writes with `--include-needed`, and `u` asks about it. Not run: NuGet bulk, Python lockfiles, yarn, LibMan restore, integration-tagged tests |
| .agents/work/one-update-flow/nuget-cli-gap.md, update-paths.md | What step 6 takes; every update path at 89149d40 | read-only workers; line references unchecked |

## Risks and unknowns
- Open: the owner has not confirmed the DECISIONS.md lines of 2026-12-28 marked as the agent's choice (shared-definitions, entry-counts-every-user, go-indirect-scope, single-update-asks, lower-version-that-fits, rows-show-what-u-writes). With single-update-asks, CLI `update PACKAGE` of a package on a shared Maven property exits 4 until `--include-needed` is passed.
- Open: which steps land before 2.0 stable. Recommended: 1 to 5 before, 6 after with the NuGet review. Until step 6, NuGet in CLI `update` stays on nested runs.
- Open: does the `stable` update target stay? Under it `u` and `Ctrl+U` write versions a project's platform may not use, which the goal argues against; `dotnet package update` writes the same, and `--update-target stable` is in v1.12.0's docs, so removing it breaks scripts. Under it `update PACKAGE` and `add` also pass another NuGet package's limit without a warning. Asked, not answered.
- Step 6 is sized at 1,300 to 1,900 lines added and 2,300 to 2,800 deleted, which its author says could be off by half. Owner answers it needs: what `skipped` counts, `add --version` with no source, `add` of a package already there, and whether one target without metadata fails the command.
- Decided by the supervisor from the group rule, 2026-12-28, not yet confirmed by the owner: in CLI `update` a group's manifests and its lockfile are one transaction, so a failed manifest write rolls the group back whole. Read-only guards do not join groups. When one group fails the others go on and the exit code stays `ExitWrite`. The TUI writes buffered and the CLI flushed, as before.
- In a batch a package that failed in one group is left out of later groups and keeps what earlier groups saved, so the result depends on group order (`TestBatchLeavesAFailedPackageOutOfLaterFiles`). A failed NuGet write still stops CLI `update` before the other ecosystems, until step 6.
- Decided by the supervisor for step 4, 2026-12-28, not yet confirmed by the owner: a package a source did not answer for stays in every project in scope (2026-12-17-unchecked); unlinked projects with different registries each move to their own newest.
- Open, with the answer the work assumes: add or remove with some refusals stays as it is (the CLI refuses all, the TUI writes the rest).
- `Ctrl+U`, `u` and `U` settle on the TUI's event loop, once per press and once more after each read: about 0.1 to 0.35 s at 200 projects in `BenchmarkSettle`. Not measured on a real large solution.
