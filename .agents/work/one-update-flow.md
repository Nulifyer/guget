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
Phase: steps 1 and 7 and the adapter half of step 2 are on main; the caller half of step 2, for updates, is with a worker; the open questions below block step 4 at the earliest
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Adapter contract: `UpdateVersion` plans on top of edits not yet written. Done in the adapters as `ecosystem.PendingUpdater`. Left: the callers use it, then `FollowUpdater`, `JointUpdater`, the `Again` counts and `leaveConflicts` go, and `UpdateVersionWith` becomes `UpdateVersion`.
3. One file planner, from `ecoUpdate.makeChanges` and `writeShownBatch`, used by TUI single, TUI bulk and CLI single; one write boundary.
4. One settle function in `internal/model` that returns the move list; single updates get the shared-definition rule.
5. CLI `update` plans once and writes through steps 3 and 4.
6. CLI NuGet through the adapter, in the seven stages of the [NuGet report](one-update-flow/nuget-cli-gap.md) section 5; `list` and `show` move too, or `cli_linked.go` cannot go.
7. Done: B1 to B5 of that report are fixed, each with a test that failed first (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: the owner's answers to the open questions below, before step 4; until then the recommended answers stand as assumptions.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks, and fast-forwards local main. Nothing is pushed or tagged without the owner's word.
Next action: review the update paths' switch to planning on top of pending edits when its worker returns; then the same for add, remove and transitive fixes, then step 3's one write boundary.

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
| NuGet's versions are chosen twice: the TUI through `internal/model`, the CLI through `cli_linked.go`, `settleSharedProperties` and `nugetMoveNeeds`. The file edit is shared (`PlanPackageMutation`), neither path runs MSBuild, and CLI bulk already calls `model.SettleBulk`. Routed through the adapter in a throwaway copy, 206 of 236 tests passed | NuGet report sections 2 to 4 | open; step 6 |
| `update --file` writes a shared property although a package in another project cannot take the version; `Ctrl+U` no longer does. A limit in a linked project: `update --file` passes it without a warning, and `u` in one project's view offers to move that project, against 2026-12-10-one-project-scope | the step 7 worker's probes on 17ca34ff; guget/upper_limit_test.go pins the `--file` result | open; step 4 |
| Adapters plan one declaration from the file on disk and the edits are merged as text; an overlap is handled in nine places, and eight texts ask for another press or run. None of the eight has a test | inventory sections 4 and 7 | open; step 2 |
| Every adapter plans an update on top of pending edits and writes the bytes that writing one update and then the other gives | guget/internal/ecosystem/conformance_pending_test.go, nuget/pending_test.go | done; 9175babe, 1e95c8fd |
| What the callers of `UpdateVersionWith` must handle: lockfile-only moves ignore pending; "same version" means same text; a dynamic Gradle version that stays leaves no trace; unlike `UpdateVersions` it lowers a NuGet definition and refuses one already at its version | the step 2 worker's report, read against the diff | open; step 2 callers |
| `Ctrl+U` chooses versions three times and settles twice: for the question, for the run, and per project while writing | inventory section 1 | open; step 4 |
| The rules run in a different order per caller, and each entry point skips some: single updates skip shared definitions, `v` and `--version` skip needed packages, add, remove and a transitive fix apply none | inventory section 1 | open; step 4 |
| The TUI and the CLI differ beyond the rules: refusals, unanswered sources, partial add and remove, buffered against flushed writes | inventory section 6 | open; steps 3 to 5, owner questions below |
| Four possible bugs, read and not run, among them a refused `u` that forgets a waiting lockfile move | inventory sections 2, 3 and 4 | not confirmed; the step 2 callers and step 3 settle or remove each |
| `Offer.LatestCapped` has no reader outside tests since the removal. Under the `stable` update target `Ctrl+U` and CLI `update` leave a package another one limits where it is, also when a lower version fits; base did the same | the step 1 worker's probe on 89149d40 and 9dde5393 | open; goes with the `stable` question |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| guget/ TUI, CLI, `internal/model`, docs/, skills/guget, vscode-guget/README.md | The keys, the flag and the code only they reached are gone; 36 golden frames recorded again; docs/upgrading.md names the replacements | supervisor read the source and doc diff, not each golden; gofmt, vets and `go test -race ./...` pass at e308e0b5's content; the README demo recordings were not checked for the old footer |
| guget/cli_update_needed.go, cli_linked.go, cli_ecosystem_ops.go, cli_assessment.go, tui_update_shown.go, internal/model/shared.go | B1 to B5 fixed; CLI `update PACKAGE` now exits 4 for a package that limits the new version until `--include-needed`; `model.WithSharers` is new | supervisor read the diff and the B1 and B5 tests; gofmt, vets and `go test -race ./...` pass at 17ca34ff; `list` and `show` for B3 not tested |
| guget/internal/ecosystem, guget/internal/edit | `PendingUpdater.UpdateVersionWith` in all seven adapters, `edit.ReadAfter`, `PendingConflictError`; nothing calls it yet | supervisor read the diff; gofmt, vets and `go test -race ./...` pass at 3b68d556 |
| .agents/work/one-update-flow/nuget-cli-gap.md | What moving CLI NuGet onto the adapter takes, with B1 to B5 | read-only worker; its routed copy ran 236 tests, no restore; four of its runs asked nuget.org for two fixture names |
| .agents/work/one-update-flow/update-paths.md | Inventory of every update, add and remove path at 89149d40, with a proposal for steps 3 and 4 | read-only worker; no test run; its line references are unchecked |

## Risks and unknowns
- Open: on a single `u` or `update PACKAGE` of a package that shares its version definition, should the one question list the sharers and move all to the newest version they all have? Recommended yes. The owner's answer also confirms or replaces 2026-12-28-shared-definitions, which is still the agent's choice.
- Open: which steps land before 2.0 stable. Recommended: 1 to 5 before, 6 after with the NuGet review. Until step 6, NuGet in CLI `update` stays on nested runs.
- Open: does the `stable` update target stay? Under it `u` and `Ctrl+U` write versions a project's platform may not use, which the goal argues against; `dotnet package update` writes the same, and `--update-target stable` is in v1.12.0's docs, so removing it breaks scripts. Under it `update PACKAGE` and `add` also pass another NuGet package's limit without a warning. Asked, not answered.
- Step 6 is sized at 1,300 to 1,900 lines added and 2,300 to 2,800 deleted, which its author says could be off by half. Owner answers it needs: what `skipped` counts, `add --version` with no source, `add` of a package already there, and whether one target without metadata fails the command.
- `JointUpdater` can go for the bytes in the cases tested; conditional `PackageVersion` entries were not compared.
- Open, from the inventory section 9, with the recommended answer the work assumes until the owner says otherwise:
  - Step 3: read-only guards such as a shared `NuGet.Config` do not join projects into one transaction; a needed set that spans groups writes all or none; TUI and CLI both write flushed.
  - Step 4: `v` and `--version` write a version the sharers of a definition lack, with a warning.
  - Step 5: when one group fails in CLI `update` the others go on and the exit is partial; add or remove with some refusals writes the rest and exits partial.
