# What stands between the CLI's NuGet path and `nuget.Adapter`

Code read at `89149d40`. `guget/` has no change between that commit and `adaafc44`. Paths are relative to `guget/` unless they start with `.agents`. `--latest-stable`, `a`, `A` and `Ctrl+A` are left out.

## Short answer

The CLI and the adapter already share the part that edits files. Both call `nuget.PlanPackageMutation`, and neither runs MSBuild. The two paths differ in how they choose versions, what they say about the choice, and how they write plan rows and lockfiles.

I routed the CLI's NuGet commands through `nuget.Adapter` and the other ecosystems' planners in a throwaway copy, about 80 lines. Of the 236 tests in the files that cover this path, 206 passed and 30 failed. Most failures are missing notes, plan rows, lockfile steps, or `add` rules. A few are different versions.

The chosen versions agree closely for `update` without a package. In 4,000 random workspaces, the CLI and `Ctrl+U` wrote different files in 6. For `update PACKAGE` they differ more often, and there the CLI is usually the one that is wrong.

I would do the move after 2.0 stable, and fix the bugs in the next section before it.

## Bugs that ship today, found on the way

None of these needs the move. Commands and output are in section 3.

| # | Where | What happens | Cause |
| --- | --- | --- | --- |
| B1 | CLI `update A` | An installed package C allows only `A < 2.0.0`. The CLI writes A 2.0.0 with no question and no warning. The TUI asks to move C too. | `nugetMoveNeeds` (cli_update_needed.go:395) checks only what the new version needs. It decides whether `planNuGetNeeded` looks any further (:265). |
| B2 | CLI `update C`, project with two target frameworks | C 2.0.0 needs a newer A. The CLI writes C alone and warns that restore fails. `--include-needed` does not help. With one framework it asks correctly. | Inferred from code: the planner passes a view per framework, so `written` carries frameworks (cli_mutation.go:603-611). `readBy` (cli_update_needed.go:424) then wants a `Condition` that an undivided reference does not have, and the result is "not known". |
| B3 | CLI `update`, two NuGet sources | A transitive central pin is skipped, so the package that needs it stays too. With one source both move. | `ecoListRowOf` treats an empty `Source` as local (cli_ecosystem_ops.go:409). The adapter leaves it empty when several sources qualify and sets `Remote` (adapter.go:483-486). `model.FromRegistry` (internal/model/versions.go:28) tests both. |
| B4 | CLI `update`, linked project with a definition per framework | One framework's definition stays behind the linked projects. | `linkedChoices` keeps one version per project file, not per definition (cli_linked.go:56, and the `chosen` map in :249-395). |
| B5 | TUI `Ctrl+U`, property shared by A and C | C 2.0.0 needs A 3.0.0, which does not exist. The TUI sets the property to 2.0.0 for both. The CLI leaves both and says why. | Not traced. The CLI holds the group when one sharer stays (cli_update_shared.go:258). `model.SettleShared` holds it only when a package could not be checked or has no common version (internal/model/shared.go:79). |

I did not run a restore, so I have not shown which of these make `dotnet restore` fail. For B1, NuGet reports a direct reference outside a dependency's range as warning NU1608 as far as I know, not an error.

## 1. The CLI's NuGet path today

Every verb starts in `runMutation` (cli_mutation.go:123): load the workspace (:147), then `routeMutation` (:151, cli_ecosystem_update.go:696). NuGet comes back as `mutationRoute{nugetFiles: &rest}` (cli_ecosystem_update.go:824). Every verb ends in `applyMutation` (cli_mutation.go:199).

### `update PACKAGE`

All in `planNuGetMutation` (cli_mutation.go:347) unless named.

1. `mutationTargets` :358 picks the projects.
2. `nuget.SharedOwnersFor` :375 finds files shared by projects with different sources.
3. `fetchCLIMetadata` :398 (cli_assessment.go:172), `withLimits` :405, `withCompanions` :406.
4. Refuse with exit 3 if any target has no metadata, :488-495.
5. `latestVersionSelector` :499, then `linkedVersions` :508 (cli_linked.go:33), then the shared file's common versions :525-554, then holds :563-594.
6. `nuget.PlanPackageMutation` :621 plans the edits and the rows.
7. `readIndirect` :639 and `planNuGetNeeded` :649. The second one already uses `nuget.Adapter` and `model.Together`.
8. `confirmNeeded` :660, `edit.Merge` :663.
9. Warnings: `behindLinkedWarning` :680, `linkedNeedsWarnings` :686, `needsWarnings` :693, `cappedMoveNotes` :720.
10. `nugetLockfilesBehind` :728 and `writeNuGetLockfiles` :744.
11. Paths for display :771, `planNuGetRestore` :782.

With `--version`, steps 3 to 5 and 7 fall away. Nothing is fetched unless a shared file spans several source scopes.

A central entry that no project references already goes through the adapter: `centralEntries` (cli_ecosystem_update.go:644) and `planEcoUpdateCommand` (:26). So does a transitive fix.

### `update` without a package

`runUpdateOutdated` (cli_update_outdated.go:200):

1. `loadCLINuGetPins` :311, `fetchCLIMetadata` :349, `withLimits` :356, `withCompanions` :357.
2. `latestVersionSelector` and `linkedVersions` per package :426-430, one candidate per definition with `nuget.DeclarationViews` :437.
3. `pinMove` for central pins :518.
4. `settleSharedProperties` :523 (cli_update_shared.go:159), `readIndirect` :526.
5. `settleNuGetBulk` :548, which feeds `model.SettleBulk` (:1147).
6. `cappedMoveNotes` :555, `behindLinkedBulkWarnings` :557.
7. One nested `update PACKAGE` per package and version, `runOnce` :707-745 and `run` :748-789.
8. `writeDeferredLocks` :794 writes the lockfiles once.

### `add`

`routeAdd` (cli_ecosystem_manage.go:22), then `planNuGetMutation`: `SharedAddOwners` :377, `withAddLimits` :416, `chooseAddVersion` :446 (cli_update_outdated.go:38), `SharedOwnerVersionProblem` :459, `PlanPackageMutation` :621, then lockfiles and restore as above.

### `remove`

`confirmRemoval` (cli_scope.go:323), then `planNuGetMutation`: `mutationTargets` :358, `PlanPackageMutation` :621, lockfiles, restore.

## 2. Gap table

"Eco planner" is `planEcoUpdateCommand`, `planEcoAddCommand` or `planEcoRemoveCommand`: what the CLI uses for every other ecosystem, and what NuGet would move onto.

| Area | Does the adapter path have it? | What to add, and where |
| --- | --- | --- |
| Evaluated ownership | Yes. There is no evaluated mode. version_sites.go:22 says an update "never runs MSBuild". `grep -rnE '"msbuild"\|Options\.Runner\|Runner:'` over non-test Go gives 3 hits: a comment, a property name, and the test-only package `msbuildtest`. | Nothing. Remove the stale comments: cli_mutation.go:333-337, cli_ecosystem_ops.go:21, internal/ecosystem/nuget/package_manager.go:508-510. |
| SDK projects and references an SDK adds | Yes. Same refusals inside `PlanPackageMutation` (package_mutations.go:97), and `UpdateSupport` (adapter.go:591). | The wording differs. The planner says "A is read-only here: ..." where NuGet's text named the cause (nuget_update_shapes_test.go:350). |
| Per-framework definitions | Yes, and better than the CLI. `references` (adapter.go:508) gives one dependency per definition, `UpdateVersions` (:828) writes them together. | Nothing. B4 goes away. |
| Central package files, `VersionOverride` | Yes (adapter.go:531 on). Case R14 is identical. | Nothing for the edit. See plan rows. |
| Transitive pins | Yes. `PinsFor` in `importedProject` (adapter.go:326). | Fix `ecoListRowOf` first (B3), or every row with two sources loses its assessment. |
| `GlobalPackageReference` | Yes. Update (R12) and the refusal to remove (R11) are identical. | Nothing. |
| A shared file's common versions | Yes. `Assess` intersects the sources of every sharer (assess.go:46), and `sharedOwnerProblem` (adapter.go:704) checks the version again. | The "left unchanged" warning that names the projects. Partial success (exit 7) when one consumer's source fails, where the eco planner gave exit 3. In `planEcoUpdateCommand`. |
| Shared file check for `add` | Partly. `AddDependency` (package_manager.go:511) does not call `sharedOwnerProblem`. The eco planner checks that each target's own sources have the version. | A test expects the "not available from the NuGet sources of ..." refusal with exit 4. The eco planner gives exit 3. |
| Source mapping per project | Yes (`scopedMetadata`, assess.go:290). | Nothing. |
| Exact pins, `--include-pinned` | Yes (cli_ecosystem_update.go:160-182, 303-323). | Nothing. |
| Holds and bounded ranges | Partly. One bounded range that cannot be rewritten makes the eco planner refuse the whole command (R8). NuGet's path writes the rest and warns. | Leave that declaration, warn, go on. In `holdRefusal`'s caller. |
| Linked projects | Yes for the choice (`refTargets`, internal/model/linked.go:33). No for what the CLI says. `grep -c 'up\.linked\|up\.capped' cli_ecosystem_update.go` gives 0. | The "linked projects share" and "stays at" notes. With the next row, these explain 8 of the 30 failing tests. |
| Warnings about linked projects left lower | No. `grep -c 'LeftBehind\|behindNote\|behindLinked' cli_ecosystem_update.go` gives 0. | Use `model.LeftBehind` (internal/model/behind.go:26) with CLI wording. |
| Which projects may move too | Partly. `neededScope` (cli_update_needed.go:201) leaves out a project linked only by ProjectReference. The routed copy refused where the TUI moved that project. | Add linked projects to `neededScope`. |
| Limits and companions | Yes: `Limits` (blockers.go:83), `Companions` (companions_adapter.go:61). | The note for `update PACKAGE` that says why a package stops. `ecoLimitNotes` (cli_update_outdated.go:1384) runs only without a package. `cappedMoveNotes` (cli_limits.go:532) judges limits after the run's own moves, and `ecoLimitNotes` before them. |
| Indirect needs | Yes (`ReadForUpdate`, companions_adapter.go:167; `readNeeded`, cli_update_needed.go:367). | Nothing for the choice. The read count is the same. TestDependenciesAreReadOnlyForAnUpdate fails only on the missing "kept at 10.0.0" note (nuget_dropped_test.go:243). |
| Plan rows: property | No. `grep -c 'Property\|SharedWith'` gives 0 in both cli_ecosystem_update.go and ecosystem_manager.go. The adapter drops the rows it gets (`plan, _, _, err`, adapter.go:814). | "update property", `property` and `sharedWith` (R13). Build them from `Dependency.Via` and the other users of the property. |
| Plan rows: central add | No. The planner writes "add reference" for the central file and puts a version on every row (R10). | "add central version". In `planEcoAddFrom` (ecosystem_manager.go:171). |
| Plan rows: guard files | No. `addTo` (ecosystem_manager.go:120 on) makes a row for each file it only checks. NuGet adds then listed `NuGet.Config`. | Skip `ReadOnly` changes, as `planEcoUpdateCommand` already does. |
| `skipped` | Different. NuGet counts pins. The eco planner adds unchanged ones (cli_ecosystem_update.go:324). R9 gives 1 against 2. | Pick one meaning. The JSON contract is at stake. |
| Path display | No. `grep -c 'CanonicalPath\|pathDisplay'` gives 0 in the three eco planner files. | Apply `r.pathDisplay` (cli_mutation.go:771) and `mutationPlan.show`. |
| Lockfile writing | Yes (`ecosystem.LockWriter`). | For the bulk run, NuGet lockfiles take a separate branch (cli_deferred_locks.go:197-211). In the routed copy none was written and none was reported. The adapter's projects must be in the run's project list. |
| `lockfilesBehind` | No. The comment at cli_ecosystem_update.go:509-513 says a .NET project is left out. | Include NuGet projects that have a lockfile. Then `nugetLockfilesBehind` can go. |
| Restore plan | Yes. Both end in the adapter's `Restore`. | `ecoMutationPlan` passes `false` for `--interactive` (cli_ecosystem_update.go:416). Also the hint "Guget changes project files only; restore ..." would appear on every NuGet edit. Keep or drop it on purpose. |
| Metadata reads | Same count. 12 packages: 12 reads for `update P00` and for `update`, 0 with `--version`, never more than one each, on both paths. | Nothing for a small run. `loadCLINuGetFiles` (cli_ecosystem_ops.go:166) and `writeNuGetLockfiles` (cli_nuget_lockwrite.go:18) each make a new adapter. A bulk run should share one. |
| Source failures | Partly. | The per-source warnings of `fetchCLIMetadata`, and the text for a package on no source. Three tests check these. |
| `add --version` offline | No. The eco planner asks the sources and refuses an unknown version. NuGet's `add` asks nothing in the ordinary case (R7: exit 0 against exit 3). | Decide which is right, then apply it. |
| `add` without a version | No. The adapter has the rule (`AddVersion`, companions_adapter.go:262) and the TUI uses it. `planEcoAddCommand` ignores `info.AddVersion` and writes 11.0.0 where NuGet's path writes 10.0.0 (R16). | Use it, for several targets at once, with the note. |
| `add` of a package already there | Different. NuGet: exit 0, no change. Eco planner: exit 4 (R15). | Decide. |
| `remove` | Yes. The golden and `TestDispatchCLI_UpdateAndRemove` passed. No test covers the row "remove global reference". | Little. This is the cheapest verb to move. |
| Update errors and exit codes | Partly. A target without metadata fails the whole NuGet command (cli_mutation.go:488-495). The eco planner updates the rest and exits 7. | Decide. The eco behavior matches bulk. |

## 3. Rules that exist twice

### How I compared them

Two ways, both with fake feeds on localhost:

- **Random workspaces.** One to three projects, three packages, random versions, frameworks, dependencies, project references, pins, shared properties, per-framework definitions and central files. I compared the files each path wrote.
- **Small cases.** The unmodified commit built with `go build`, and the routed copy, each run with `--dry-run --format json`. The TUI ran on the same files.

`update` without a package, CLI against `Ctrl+U`, 500 workspaces each:

| Workspaces with | Differ |
| --- | --- |
| links and frameworks | 0 |
| links and dependencies | 0 |
| links and pins | 0 |
| properties and frameworks | 0 |
| properties, dependencies, links | 2 |
| per-framework definitions, links | 4 |
| central, frameworks, dependencies, links | 0 |
| central and pins | 0 |

`update A --all --include-needed`, CLI against the routed copy, 120 workspaces each: 0 differ in three of the eight groups (links with frameworks, links with pins, properties with frameworks). Links with dependencies 5, properties with dependencies 2, per-framework definitions 1, central with dependencies 2, central with pins 18. The 18 include floating central versions, which one path calls pinned (exit 0) and the other read-only (exit 4).

### The pairs

| Rule | CLI | Model | Different result? |
| --- | --- | --- | --- |
| Linked projects share a version | `linkedChoices`, `linkedMemberChoices` (cli_linked.go:56, :249) | `refTargets`, `linkGroups` (linked.go:33, :251) | Yes, R3. Otherwise 0 in 1,500 bulk workspaces with links and no shared property or per-framework definition. |
| Packages sharing a property | `settleSharedProperties` (cli_update_shared.go:159) | `SettleShared` (shared.go:44) | Yes, R4. |
| What else must move | `nugetMoveNeeds` (cli_update_needed.go:395) | `Together` (together.go:27) | Yes, R1 and R2. |
| A pinned project caps the ones it references | `linkedChoices`, only when guget picks the version | `capByStayers` (linked.go:347), also for `--version` | Yes, R9. |
| Property defined under a false condition | `latestVersionSelector` updates it | the row is "up to date" | Yes, R5. |
| Version for `add` | `chooseAddVersion` | `ChooseAdd`, with the adapter's `AddVersion` unused | Yes, R16. |
| Bounded range past its end | warn and go on | refuse all | Yes, R8. |
| Notes for limits | `cappedMoveNotes` | `ecoLimitNotes` | Not shown. The code reads limits at different times. |
| Bulk holds | `settleNuGetBulk` | `SettleBulk` | No. The first calls the second. |
| Versions compared | by SemVer in the CLI | by exact text (`spells`, shared.go:148) | Not found. The test case "versions equal but spelled differently" passes on both. |

### Output

`OLD` is the unmodified binary, `ADAPTER` the routed copy. Each ran as `guget <args> --dry-run --project <root> --format json`. Rows are shortened to operation, package, version, file.

```
R1  App: A 1.0.0, C 1.0.0. C 1.0.0 needs A [1.0.0, 2.0.0). Feed: A 2.0.0, C 2.0.0.
$ guget update A --all
OLD     exit 0: update version A 2.0.0 (App/App.csproj)
ADAPTER exit 0: update version A 2.0.0; update version C 2.0.0
         guget: A 2.0.0 needs 1 more update; pass --include-needed to make it
TUI     asks "C 1.0.0 -> 2.0.0"

R2  Central file, App builds for net8.0 and net10.0. C 2.0.0 needs A >= 2.0.0.
$ guget update C --all
OLD     exit 0: update version C 2.0.0 (Directory.Packages.props)
         warning: C 2.0.0 needs A >=2.0.0, and App.csproj has 1.0.0; restore fails until it moves too
ADAPTER exit 0: update version C 2.0.0; update version A 2.0.0
TUI     asks "A 1.0.0 -> 2.0.0"
    With one framework (R2b), OLD gives ADAPTER's answer.
    With the versions in App.csproj and two frameworks (R2c), OLD fails the same way.

R3  Lib: A 1.0.0. App references Lib, A 1.1.0 for net8.0 and 1.0.0 for net10.0. Feed: 1.1.0, 2.0.0 (net10.0 only).
$ guget update --all
OLD     exit 0: update version A 1.1.0 (Lib/Lib.csproj); unchanged A 1.0.0 (App/App.csproj)
ADAPTER exit 0: update version A 1.1.0 (App/App.csproj); update version A 1.1.0 (Lib/Lib.csproj); unchanged A 1.1.0 (App/App.csproj)
TUI     wrote 1.1.0 for all three

R4  App: A and C from $(V) = 1.0.0. Old: A 1.0.0, C 1.1.0. C 2.0.0 needs A >= 3.0.0. Feed: A 2.0.0.
$ guget update --all
OLD     exit 0: update version A 2.0.0 (Old/Old.csproj), and a warning for each package it left
TUI     wrote <V>2.0.0</V> and A 2.0.0 in Old.csproj

R5  <V> is defined only when Configuration is Release. App: A from $(V).
$ guget update A --all
OLD     exit 0: update property A 2.0.0 (App/App.csproj) V
ADAPTER exit 0: unchanged A $(V) (App/App.csproj)
TUI     "A is up to date"

R6  Design needs the transitive central pin Relational.
$ guget update --all
one source    OLD: Design 2.0.0, Relational 2.0.0. TUI: the same.
two sources   OLD: nothing. "Design left unchanged in App.csproj: Update Relational first". TUI: both move.

R7  $ guget add N --version 5.0.0 --file App/App.csproj    (no source has N)
OLD     exit 0: add reference N 5.0.0
ADAPTER exit 3: no registry supplied metadata for N

R8  App: A [1.0.0,2.0.0). Web: A 1.0.0.
$ guget update A --all --include-pinned
OLD     exit 0: update version A 2.0.0 (Web/Web.csproj); unchanged A (App/App.csproj); a warning
ADAPTER exit 4: A is pinned at "[1.0.0,2.0.0)", a range Guget cannot rewrite

R9  App pins A [1.0.0] and references Lib, which has A 1.0.0.
$ guget update A --all --version 2.0.0
OLD     exit 0, skipped 1: update version A 2.0.0 (Lib/Lib.csproj); skip (pinned) A (App/App.csproj)
ADAPTER exit 0, skipped 2: unchanged A 1.0.0 (Lib/Lib.csproj); skip (pinned) A (App/App.csproj)

R10 $ guget add A --version 2.0.0 --file App/App.csproj --file Web/Web.csproj    (central)
OLD     add central version A 2.0.0 (Directory.Packages.props); add reference A (App); add reference A (Web)
ADAPTER add reference A 2.0.0 (Directory.Packages.props); add reference A 2.0.0 (App); add reference A 2.0.0 (Web)

R13 A and C both from $(V). C has no 2.0.0.
$ guget update A --all
OLD     update property A 2.0.0 (Directory.Build.props), property V, sharedWith C
ADAPTER update version A 2.0.0 (Directory.Build.props)
TUI     writes 2.0.0 and says "V also sets C"
    All three set C to a version it does not have.

R15 $ guget add A --version 2.0.0 --file App/App.csproj    (App already has A 1.0.0)
OLD     exit 0, no change
ADAPTER exit 4: App.csproj already references A

R16 App: C 9.0.0. B 11.0.0 needs C 11.0.0, which dropped net8.0.
$ guget add B --file App/App.csproj
OLD     add reference B 10.0.0; "B stops at 10.0.0, not 11.0.0: it needs C >=11.0.0, kept at 10.0.0"
ADAPTER add reference B 11.0.0
```

R9 matters most for the move. A user who types a version would get "unchanged" with no reason given.

## 4. Tests that pin the CLI's behavior

Nearly all run the whole command, so they survive the move and judge it. I found no test that calls `linkedVersions`, `settleSharedProperties` or `planNuGetMutation` directly. "Fails" counts tests that failed in the routed copy.

| Group | Proves | In the routed copy |
| --- | --- | --- |
| cli_nuget_golden_test.go, 13 documents | exact JSON, stderr and exit code | 11 documents match, 2 differ: update-latest-all, add-cpm |
| nuget_update_shapes_test.go | where each written form is edited | 2 of 3 fail: property rows, R5, one refusal text |
| linked_projects_test.go, linked_alone_test.go, linked_bulk_test.go | shared versions and the notes about them | 7 of 14 fail, on missing notes. One also hits R8. |
| central_pin_test.go | transitive pins | 1 of 4 fails, in a `--latest-stable` case only |
| shared_owner_test.go | common versions across sources | 3 of 6 fail: warning text and exit codes |
| shared_version_test.go, source_scopes_test.go, several_sources_test.go | one property, source scopes | 0 fail |
| nuget_dropped_test.go | versions passed over, and why | 4 of 10 fail: `add` and notes |
| nuget_indirect_test.go, nuget_linked_needs_test.go | what must move too | 1 of 6 fails, on a missing warning |
| nuget_lockfile_writer_test.go, cli_edit_lockfile_test.go | lockfile bytes, `lockfilesBehind` | 3 of 10 fail, bulk and `lockfilesBehind` |
| holds_test.go, bulk_definitions_test.go | pins, holds, definitions | 1 of 20 fails (R8) |
| cli_test.go, cli_scope_test.go, cli_assessment_test.go | `add` without a feed, messages | 6 fail |

Tests on `PlanPackageMutation` itself (package_mutations_test.go, package_declarations_test.go) are not affected.

nuget_adapter_equivalence_test.go already compares the adapter with the CLI's code on load, edit, assessment and restore. It is the right place to start for stage 0. Its header, "The adapter is not wired in yet", is out of date.

What no golden covers: the bytes written by a real run, `update` without a package, `update --file`, and two sources.

## 5. Proposal

This is a proposal, not a decision. Line counts are my estimates from the prototype and the files read, for production code unless noted. Expect them to be off by half.

| Stage | Change | Check | Size |
| --- | --- | --- | --- |
| 0 | Fix B1 to B5. Add a test that runs both paths on fixed and random workspaces and compares rows, warnings, exit code and bytes. Add goldens for bulk, `--file`, two sources and written bytes. | The CLI and `Ctrl+U` agree, or a listed exception says why. | 5 to 7 files, 80 to 150 lines, 500 to 700 lines of tests |
| 1 | Give the eco planner NuGet's rows, `skipped`, display paths and `lockfilesBehind`. NuGet stays on its own path. | Other ecosystems' tests do not change. | 5 files, 200 to 300 |
| 2 | Move `remove`. | Same rows and bytes. | 2 to 3 files, 50 to 80 |
| 3 | Move `add`, after the owner answers R7 and R15. | `add` goldens, R10, R16 | 4 to 5 files, 150 to 250 |
| 4 | Move `update PACKAGE`: notes, warnings, `neededScope`, shared files, exit codes. | Every test in section 4, random workspaces | 7 to 9 files, 350 to 500 |
| 5 | Move `update` without a package, together with step 5 of the ledger. One adapter for the run. | Same, plus lockfile tests | 5 files, 200 to 300 |
| 6 | Move `list` and `show`, then delete the old path. | `list` and `show` goldens | 7 to 9 files, 250 to 350 added |

Together that is about 1,300 to 1,900 lines added and 2,300 to 2,800 deleted.

Stage 6 is not optional if `cli_linked.go` is to go. `list` calls `linkedChoices` and `newCapReader` (cli_assessment.go:471, :508, :744).

### Before or after stable

After. Users gain little that stage 0 does not already give them, and stages 3 and 4 change exit codes and JSON that scripts may read. The one argument for doing it first is that same JSON: if `skipped` or the exit codes are going to change, 2.0 is the time. Settling those answers now, and moving the code later, gets both.

### Risks that only real projects show

- Imports and conditions that static evaluation cannot resolve. R5 is one shape the two paths already treat differently.
- Private feeds with sign-in, where `--interactive` has to reach the restore.
- Large solutions. The adapter guards every input file of every affected project, and a new adapter per nested run would load the workspace again each time.
- Symlinked or differently cased paths. The eco planner does not canonicalize paths, and NuGet's rows do.
- Lockfiles that several projects share through central files.

## 6. What I could not determine

| Question | What would settle it |
| --- | --- |
| Which of B1 to B5 make a restore fail | `dotnet restore` on the R1 to R6 workspaces |
| Why `model.SettleShared` and `SettleBulk` let R4 through | Step through R4 in the TUI path. I only have the result. |
| Whether the CLI or the TUI is right in one of the 6 bulk differences (seed 155, a shared property with a need below 2.0.0) | Both leave a version that breaks a stated range in another project. Needs a ruling. |
| Speed on a large solution | Time both paths on one with 50 or more projects |
| `--restore` through the eco planner | The tests with a fake `dotnet` passed. I ran no real restore. |
| Whether `JointUpdater` can go | Likely, since NuGet is its only implementer (adapter.go:828) and it exists to write several definitions in one change. It also sets `NoDowngrade`, which planning one by one would have to keep. Not tried. |
| `add` in an imported `.props` file, and `add` from the interactive prompt | Not compared. The routed copy had no case for them. |

## Limits of this work

- The routed copy is a sketch. It suppresses the restore hint, skips rows for guard files, and widens `neededScope` to every project. Without those three, more tests fail.
- **It contacted nuget.org, which the brief did not allow.** `TestDispatchCLI_AddDryRunAndApply`, `TestDispatchCLI_AddIgnoresDisabledCentralPackageFile` and `TestDispatchCLI_MutationRejectsUnusedInteractiveFlag` use no fake feed, because today's `add --version` asks no source. On the adapter path they do ask, so the copy looked up `Example.Core` and `Other.Package` there, in four runs. Those are the tests' own names. I saw it only after the last of those runs, and did not run them on the copy again. I did not log traffic, so I cannot rule out another test in the set doing the same. It also means those three tests need a fake feed in stage 3.
- I ran no restore and did not run the whole test suite. The 236 tests were run in the copy.
- The random workspaces have at most three projects and three packages, and do not cover prereleases, two sources, or `add` and `remove`.

The copy, the tests and the raw output were left in the session scratch folder, which is not kept.
