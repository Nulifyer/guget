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
- [ ] `Ctrl+A`, `a`, `A` and `--latest-stable` are gone from keys, flags, help, completion, docs and the skill; docs/upgrading.md names `v` and `--version` as the replacement.
- [ ] Every entry point (`u`, `U`, `v`, `Ctrl+U`, `update PACKAGE`, `update`, `add`, `remove`, a transitive fix) settles through one function into one move list; a test gives one fixture to the TUI and the CLI and gets the same versions.
- [ ] The question, the dry run, the log and the JSON read that move list; none computes its own.
- [ ] No status or warning asks for another press or another run: two edits of one file are planned together or are an error.
- [ ] A test shows that `update --dry-run` plans the bytes the real run writes.
- [ ] CLI `update` without a package plans once and writes through the planner `Ctrl+U` uses; the nested runs and the runtime fields that carry their state are gone.
- [ ] One write boundary in TUI and CLI: each group of projects that share a file is one transaction, manifests and lockfiles together.
- [ ] The CLI plans NuGet through `nuget.Adapter`; `cli_linked.go` and `settleSharedProperties` are gone.
- [ ] The full checks of [TESTING.md](../TESTING.md) pass, the built binary is run on a real project per ecosystem touched, and the NuGet review against v1.12.0 is repeated.

## Scope
In: guget/ update, add and remove planning and writing in TUI and CLI; `internal/model` settling; the update part of the adapter contract; docs and the skill for what changes.
Out: how adapters read registries (Assess); lockfile writers' own resolution; restore; the VS Code extension beyond wording that names a removed key or flag.

## Current state
Phase: steps 1 and 2 in work; the open questions below block step 4 at the earliest
Plan:
1. Remove `Ctrl+A`, `a`, `A` and `--latest-stable`, with their tests, docs and the code only they reach (`model.UnmetNeeds`, the unmet warnings).
2. Adapter contract: `UpdateVersion` plans on top of edits not yet written, as Go's `UpdateVersionAfter` does. `FollowUpdater`, the `Again` counts and `leaveConflicts` go.
3. One file planner, from `ecoUpdate.makeChanges` and `writeShownBatch`, used by TUI single, TUI bulk and CLI single; one write boundary.
4. One settle function in `internal/model` that returns the move list; single updates get the shared-definition rule.
5. CLI `update` plans once and writes through steps 3 and 4.
6. CLI NuGet through the adapter.
Dependencies: the owner's answers to the open questions below, before step 4; until then the recommended answers stand as assumptions.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks, and fast-forwards local main. Nothing is pushed or tagged without the owner's word.
Next action: review and integrate step 1 (the removal) and the adapter half of step 2 as the workers return them.

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| The flow has ten steps in three parts: read (load, assess, build rows), decide (request, choose, settle, move list, ask once), write (plan files in memory, write, report). A dry run stops before the write. | Owner, 2026-12-28: "I agree with the visual HTML flow you made" | this conversation; the page was not kept |
| Each group of projects that share a file is one transaction | Drawn so in the flow the owner agreed to | same |
| `Ctrl+A`, `a`, `A` and `--latest-stable` are removed everywhere. Past the update target, the user picks a version: `v`, `--version` | Owner, 2026-12-28: "we only every would want something that can actually build"; chose "Everywhere" | replaces 2026-12-09-latest-flags and the `a` half of 2026-12-06-u-is-the-main-path when step 1 merges |
| A newer stable version that an update will not take, because the project cannot use it, is still shown (the `⇑` marker, the Available column) | Owner, 2026-12-28: "we can continue to indicate when there is a newer stable version that we won't target automatically" | |
| The user can always pick any version by hand, and the picker keeps marking which versions are vulnerable or cannot be used | Owner, 2026-12-28: "users can always manually select whatever version and we will still properly indicate what version is vulnerable, incompatible, etc" | |
| The prerelease rule stays: a prerelease follows newer prereleases until a stable is newer; a stable reference stays on stable | Owner, 2026-12-28: "that can stay" | 2026-12-04-prerelease-rule |
| Workers do the coding; the supervising agent reviews and integrates | Owner, 2026-12-28: "use opus medium agents to go do the coding and such / you are the reviewer and supervisor" | |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| CLI `update` settles once, then runs `update PACKAGE` once per package; each plans and writes alone, and lockfiles are one more write at the end. State reaches the nested runs through 12 runtime fields | [inventory](one-update-flow/update-paths.md) section 3 | open; step 5 |
| `update --dry-run` merges edits planned from the files as loaded, where the real run plans each from what the last wrote | guget/cli_deferred_locks.go `changes` | open; step 5 |
| NuGet is planned twice: the TUI through the adapter and `internal/model`, the CLI through `PlanPackageMutation`, `cli_linked.go` and `settleSharedProperties`. The CLI already uses `nuget.Adapter` for needed packages, central entries no project references, and transitive fixes | inventory section 7 | open; step 6 |
| Adapters plan one declaration from the file on disk and the edits are merged as text; an overlap is handled in nine places, and eight texts ask for another press or run. None of the eight has a test | inventory sections 4 and 7 | open; step 2 |
| All seven adapters read the manifest inside `UpdateVersion`. Maven reads in four places and NuGet's `projectedit` does its own reads, so each of those has to read through the pending edits | inventory section 7 | in work; step 2 |
| Five adapters find the declaration by the text they loaded (Cargo, npm, Python, Maven, LibMan). On top of a pending edit that changed that text, the second plan would refuse as changed since it was read; only Go treats "already at this version" as done | inventory section 8, read and not run; guget/internal/ecosystem/gomod/edit.go | sent to the step 2 worker |
| `Ctrl+U` chooses versions three times and settles twice: for the question, for the run, and per project while writing | inventory section 1 | open; step 4 |
| The rules run in a different order per caller. A single `u` and `update PACKAGE` skip shared definitions; `v` and `--version` skip needed packages; CLI `update` outside NuGet starts from the listed rows, not from `ChooseUpdate`; add, remove, adopt and a transitive fix apply no settle rule | inventory section 1 | open; step 4 |
| The TUI and the CLI differ beyond the rules: a needed set that cannot all move (TUI refuses all, CLI has no check), a source question left unanswered (TUI asks, CLI warns and exits partial), add or remove with some refusals (TUI writes the rest, CLI refuses all), buffered writes in the TUI and flushed ones in the CLI | inventory section 6 | open; steps 3 to 5, owner questions below |
| Possible bugs, read and not run: a refused `u` or `Ctrl+U` forgets a waiting lockfile move; `Ctrl+U` never reads an update's `again`; read-only guards join write groups, so NuGet projects that share only a `NuGet.Config` become one transaction; after `v`, "press u again" names a key that writes the update target | inventory sections 2, 3 and 4 | not confirmed; steps 2b and 3 settle or remove each |
| `Ctrl+A` is not in v1.12.0's docs; `--latest-stable` is | `git grep` on tag v1.12.0 | removing the flag is a breaking change for the upgrade notes |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| .agents/work/one-update-flow/update-paths.md | Inventory of every update, add and remove path at 89149d40, with a proposal for the settle function and the file planner | read-only worker; `go build ./...` passed, no test run; the supervisor read it and checked none of its line references |

## Risks and unknowns
- Open: on a single `u` or `update PACKAGE` of a package that shares its version definition, should the one question list the sharers and move all to the newest version they all have? Recommended yes. The owner's answer also confirms or replaces 2026-12-28-shared-definitions, which is still the agent's choice.
- Open: which steps land before 2.0 stable. Recommended: 1 to 5 before, 6 after with the NuGet review. Until step 6, NuGet in CLI `update` stays on nested runs.
- Open: does the `stable` update target stay? Under it `u` and `Ctrl+U` write versions a project's platform may not use, which the goal argues against; `dotnet package update` writes the same. Not asked yet.
- Not read: `nuget.PlanPackageMutation` and what the adapter lacks for the CLI's evaluated mode; step 6's size is a guess until then.
- Assumed: NuGet's `JointUpdater` can go once edits are planned on top of each other. Reading `UpdateVersions` settles it.
- Open, from the inventory (each needs the owner or a supervisor ruling before the step named):
  - Step 3: do read-only guards, such as a shared `NuGet.Config`, join projects into one transaction? Recommended no: a guard is checked, never written.
  - Step 3: when a needed set spans two groups of files, must all groups write or none? Recommended yes, by planning the set as one group.
  - Step 3: flushed or buffered writes for both TUI and CLI? Recommended flushed.
  - Step 4: should `v` and `--version` refuse a version the packages sharing the definition do not all have? Recommended no: warn and write, since the user picked it.
  - Step 5: when one group fails in CLI `update`, do the others go on? Recommended yes, exit partial, as `Ctrl+U` does.
  - Step 5: add or remove with some refusals: write the rest or refuse everything? Recommended write the rest and exit partial, as the TUI does.
