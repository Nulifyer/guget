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
- [ ] Every entry point (`u`, `U`, `v`, `Ctrl+U`, `update PACKAGE`, `update`, `add`, `remove`, a transitive fix) settles through one function into one move list; a test gives one fixture to the TUI and the CLI and gets the same versions.
- [ ] The question, the dry run, the log and the JSON read that move list; none computes its own.
- [x] No status or warning asks for another press or another run: two edits of one file are planned together or are an error.
- [ ] A test shows that `update --dry-run` plans the bytes the real run writes.
- [ ] CLI `update` without a package plans once and writes through the planner `Ctrl+U` uses; the nested runs and the runtime fields that carry their state are gone.
- [ ] One write boundary in TUI and CLI: each group of projects that share a file is one transaction, manifests and lockfiles together.
- [ ] The CLI plans NuGet through `nuget.Adapter`; `cli_linked.go` and `settleSharedProperties` are gone.
- [ ] The full checks of [TESTING.md](../TESTING.md) pass, the built binary is run on a real project per ecosystem touched, and the NuGet review against v1.12.0 is repeated.

## Scope
In: guget/ update, add and remove planning and writing in TUI and CLI; `internal/model` settling; the update part of the adapter contract; docs and the skill for what changes.
Out: how adapters read registries (Assess); lockfile writers' own resolution; restore; the VS Code extension beyond wording that names a removed key or flag.

## Current state
Phase: steps 1 and 7 are on main, and step 2; steps 3 and 5 for the ecosystems other than NuGet are with a worker; the open questions below block step 4 at the earliest
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Done: adapter contract. `UpdateVersion`, `AddDependency`, `RemoveDependency`, `Override` and `OverrideFrameworks` take the pending edits and `filePlan` (guget/file_plan.go) plans them; `JointUpdater` stays and takes pending too: one definition at a time lowers a place already above its target (`TestUpdateVersionsLowersNoPlace`).
3. One file planner, from `ecoUpdate.makeChanges` and `writeShownBatch`, used by TUI single, TUI bulk and CLI single; one write boundary.
4. One settle function in `internal/model` that returns the move list; single updates get the shared-definition rule.
5. CLI `update` plans once and writes through steps 3 and 4.
6. CLI NuGet through the adapter, in the seven stages of the [NuGet report](one-update-flow/nuget-cli-gap.md) section 5; `list` and `show` move too, or `cli_linked.go` cannot go.
7. Done: B1 to B5 of that report are fixed, each with a test that failed first (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: the owner's answers to the open questions below, before step 4; until then the recommended answers stand as assumptions.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks of TESTING.md, and fast-forwards local main. Nothing is pushed.
Next action: review the worker's branch when it returns (CLI `update` through the shared batch; two review findings on NuGet central entries are with it), then step 4's bulk half.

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
| CLI `update` settles once, then runs `update PACKAGE` once per package; each plans and writes alone, and lockfiles are one more write at the end. State reaches the nested runs through 12 runtime fields | [inventory](one-update-flow/update-paths.md) section 3 | open; step 5 |
| `update --dry-run` plans from the files as loaded; the real run plans each edit from what the last wrote | guget/cli_deferred_locks.go `changes` | open; step 5 |
| NuGet's versions are chosen twice: the TUI through `internal/model`, the CLI through `cli_linked.go`, `settleSharedProperties` and `nugetMoveNeeds`; the file edit is shared. Routed through the adapter in a throwaway copy, 206 of 236 tests passed | NuGet report sections 2 to 4 | open; step 6 |
| `update --file` writes a shared property a package in another project cannot take. A limit in a linked project: `update --file` passes it unwarned, and `u` in one project's view offers to move that project, against 2026-12-10-one-project-scope | the step 7 worker's probes on 17ca34ff | open; step 4 |
| Transitive fixes in one run: two projects that need different versions of one shared override get the first, and the second is refused though the first also applies to it; a fix is chosen without resolving the graph again, so a refused parent update can fall through to an override an earlier fix made unneeded | `TestTransitiveFixThatConflictsWithAnotherIsRefused`; the second read in code, not run | open; step 4 |
| Add and remove on pending edits: a Cargo workspace root entry planned before its members is refused; a Python requirements file and its include both get the line; LibMan remove deletes a file another library still lists, as before; `ecosystem.PendingAt` needs identical declarations in file order, as callers pass them | the step 2 worker's report | open; none blocks |
| NuGet plans 100 projects with 20 packages in 1.29 s, 0.92 s before: each step reads the project again through the pending edits | the step 2 worker's measurement, not repeated | open; measure on a large solution before stable |
| `Ctrl+U` chooses versions three times and settles twice: for the question, for the run, and per project while writing | inventory section 1 | open; step 4 |
| The rules run in a different order per caller, and each entry point skips some: single updates skip shared definitions, `v` and `--version` skip needed packages, add, remove and a transitive fix apply none | inventory section 1 | open; step 4 |
| The TUI and the CLI differ beyond the rules: refusals, unanswered sources, partial add and remove, buffered against flushed writes | inventory section 6 | open; steps 3 to 5, owner questions below |
| A refused or failed `Ctrl+U` forgets a move waiting for `r`: `startShownUpdate` drops it before planning; single updates are fixed | probe by the worker; `TestARefusedUpdateKeepsTheWaitingMove` | open; with the batch work |
| With one shared `filePlan`, a Go module another update raises past its target has an empty change while `changeVersions` still names the version asked for, so its row can be wrong | probes on f8b11016 | open; step 5 |
| Conditional `PackageVersion` entries: a multi-target project whose entries are all under TargetFramework conditions gets a false NU1010 and is read-only; a single-value `TargetFrameworks` hides references under its condition; `U` gives a framework definition a lower version than it supports | the worker's probes at 070b5207, the last read only | open; before stable |
| Under the `stable` update target `Ctrl+U` and CLI `update` leave a package another one limits where it is, also when a lower version fits; `Offer.LatestCapped` has no reader | the step 1 worker's probe on 89149d40 and 9dde5393 | open; goes with the `stable` question |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| Step 1, e308e0b5 | The keys, the flag and the code only they reached are gone; 36 golden frames recorded again | full checks; goldens not read one by one; README demo recordings not checked for the old footer |
| Step 7, ddff1a57 to 17ca34ff | B1 to B5 fixed; CLI `update PACKAGE` exits 4 for a package that limits the new version until `--include-needed` | full checks; `list` and `show` for B3 not tested |
| Step 2, 9175babe to d1b3a24f | Updates, add, remove and transitive fixes plan on top of pending edits through `filePlan`; a conflict refuses with a reason; no text asks for another press or run | full checks at ef0b0c71; integration tests vetted, not run |
| Suspected bugs, d812c78e to 070b5207 | Refused single updates keep waiting moves; Gradle constraints are rewritten or refused, never doubled; each conditional central entry and each framework definition in an imported file updates on its own (`versionRef` is then numbered, `A #1`) | full checks on the rebased tip; integration tests vetted, not run |
| .agents/work/one-update-flow/nuget-cli-gap.md | What moving CLI NuGet onto the adapter takes | read-only worker; no restore |
| .agents/work/one-update-flow/update-paths.md | Every update, add and remove path at 89149d40, with a proposal for steps 3 and 4 | read-only worker; no test run; line references unchecked |

## Risks and unknowns
- Open: on a single `u` or `update PACKAGE` of a package that shares its version definition, should the one question list the sharers and move all to the newest version they all have? Recommended yes. The owner's answer also confirms or replaces 2026-12-28-shared-definitions, which is still the agent's choice.
- Open: which steps land before 2.0 stable. Recommended: 1 to 5 before, 6 after with the NuGet review. Until step 6, NuGet in CLI `update` stays on nested runs.
- Open: does the `stable` update target stay? Under it `u` and `Ctrl+U` write versions a project's platform may not use, which the goal argues against; `dotnet package update` writes the same, and `--update-target stable` is in v1.12.0's docs, so removing it breaks scripts. Under it `update PACKAGE` and `add` also pass another NuGet package's limit without a warning. Asked, not answered.
- Step 6 is sized at 1,300 to 1,900 lines added and 2,300 to 2,800 deleted, which its author says could be off by half. Owner answers it needs: what `skipped` counts, `add --version` with no source, `add` of a package already there, and whether one target without metadata fails the command.
- Decided by the supervisor from the group rule, 2026-12-28: in CLI `update` a group's manifests and its lockfile are one transaction, so a failed manifest write rolls the group back whole and an interrupt leaves no written manifest without its lockfile; three tests in cli_update_all_locks_test.go change with it.
- Open, from the inventory section 9, with the recommended answer the work assumes until the owner says otherwise:
  - Step 3: read-only guards such as a shared `NuGet.Config` do not join projects into one transaction; a needed set that spans groups writes all or none; TUI and CLI both write flushed.
  - Step 4: `v` and `--version` write a version the sharers of a definition lack, with a warning.
  - Step 5: when one group fails in CLI `update` the others go on and the exit code stays the write failure's; add or remove with some refusals writes the rest and exits partial.
