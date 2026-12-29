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
- [x] Every entry point (`u`, `U`, `v`, `Ctrl+U`, `update PACKAGE`, `update`) settles through `model.Settle` into one move list; one fixture given to the TUI and the CLI gets the same versions (`bulk_same_versions_test.go`, `single_same_versions_test.go`, NuGet included). Add, remove and a transitive fix choose no version to settle.
- [x] The question, the dry run, the log and the JSON read that move list; none computes its own. `list` gives the version `update PACKAGE` writes, for NuGet too (`TestListTargetsWhatUpdateWrites`).
- [x] No status or warning asks for another press or another run: two edits of one file are planned together or are an error.
- [x] `update --dry-run` plans the bytes the real run writes, lock files included (`TestNuGetBatchWritesWhatItsDryRunPlans` and the other ecosystems' test).
- [x] CLI `update` without a package plans once and writes through the planner `Ctrl+U` uses; the nested runs and their runtime fields are gone.
- [x] One write boundary in TUI and CLI: each group of projects that share a file is one transaction, manifests and lockfiles together; a single update is one transaction.
- [x] The CLI plans and lists NuGet through `nuget.Adapter`; the CLI's own choosing (`packageAssessor`, `linkedChoices`, `settleSharedProperties`, `capReader`) is gone. `cli_list_nuget.go` only maps a declaration's row to `list`'s row per target framework.
- [ ] The full checks of [TESTING.md](../TESTING.md) pass, the built binary is run on a real project per ecosystem touched, and the NuGet review against v1.12.0 is repeated.

## Scope
In: guget/ update, add and remove planning and writing in TUI and CLI; `internal/model` settling; the update part of the adapter contract; docs and the skill for what changes.
Out: how adapters read registries (Assess); lockfile writers' own resolution; restore; the VS Code extension beyond wording that names a removed key or flag.

## Current state
Phase: every command of every ecosystem is on the shared path on local main (step 6 done 2026-12-29); what is left is the open findings below, the rest of the differences list, and final acceptance, before 2.0 stable
Plan:
1. Done: `Ctrl+A`, `a`, `A` and `--latest-stable` are removed (e308e0b5).
2. Done: adapter contract. `UpdateVersion`, `AddDependency`, `RemoveDependency`, `Override` and `OverrideFrameworks` take the pending edits and `filePlan` (guget/file_plan.go) plans them; `JointUpdater` stays (`TestUpdateVersionsLowersNoPlace`).
3. Done: `writeUpdateBatch` (guget/update_batch.go) plans every package once on one `filePlan` and writes each group of projects that share a written file or a lockfile as one transaction; a nil apply is the dry run. `Ctrl+U` and CLI `update` (`updateTogether`, guget/cli_update_together.go) both call it, for NuGet too.
4. Done: `model.Settle` (guget/internal/model/settle.go) returns one move per declaration with the reason it stays; `SettleRequest.Needs` says whether a move that needs another package is held back (`Ctrl+U`, `update`), takes it along (`u`, `U`, `update PACKAGE`), or is written as picked (`v`, `--version`). guget/ecosystem_settle.go adapts it for every caller.
5. Done: CLI `update` settles every ecosystem together (`settleOutdated`, `settleEcoUpdate` in guget/cli_update_settle.go).
6. Done: CLI NuGet through the adapter: `add`, `remove`, `update PACKAGE`, `update`, `list` and `show --versions`. Where the two paths differed the shared path's behaviour won (DECISIONS.md 2026-12-28-two-interfaces), and docs/upgrading.md names each change from v1.12.0 in "Update", "Add and remove" and "List and show".
7. Done: B1 to B5 of the [NuGet report](one-update-flow/nuget-cli-gap.md) are fixed (ddff1a57, 5db8e664, ea104955, 97c75c34, 17ca34ff).
Dependencies: none.
Integration: workers (Opus, medium effort) build each step in a worktree; the supervisor reviews, runs the full checks of TESTING.md, and fast-forwards local main. Nothing is pushed.
Next action: review three workers started 2026-12-29 from 2d0ea651: differences rows 7, 10 to 13, 15 and 16 (sections, the add default, targets' registries); rows and bulk updates reading undeclared needs before they choose; Go planning a bulk update without one zip at a time. Then the owner's open decisions (Risks), the other findings marked before stable, and final acceptance (built binary per ecosystem, the NuGet review against v1.12.0, integration-tagged tests in a container).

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
| Transitive fixes in one run: of two projects that need different versions of one shared override the second is refused though the first applies to it; a refused parent update can fall through to an override an earlier fix made unneeded | `TestTransitiveFixThatConflictsWithAnotherIsRefused`; the second read, not run | open; step 4 |
| Add and remove on pending edits: a Cargo workspace root entry planned before its members is refused; a Python requirements file and its include both get the line; `ecosystem.PendingAt` needs identical declarations in file order | the step 2 worker's report | open; none blocks |
| NuGet plans 100 projects with 20 packages in 1.29 s, 0.92 s before: each step reads the project again through the pending edits | the step 2 worker's measurement, not repeated | open; measure on a large solution before stable |
| For NuGet `u` reads some dependencies only after the key press, so it can write lower than the row shows; a read-only row still shows its own target; one slow registry delays every row's settled version; when one of several sources failed for a user outside a single update's scope the TUI writes without a word (the CLI warns); some reasons still end in a bare manifest name | the rows and settle workers; partly read only | open; before stable |
| With 300 projects an All Projects rows rebuild takes about 0.4 s on the event loop and a detail draw about 50 ms, both before this work too | `TestSettledRowTimes`, `TestDetailDrawTimes` | open; measure on a real solution before stable |
| An entry no project references, whose package the feed lacks, keeps the packages on its property from updating | a worker's one-off probe on 8fdb4c92; no committed test | open; before stable |
| Planning a Go update read each target's zip in turn to see what `go get` would add (`rootImports`; `hashOf` is never reached). Since ee75f569 it reads none when no requirement rises and `go.mod` names every module of the graph, and `go.sum` writes read 16 at once: 320 modules at 20 ms take 3.5 s without `go.sum` (10.0 s before) and 5.0 s with one (11.4 s). Open: a graph with one module `go.mod` lacks still reads zips one at a time (11.0 s); the planner must hand the adapter every target first. Rejected: `h1:` from the checksum database, since every kept zip hash is of a tree package loading opens | `TestIndirectUpdateTimes`, `TestSkippedImportsAddNothing`, `TestUpdatesReadZipsSideBySide` | partly fixed; rest open, before stable |
| `U` past a range with an upper bound depends on the row it is pressed on: refused from the project with the range, written for the other project from that one's row | the rows 1 to 5 worker's report, 2026-12-28; no test | open; before stable |
| `update --include-pinned` without a package takes `~1.0.0` to `~2.0.0` while `update PACKAGE --include-pinned` and `u` write `~1.0.4` | the rows 1 to 5 worker's report; `settleOnce` picks `UpdatePastHolds` | open; the owner decides. A hold with no form to go past stays inside itself in bulk since 59a23118 (`Row.BoundHold`), with one warning and exit 0 |
| The version picker marks an unlisted NuGet version and a Go `+incompatible` one with `~`, whose legend reads `~ depr`; the TUI's add default ignores limits of installed packages and does not check every target's sources; `AddDependency` never calls `sharedOwnerProblem` (the CLI's `AddProblem` covers it) | the same worker; the last three from the code, not run | open; before stable |
| `SearchNote` names pkg.go.dev also for a Go search only the proxies answered, in the CLI and the TUI | the small-differences worker, from the code | open; none blocks |
| Eleven main-package tests have no fake for a public registry they would ask (npm, crates.io, the Go proxy, PyPI, Maven Central); `refusePublicHosts` (guget/main_test.go) now fails the connection and they pass. Integration builds, child processes and other packages' tests are not guarded | the same worker ran each test with loopback only | open; give them fakes gradually |
| Every update of some projects says what a linked project now needs (`Top: Base 1.0.0 in App.csproj needs >=2.0.0`): `u`, `v`, `Ctrl+U`, `update PACKAGE`, `--version`, `update --file` (`Settlement.Passed`; 62fd899f, 2f0a1a1c). A bulk update names each read-only reason once and each held package once with `and N other projects` (ca4de67e, 9a3951b1), and a registry package whose version cannot be read is `not checked` with its reason (c9a24942; an npm `latest` tag without a lockfile gets that line too). Open: `Ctrl+U` with nothing to move logs no reason for what is held; the `linked projects stay lower:` log line names every project; `U`'s capped count includes packages that still move | `bulk_exceptions_test.go`, `nuget_linked_needs_test.go`; built binary, where restore failed with NU1605 as warned | fixed but for the three open points; none blocks |
| NuGet `update PACKAGE` on the shared path says less than the old path in four cases: a bounded range that passes over a newer version, a central version with no newer version common to its projects, a float beside a project that can move under `--include-pinned` (the float stays), and several `--file` targets of which one lacks the package (exit 4, was exit 0 for the rest) | the stage 4 worker's table of undecided differences | open; read each in the NuGet review against v1.12.0 |
| Under the `stable` update target a package another one limits stays where it is, also when a lower version fits; `Offer.LatestCapped` has no reader | the step 1 worker's probe; left so on purpose in 3665bb4e | open; goes with the `stable` question |
| A capped note names the limiting package's installed version also when that package moves in the same run, in `Ctrl+U`'s log and the CLI; npm already names the version after the run. NuGet's `Limits` and PyPI must answer for planned versions first, more than 60 lines | the stage 5 and bulk-exceptions workers | open; none blocks |
| `UpdateOptions.Exact` is set by `updateOne` and seems to change nothing there; `deadcode` reports about 90 functions unreachable from before this work | the last two workers, from the code | open; none blocks |
| A central version no project references is listed and updated only under `CentralPackageTransitivePinningEnabled`, where it pins; without it the entry stays as it is, on the old path too | built binary on a scratch workspace | open; none blocks |
| `update --all` can write D 2.0.0 when D needs E and E needs an A no source has, because E is not read when A moves in the same run; `update D --all` refuses it (exit 4) | the list worker's probe; no committed test | open; before stable |
| `show --versions` leaves out unlisted and yanked versions (`listedVersions`, since d2ea682c) while the TUI's picker shows them marked; the shared failed-source warning has no hint what to do next and can show a URL for a source's name; `ecosystem.PublishedVersion` has no deprecation reasons, alternate package or source per version, so `nuget/listed.go` adds `VersionFacts` and `VersionSource` | built binary on a scratch workspace; the list worker's report | open; the first two are the owner's to weigh |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| Steps 1 to 5 and 7: e308e0b5 to 17ca34ff, a452011e to ebc34b00 | The keys and the flag are gone; every edit plans on pending edits (`filePlan`); one batch writer; `model.Settle` for bulk and single updates; a row offers the version `u` writes; B1 to B5 fixed | full checks on each; `BenchmarkSettle` (200 projects, 40 entries) about 120 ms uncapped, 320 ms capped |
| NuGet reading: 3c1adc93 to 6bb4eb9e | An imported file lists each framework entry once; no false NU1010; a framework's version from a property is the property's entry | full checks; `dotnet restore` in a container agreed |
| Differences list rows 1 to 5, 8, 21, 23, 24: efa31489 to 577e904c, e0a34f21 to 242ca39e | CLI `update` takes `Ctrl+U`'s scope; `list` gives what `update PACKAGE` writes; `updateOne` decides for `u`, `U`, `v` and `update PACKAGE`; restore notices and the Go search note in both interfaces | full checks; built binaries on scratch Go, npm and Cargo projects. The y/n questions were not run on a terminal |
| Step 6: e3b6163c to 5332485a (add, remove), ae6c1283 to 9ec6be97 (`update PACKAGE`), 4e6e10f1 to 9356ec6e (`update`), 37529ab0 to 2d31b6b0 (`list`, `show`) | NuGet on the shared planners, settle, batch and rows; about 5,700 lines of the old path deleted; docs/upgrading.md compares each change with v1.12.0 | full checks at each tip; built binaries on scratch .NET workspaces of public packages at each stage: old and new wrote the same project and lock files, `dotnet restore` (and `--locked-mode`) in a container accepted them, `list` JSON was unchanged |
| Exceptions: 62fd899f to 4be7da4f, 1a1b45f9 to c9a24942 | Linked needs said after every update of some projects; a conditional property with one definition is editable; `GlobalPackageReference` removal; a hold with no form past it stays inside in bulk; one line per read-only reason and per held package | full checks; built binaries on scratch .NET, npm, Cargo and Go workspaces |
| Go zips, ee75f569, a543ef29; tests, b1585e8a | Planning skips zips that cannot change `go.mod`; `dotnet` runs only under the integration tag | full checks; old and new wrote the same `go.mod` and `go.sum`, `go build` passed in a container |
| Built binary across ecosystems, e597d5e5 and cf627ae4 | npm, pnpm, bun, Go, Cargo with lockfiles, Maven, Gradle, LibMan in one scratch workspace | each lockfile's own tool accepted it in a container. Not run since: Python lockfiles, yarn, LibMan restore, integration-tagged tests |
| .agents/work/one-update-flow/nuget-cli-gap.md, update-paths.md, tui-cli-differences.md | What step 6 took; every update path at 89149d40; where TUI and CLI differed at 0b411e67 | read-only workers; line references unchecked |

## Risks and unknowns
- The [differences list](one-update-flow/tui-cli-differences.md) has 25 places outside the CLI's NuGet path where the TUI and the CLI differed at 0b411e67; rows 1 to 5, 8, 21, 23 and 24 are fixed. Rows 6 (`--version` writes a version no registry has), 20 (plain `restore` knows no earlier edits) and 22 (the TUI has no key to apply a transitive fix) need the owner's word, as does row 5 without a terminal (the CLI writes, warns and exits 7 where every other question exits 4).
- The owner confirmed the 2026-12-28 decisions on 2026-12-28 and noted that `update PACKAGE` may ask y/n instead of needing `--include-needed`: it does on a terminal (`confirmNeeded`, `canAsk` in guget/cli_scope.go; read, not run), and exits 4 with the data only when nobody can answer.
- Open: the definitions of the update-target names (DECISIONS.md 2026-12-28-update-target-names). Today: `compatible-stable`, `compatible` (prereleases count), `stable` (ignores what the project can use). A proposal is with the owner.
- Decided by the supervisor from the group rule, 2026-12-28, not yet confirmed by the owner: in CLI `update` a group's manifests and its lockfile are one transaction, so a failed manifest write rolls the group back whole. Read-only guards do not join groups. When one group fails the others go on and the exit code stays `ExitWrite`. The TUI writes buffered and the CLI flushed, as before.
- In a batch a package that failed in one group is left out of later groups and keeps what earlier groups saved, so the result depends on group order (`TestBatchLeavesAFailedPackageOutOfLaterFiles`).
- Decided by the supervisor for step 4, 2026-12-28, not yet confirmed by the owner: a package a source did not answer for stays in every project in scope (2026-12-17-unchecked); unlinked projects with different registries each move to their own newest.
- `Ctrl+U`, `u` and `U` settle on the TUI's event loop, once per press and once more after each read: about 0.1 to 0.35 s at 200 projects in `BenchmarkSettle`. Not measured on a real large solution.
