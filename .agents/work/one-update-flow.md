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
- [ ] Every entry point (`u`, `U`, `v`, `Ctrl+U`, `update PACKAGE`, `update`, `add`, `remove`, a transitive fix) settles through one function into one move list; a test gives one fixture to the TUI and the CLI and gets the same versions. (Done for `Ctrl+U` and `update` outside NuGet: `model.Settle`, `TestCtrlUAndUpdateWriteTheSameVersions` over 53 workspaces.)
- [ ] The question, the dry run, the log and the JSON read that move list; none computes its own.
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
Phase: steps 1, 2 and 7 are on main, and steps 3, 4 and 5 for bulk updates outside NuGet; the single-update half of step 4 waits for the owner; step 6 is not started
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Done: adapter contract. `UpdateVersion`, `AddDependency`, `RemoveDependency`, `Override` and `OverrideFrameworks` take the pending edits and `filePlan` (guget/file_plan.go) plans them; `JointUpdater` stays (`TestUpdateVersionsLowersNoPlace`).
3. Done for bulk: `writeUpdateBatch` (guget/update_batch.go) plans every package once on one `filePlan` and writes each group of projects that share a written file or a lockfile as one transaction; a nil apply is the dry run. `Ctrl+U` and CLI `update` (`updateTogether`, guget/cli_update_together.go) both call it. Single updates keep one all-or-none transaction.
4. Done for bulk: `model.Settle` (guget/internal/model/settle.go) returns one move per declaration in scope with the reason it stays; `Ctrl+U` and CLI `update` outside NuGet decide with it alone (guget/ecosystem_settle.go). Left: single updates (`u`, `U`, `v`, `update PACKAGE`), which need the owner's answer on shared definitions.
5. Done outside NuGet. CLI `update` routes by ecosystem: NuGet, central versions no project references included, is nested one package at a time, because its bulk path writes `Directory.Packages.props` before the adapter's guards are read; all others go through `updateTogether`.
6. CLI NuGet through the adapter, in the seven stages of the [NuGet report](one-update-flow/nuget-cli-gap.md) section 5; `list` and `show` move too, or `cli_linked.go` cannot go.
7. Done: B1 to B5 of that report are fixed, each with a test that failed first (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: the owner's answers to the open questions below, before step 4; until then the recommended answers stand as assumptions.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks of TESTING.md, and fast-forwards local main. Nothing is pushed.
Next action: review the second round of the worker on step 4's single half (branch t3/single-updates-settle-through-model, first round at 875ca875), which narrows the question as the last risk below says.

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
| `update --file` writes a shared property a package in another project cannot take. A limit in a linked project: `update --file` passes it unwarned, and `u` in one project's view offers to move that project, against 2026-12-10-one-project-scope | the step 7 worker's probes on 17ca34ff | open; step 4 |
| Transitive fixes in one run: of two projects that need different versions of one shared override the second is refused though the first applies to it; a refused parent update can fall through to an override an earlier fix made unneeded | `TestTransitiveFixThatConflictsWithAnotherIsRefused`; the second read, not run | open; step 4 |
| Add and remove on pending edits: a Cargo workspace root entry planned before its members is refused; a Python requirements file and its include both get the line; `ecosystem.PendingAt` needs identical declarations in file order | the step 2 worker's report | open; none blocks |
| NuGet plans 100 projects with 20 packages in 1.29 s, 0.92 s before: each step reads the project again through the pending edits | the step 2 worker's measurement, not repeated | open; measure on a large solution before stable |
| Single updates skip the shared-definition rule, and `v` and `--version` skip needed packages; `update --project a` with only `a` loaded cannot weigh a project left out; with all projects in scope a catalog entry a peer caps stays though a lower version fits, and an unreadable package beside a shared entry holds it only when its project is out of scope | inventory section 1; the step 4 worker, read or seen in its fixtures | open; step 4's single half |
| `update PACKAGE --include-needed` may list a Go module a needed package raises at the wrong version (no `writtenRows`); `settleSharedProperties` ignores a property only unreferenced central versions use and holds one shared with a reference though a common version exists | the batch worker: first read only, the others run on a94cdd40 | open; steps 4 and 6 |
| CLI `update` gives a framework definition in a shared file less than the newest it supports: `packageAssessor` (guget/cli_assessment.go) and `cli_limits.go` count every sharer's frameworks | `TestCLIUpdateGivesEachFrameworkDefinitionItsOwnNewest`, skipped; `cli_limits.go` read only | open; step 6 |
| A shared file's per-framework entries are listed once per version text (`importedProject`); the `VersionRef` of an imported file's framework entry has no package name, so `touchedByUpdate` and `sharedUses` may match other packages | seen in `TestSharersReadTheDeclarationWhereItIsWritten`; the second read only | open; before stable |
| Under the `stable` update target `Ctrl+U` and CLI `update` leave a package another one limits where it is, also when a lower version fits; `Offer.LatestCapped` has no reader | the step 1 worker's probe on 89149d40 and 9dde5393 | open; goes with the `stable` question |


## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| Step 1, e308e0b5 | The keys, the flag and the code only they reached are gone; 36 golden frames recorded again | full checks; goldens not read one by one; README demo recordings not checked for the old footer |
| Step 7, ddff1a57 to 17ca34ff | B1 to B5 fixed | full checks; `list` and `show` for B3 not tested |
| Step 2, 9175babe to d1b3a24f | Updates, add, remove and transitive fixes plan on top of pending edits; a conflict refuses with a reason | full checks at ef0b0c71 |
| d812c78e to 070b5207 | Refused single updates keep waiting moves; Gradle constraints are never doubled; each conditional central entry and each framework definition in an imported file updates on its own (`versionRef` is then numbered, `A #1`) | full checks on the rebased tip |
| Steps 3 and 5, 50f70695 to 1bd641cf | One batch writer for `Ctrl+U` and CLI `update`; reports say where a package was saved; waiting moves drop only where saved; a raised Go module is listed once | full checks at 1bd641cf; the binary built there ran CLI `update --dry-run`, `update` and `update` again on small projects with public packages (npm, Go, Cargo, a requirements file, NuGet central versions): the dry run listed what the run wrote and the second run found nothing; no lockfile, Maven, Gradle, LibMan or TUI in that run |
| Step 4 for bulk, a452011e to d0f77796 | `model.Settle`; 12 differences between `Ctrl+U` and `update` in 47 workspaces removed, one kept on purpose; `Ctrl+U` chooses and settles once per press | full checks at d0f77796; that binary ran `update --dry-run`, `update` and `update` again on small public-package projects (npm with a hold and React peers, Go, Cargo, a requirements file): same rows, second run found nothing |
| NuGet reading, 14561a38 to 105bb631 on the worker's branch, 98eb3cf9 on main | No false NU1010 when every `PackageVersion` is under a framework condition; a single-value `TargetFrameworks` is evaluated for its framework; `U` gives each framework's definition the newest it supports and writes every central entry of a multi-target project | full checks at 98eb3cf9; `dotnet restore` in a container restored both shapes that main refused or hid, and restored the file `U` wrote in the TUI; the per-framework newest version is covered by tests only |
| Built binary at e597d5e5, bulk updates | One scratch workspace of public packages: npm, pnpm and bun with lockfiles, Go with go.sum, Cargo with Cargo.lock, Maven with a shared property, Gradle with a catalog, LibMan | `update --dry-run` listed the rows `update` wrote and changed no file; a second `update` found nothing; in containers `npm ci`, `pnpm install --frozen-lockfile`, `bun install --frozen-lockfile`, `cargo metadata --locked`, `go build -mod=readonly` and `go mod tidy -diff` accepted the files, and Maven and Gradle resolved the new versions; `Ctrl+U` in the TUI on a fresh copy wrote the same bytes in all 14 files. Not run: NuGet here, Python lockfiles, yarn, LibMan restore |
| .agents/work/one-update-flow/nuget-cli-gap.md | What moving CLI NuGet onto the adapter takes | read-only worker; no restore |
| .agents/work/one-update-flow/update-paths.md | Every update, add and remove path at 89149d40, with a proposal for steps 3 and 4 | read-only worker; no test run; line references unchecked |

## Risks and unknowns
- Open: on a single `u` or `update PACKAGE` of a package that shares its version definition, should the one question list the sharers and move all to the newest version they all have? Recommended yes. The owner's answer also confirms or replaces 2026-12-28-shared-definitions, which is still the agent's choice.
- Open: which steps land before 2.0 stable. Recommended: 1 to 5 before, 6 after with the NuGet review. Until step 6, NuGet in CLI `update` stays on nested runs.
- Open: does the `stable` update target stay? Under it `u` and `Ctrl+U` write versions a project's platform may not use, which the goal argues against; `dotnet package update` writes the same, and `--update-target stable` is in v1.12.0's docs, so removing it breaks scripts. Under it `update PACKAGE` and `add` also pass another NuGet package's limit without a warning. Asked, not answered.
- Step 6 is sized at 1,300 to 1,900 lines added and 2,300 to 2,800 deleted, which its author says could be off by half. Owner answers it needs: what `skipped` counts, `add --version` with no source, `add` of a package already there, and whether one target without metadata fails the command.
- Decided by the supervisor from the group rule, 2026-12-28, not yet confirmed by the owner: in CLI `update` a group's manifests and its lockfile are one transaction, so a failed manifest write rolls the group back whole. Read-only guards do not join groups. When one group fails the others go on and the exit code stays `ExitWrite`. The TUI writes buffered and the CLI flushed, as before.
- In a batch a package that failed in one group is left out of later groups and keeps what earlier groups saved, so the result depends on group order (`TestBatchLeavesAFailedPackageOutOfLaterFiles`). A failed NuGet write still stops CLI `update` before the other ecosystems, until step 6.
- Decided by the supervisor for step 4, 2026-12-28, not yet confirmed by the owner: DECISIONS.md 2026-12-28-entry-counts-every-user and 2026-12-28-go-indirect-scope; a package a source did not answer for stays in every project in scope (2026-12-17-unchecked); unlinked projects with different registries each move to their own newest.
- Open, with the answer the work assumes until the owner says otherwise: `v` and `--version` write a version the sharers of a definition lack, with a warning; add or remove with some refusals stays as it is (the CLI refuses all, the TUI writes the rest).
- Decided by the supervisor for step 4's single half, 2026-12-28, not yet confirmed by the owner: `u`, `U` and `update PACKAGE` ask only when a declaration of another package moves or a pin or hold is crossed. Other projects' declarations of the same package on the entry written move along unasked, and when one caps the entry the lower version is written with one line saying why. A source that failed for one project leaves `update PACKAGE` with nothing written and exit 3.
