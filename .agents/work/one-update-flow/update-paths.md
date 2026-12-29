# How guget turns chosen versions into files on disk

Base: `89149d40` on `main`. Paths are relative to `/home/kyle/Projects/guget/guget`.
Method: code reading and grep, plus `go build ./...` (passed). No test was run, so "pinned by" means the test's code covers it, not that it passed.
**Observed** means read in the code. **Inferred** marks a conclusion about behavior nobody ran.
The `stable` / `useStable` branches are left out, except where a test name mentions them.

Short names for files:

| Short | File |
| --- | --- |
| EU | ecosystem_update.go |
| EM | ecosystem_manager.go |
| TA | tui_ecosystem_actions.go |
| TM | tui_ecosystem_manage.go |
| TS | tui_update_shown.go |
| CE | cli_ecosystem_update.go |
| CM | cli_mutation.go |
| CO | cli_update_outdated.go |
| CG | cli_ecosystem_manage.go |
| CT | cli_transitive_fix.go |

## 1. Which rules each entry point applies

| Entry | Choose | Linked projects, one entry | Shared definition | Needs of other packages | Clashes | Pins and holds |
| --- | --- | --- | --- | --- | --- | --- |
| `u`, `U` | TA:154, `UpdateTo` | yes, in `ChooseUpdate` | **no**, a note only (TM:416) | adds the moves, TA:159 | no | asks, TA:205 |
| `v` | TM:370, the picked version | yes, in `ChooseUpdate` | **no**, a note only | **no** | no | asks, TM:385 |
| `Ctrl+U` | TS:120, :330, :478, `UpdateUnderLimits` then `UpdateTo` | yes, in `ChooseUpdate` | yes, TS:667 | holds the move back, TS:691 | yes | skips |
| CLI `update PACKAGE`, not NuGet | CE:119, `UpdateTo` | yes, in `ChooseUpdate` | **no** | adds the moves, CE:194 | no | `--all` skips, `--file` refuses, CE:160-179 |
| the same with `--version` | CE:122 | yes, in `ChooseUpdate` | **no** | **no** (`needScope` is set only when `latest`, CE:62-76) | no | the same |
| CLI `update`, not NuGet | CO:593, listed rows, not `ChooseUpdate` | one entry only, CO:605 | yes, CO:610 | holds the move back, CO:621 | yes | skips |
| CLI `update`, NuGet | CO:426 | CO:430 `linkedVersions` | CO:523 | holds the move back, CO:548 | through `SettleBulk` | skips |
| add, remove, adopt, transitive fix | see section 2 | no | no | no | no | no |

`ChooseUpdate` applies its rules in this order: pick each, `entryTargets`, `linkGroups`, `capByStayers`, `levelEntry` (internal/model/linked.go:33, :47, :97, :99, :100), then pins and holds, no downgrade, and the same-entry check (internal/model/update.go:107-156).

## 2. Entry points

### 2.1 TUI `u` and `U`

1. **Choose.** tui_actions.go:30 `pressUpdate` calls TA:81 `updateEcoPackageAsked`. The scope is `ecoScopeRefs` (TM:321). `U` takes every declaration of the name in the ecosystem.
2. **Settle.** `chooseEcoUpdate` TA:154, then `withNeeded` TA:159 (`model.Together`), then `manifestConflict` :168 and `holdRefusal` :182. A need that cannot be met refuses the press, :163.
3. **Read more.** `readForUpdate` :192 runs after `withNeeded`. When something is unread, it queues the whole action again (tui_update_read.go:84) and every step runs a second time.
4. **Ask.** The unanswered-source question :209-217, then `confirmPinsAsked` :360. The data is `movedPins` :393: exact pins, crossed holds, and every declaration in `up.with`. A shared definition's other packages are not in it.
5. **Plan files.** `applyEcoUpdate` TM:396, then `makeChanges` TM:431, and lockfiles in the same call (EU:511).
6. **Write.** `writeEcoChanges` TM:555, `NewPlan` :576, `ApplyContextBuffered` :580. One transaction holds all projects, manifests and lockfiles, even when the projects share no file.
7. **After.** `writeResultMsg` in tui.go:428-481: pending moves are added :434, the status is set :469, and the reload is requested :478. The summary comes from `ecoUpdate` fields (TM:459-502).

Failure: `refused` and `problem` when nothing was written (TM:568, :578). `err` when the write rolled back (TM:580-583, tui.go:442).

### 2.2 TUI `v`

`applyEcoVersion` TM:342. Choose :370 with `Downgrade: true`. `holdRefusal` :376. `behindNote` only for the selected project :383. `confirmPins` :385. Then `applyEcoUpdate` :388 with key `u` or `U`, so steps 5 to 7 match 2.1.
It skips `withNeeded`, `readForUpdate` and `SettleShared`.

### 2.3 TUI `Ctrl+U`

1. **Choose and settle for the question.** `pressUpdateShown` TS:312, `planShownUpdate` :91, `heldShownMoves` :643. The order is `SettleShared` :667, `BulkMovesOf` :685, `SettleBulk` :691.
2. **Read more.** Rows are chosen a second time, unsettled, for `readForUpdate` :327-334.
3. **Ask.** `confirmShown` TS:1452 shows counts, risk and skipped text from `shownUpdatePlan`. It lists no moves.
4. **Choose and settle for the run.** `startShownUpdate` :458 chooses a third time :478 and settles a second time :496, :582.
5. **Plan files.** `writeShownBatch` :752 calls `makeChanges` per package with `deferLocks` :767-769. It groups projects by shared path :778-838, then calls `edit.Merge` :856. A package that conflicts is planned again through `FollowUpdater` :883-888 (Go only) or refused :885. Lockfiles are written once per group on top of the merged manifests :927-986.
6. **Write.** `NewPlan` :990 and `ApplyContextBuffered` :993 for each group, manifests and lockfiles together. A failed group marks its own packages failed :998-1003 and the next group goes on.
7. **After.** `handleShownWritten` :1037, one reload :1101, `shownSummary` :1169.

Observed details that matter for a shared planner:

- Grouping calls `join(c.change.Path, ...)` for every change, including read-only guards (:800-802, no `ReadOnly` test). NuGet updates carry guards for imports and NuGet configuration (nuget/adapter.go:698, :768-793). Inferred: NuGet projects that share only a `NuGet.Config` become one transaction, and one stale file fails them all.
- `up.again` is never read here (section 5, G3), so a declaration that `leaveConflicts` drops inside one package is missing from the report.

### 2.4 TUI add (`/`)

1. **Choose.** The picker's default is `defaultCursor` (tui_ecosystem_overlays.go:41), not `ChooseAdd`.
2. **Settle.** None.
3. **Ask.** Place and project choosers only: `chooseEcoKind` TM:858, `chooseEcoTargets` TM:999, `addInPlaces` TM:931.
4. **Plan files.** `addEcoPackageKinds` TM:758, `ecoAddSourceProblem` :787, `planEcoAddFrom` :790 (EM:171), `addTo` EM:124, `writeLocks` EM:68.
5. **Write.** One transaction through `writeEcoChanges`. Refused targets are counted and the rest is written :809.
6. **After.** As 2.1, with the added package selected.

### 2.5 TUI remove (`d`)

`confirmEcoRemove` TM:664 asks from the declarations (`ecoRemoveRefs` :645). `removeEcoPackage` :704 calls `planEcoRemove` :715 (EM:198). Partial refusals are written around :730. One transaction. It does not record `eco.edited` (section 3).

### 2.6 TUI adopt (LibMan)

`u` and `v` reach it only when every declaration in scope is read-only (TA:84-91, TM:345-350). `adoptEco` tui_ecosystem_adopt.go:62, `Adopt` in the effect, the question is `adoption.Question` :111-112, and `applyAdoption` :119 passes `adoption.Changes` to `writeEcoChanges` as they are. No merge, no lockfile planning.

### 2.7 TUI transitive fix

Since 6355db0f `u` in `T` applies the fix: `fixSelected` (tui_transitive_fix.go) plans with the CLI's planner, `readTransitiveFix` and `plan` in transitive_fix.go, and `applyTransitiveFix` writes through `writeEcoChanges`. At 89149d40 the TUI only showed the plan and printed the CLI command.

### 2.8 CLI shared frame

`runMutation` CM:123, `routeMutation` CE:696, planner switch CM:161-172, `applyMutation` CM:199. A dry run returns the plan before any write :203. `NewPlan` :234 and `ApplyContext` :241 (flushed) make one transaction. A failure fills `rolledBack`, `conflicting` and `unrecovered` and exits `ExitWrite` :242-262. `--restore` runs after the write :268-304.

### 2.9 CLI `update PACKAGE`, not NuGet

1. **Choose.** `planEcoUpdateCommand` CE:26, `choose` :118. The picks, in order: `--version` :121, `r.settledFor` :123, `--include-pinned` :125, past a hold for `--file` :128, `UpdateTo` :133.
2. **Settle.** `readNeeded` :141 (NuGet entries only, the one `UpdateReader`), `--file` pin refusal :160-179, `holdRefusal` :180, `withNeeded` :194.
3. **Ask.** `confirmNeeded` :203 from `doc.AlsoUpdates`. `--include-needed` answers it. Without a terminal it exits `ExitRefused` with the data.
4. **Plan files.** `makeChanges` :222, with lockfiles, or deferred when nested :225-239. Rows for the document :264-323.
5. **Write.** `applyMutation`, one transaction with manifests and lockfiles.
6. **After.** `ecoMutationPlan` :401 builds the restore and `lockfilesBehind`.

Flags: `--file` limits scope and refuses pins. `--all` skips pins. `--include-pinned` moves past both. `--version` turns off needs and asks the registry only for tool picks (:214). `--dry-run` uses the same plan, so for one package it describes the real write. `--restore` changes only the "after" step.

### 2.10 CLI `update` with no package

1. **Choose and settle.** `runUpdateOutdated` CO:200. NuGet order: `settleSharedProperties` :523, `readIndirect` :526, `settleNuGetBulk` :548. Others: `settleEntries` :605, `lowerSharedVersions` :610, `settleEcoBulk` :621.
2. **Hand over.** Results become `outdatedPackage` fields and then `cliRuntime` fields (:722, :774).
3. **Plan and write.** `runOnce` :707 calls `nestedRun` with a full `update PACKAGE` for each package and version. Each nested run writes its own manifests.
4. **Lockfiles.** `writeDeferredLocks` cli_deferred_locks.go:106 writes all of them in one more transaction (`NewPlan` :221, `ApplyContext` :225). When it fails, manifests stay written and the lockfiles are reported behind.
5. **Failure.** `ExitWrite`, `ExitTimeout` and `ExitInterrupted` stop the run :875. Other failures warn and go on :878. Earlier packages stay written.
6. **Dry run.** Edits planned from the original files are merged (cli_deferred_locks.go:77-80). The real run re-reads the disk after each package :88. An overlap gives the "planned without" warning :116.
7. **`--restore`.** Lockfiles are not deferred :235. One nested `restore` ends the run :931-982.

### 2.11 CLI add, remove, adopt

- **Add:** `planEcoAddCommand` CG:61. Version from `model.ChooseAdd` :143, published check :159, `planEcoAddFrom` :179. Any refused target refuses the whole command :183.
- **Remove:** `confirmRemoval` cli_scope.go:323 asks only when `--all` was implied and there are two or more files. `planEcoRemoveCommand` CG:295 refuses the whole command on any refusal :305.
- **Adopt:** `planEcoAdoptCommand` CG:266, from `add`. It asks nothing, because the user named the package.

### 2.12 CLI transitive fix

`planTransitiveFixCommand` CT:65. Choose with `remediation.Usable` :195. No settle rule and no question. `apply` :120 refuses a second fix for a path already used. It records read-only guards as used too (:121-128 come before the `ReadOnly` check :130), so inferred: two fixes that share only a guard clash. Lockfiles after `edit.Merge` :254-255. One transaction through `ecoMutationPlan` :304.

### 2.13 NuGet in the CLI

- **Leaves** the shared path at CM:162-163, when `route.nugetFiles` is set, into `planNuGetMutation` (CM:347).
- **Uses the adapter** for needed packages: `planNuGetNeeded` cli_update_needed.go:265, merged at CM:663-667.
- **Rejoins** at the returned `mutationPlan{edits: ...}` (CM:777) and `applyMutation`.
- **Never leaves** for central entries no project references (CE:753-757) and for transitive fixes. Those use the adapter path.

## 3. State carried outside arguments

### 3.1 `cliRuntime` (cli.go:378-447)

Command: `/usr/bin/grep -nE '(r|restorer)\.FIELD\b' *.go`, tests left out.

| Field | Written | Read |
| --- | --- | --- |
| `bulk` | CO:211-212, :949 | cli.go:825, CM:238, cli_assessment.go:227-236, cli_update_reuse.go:166-189 |
| `warned` | CO:216-217 | cli.go:759-763 |
| `keepHolds` | CO:224-225 | CE:117, :119, CM:364 |
| `collectMoves` | CO:229-230, appended CE:423 | CE:70, :108, :210, :246, :422, :428, CM:176, :306, :563, :636, :648, :677, :692, :698, :710, :716, :761 |
| `deferLocks` | CO:237-238, :793 | CE:221-238, CM:732-741 |
| `settled` | CO:722-723 | CO:191 (`settledFor`), used at CE:123 |
| `definitionVersions` | CO:774-775 | CM:507, :555, :563, :636, :648 |
| `limitMetadata` | CO:697-698 | cli_limits.go:259, :313 |
| `companionsAsked` | cli_limits.go:341, :350 | cli_limits.go:340, :349 |
| `restoreChanged` | CO:950 | cli.go:2276-2277 |
| `restoreMoves` | CO:951 | cli.go:2277 |
| `restored` | CO:953, appended cli_restore.go:279 | cli_restore.go:278 |

`collectMoves` is used mostly as "am I a nested run". 12 fields in all.

### 3.2 TUI `App`

Command: `/usr/bin/grep -nE '\bm\.FIELD\b' *.go`, tests left out.

| Field | Written | Read |
| --- | --- | --- |
| `eco.edited` | TM:402 (update), :781 (add), TS:518 | tui_ecosystem_refresh.go:85, deleted :235 |
| `eco.moves` | tui.go:435, TS:1079, removed TM:423, TS:519, tui_ecosystem_refresh.go:237, tui_lockfile_pending.go:108 | tui_ecosystem_refresh.go:85, :97, :136, :399, tui_lockfile_pending.go:46-105, tui_confirm_quit.go:26-86 |
| `updating` | TM:404, cleared tui_action_queue.go:82 | tui_action_queue.go:59, :74 |
| `actionQueue` | tui_action_queue.go:131, :202, :219, :232, tui_update_read.go:84 | tui_action_queue.go:120-223, tui_actions.go:46, tui.go:665, :1007, tui_layout.go:416-423, tui_confirm_quit.go:26 |
| `readingUpdate` | tui_update_read.go:80, :105 | tui_action_queue.go:89, :152, :189, tui.go:783, tui_layout.go:420, :441 |
| `readGaveUp` | tui_update_read.go:41, :111 | tui_update_read.go:40 |
| `unreadNote` | tui_update_read.go:44, :106, :120 | tui_update_read.go:107, :119 |
| `shown` | TS:472, :1141 | TS:317-322, :1038-1140, tui_history.go:34, tui_job_results.go:86-91, tui_layout.go:416, tui_lockfile_pending.go:26, tui_reload.go:532 |
| `eco.addFrom`, `addSource`, `addSourceName` | tui_section_search.go:203-204, tui_action_queue.go:419 | TM:152, :769, :785, :1022, tui_action_queue.go:398, tui_ecosystem_overlays.go:165 |
| `eco.awaiting` | TM:165, :187, tui_reload.go:373 | TM:185-186 |
| `eco.placesRequest` | TM:872, :941, :962 | TM:959 |
| `adopting` | tui_ecosystem_adopt.go:85, :98 | tui_ecosystem_adopt.go:76 |
| `heldUpdate` | tui_action_queue.go:303, tui_actions.go:44, tui.go:635 | tui_mutation.go:82 |
| `editKey`, `editTitle` | TM:387, :712, :784, tui_ecosystem_adopt.go:123 | moved to `saveKey`, `saveTitle` at TM:558 |
| `saveKey`, `saveTitle` | TM:558, TS:524 (`saveKey` only) | tui.go:429 |
| `pendingRestoreChanges` | tui_job_results.go:614, tui.go:495 | tui_actions.go:142, tui_job_results.go:596-597 |
| `pendingLocksBehind` | tui_job_results.go:620-622, tui.go:494 | tui_job_results.go:604 |
| `queuedRestore` | tui_actions.go:113, tui.go:443, :658, tui_tool_jobs.go:151 | tui.go:656-657, tui_tool_jobs.go:150 |
| `lastWriteNotice` | tui.go:470, TS:1158 | tui_reload.go:50, :305-306, :337 |

Two effects to keep in mind:

- `eco.edited` is filled before planning. A failed write leaves extra names, which the comment accepts (TM:397-398).
- `eco.moves` loses the package's waiting move before planning too (TM:423, TS:519). The refused path does not put it back (TM:568, tui.go:438). Inferred: a refused `u` forgets a move that `r` would have made.

### 3.3 `shownUpdate` (TS:361-400)

| Field | Written | Read |
| --- | --- | --- |
| `items` | TS:490, :615 | TS:497-526, :578-584, :1046-1097, :1447 |
| `refused` | TS:487, :608, :1050 | TS:1215-1216, :1244, :1300 |
| `failed` | TS:1054 | TS:1068, :1212-1213, :1242, :1276-1289, :1332 |
| `heldBack` | TS:612 | TS:1218-1219, :1244, :1303-1304 |
| `linked` | TS:501 | TS:505, :1204-1209, :1244 |
| `moves` | TS:1080 | TS:1380, :1400, :1412 |
| `touched`, `locked`, `wrote` | TS:1072, :1073, :1071 | TS:1411, :1396, :1100 |
| `writing`, `capturing` | TS:521, :1043-1045, tui_job_results.go:88-91 | TS:1113, :1120, :1131 |
| `updated`, `waiting` | TS:1095, :1097 | TS:1173, :1196-1199 |

## 4. "Again" texts caused by an overlap

| Text | Where | Trigger | Test |
| --- | --- | --- | --- |
| `press %s again for %d more in the same file` | TM:486 | `leaveConflicts` dropped a declaration of this package. After `v` it names `u` or `U`, which writes the update target, not the picked version | none for the text |
| `press d again for %d more in the same file` | TM:734 | `addTo` met a second, different change of one file | none |
| `%d more share a file, add them again` | TM:813 | the same, on add | none |
| `it edits the same part of ... press ctrl+u again` | TS:885 | two packages overlap and the adapter is not Go's | none |
| `... run the command again to update them` | CE:244 | as TM:486 | none |
| `... run the command again to add %s to them` | CG:187 | as TM:813 | none |
| `... run the command again to remove them` | CG:309 | as TM:734 | none |
| `its fix writes a file another fix here writes; run the command again` | CT:168, used :221, :246 | two fixes name one path | none |
| "a warning says to run the command again for the second" | docs/cli.md:1084 | documents CE:244 | n/a |

Related refusals with no "again" in them: TM:436 `share a part of one file; edit it by hand`, CM:665 `share a version Guget cannot write together`, and the dry-run warning at cli_deferred_locks.go:116.

`addTo` never tries a merge (EM:132-140). Inferred: removing a package that one file declares twice, such as in `dependencies` and `devDependencies`, needs a second press when each removal is its own edit.

"Again" texts that no overlap causes: busy waits (TS:324, :1497, tui_ecosystem_adopt.go:80, :106, tui_ecosystem_refresh.go:91, TA:171, TM:354), a reload that closes a question (tui_reload.go:387), and moves that need `--restore` (CO:1077).

## 5. Tests that pin each behavior

The searches cover every `*_test.go` file under `guget/`, with `/usr/bin/grep -nE`.

| Behavior | Test |
| --- | --- |
| `u` asks once for every needed package | tui_update_peer_test.go `TestUpdateAsksOnceForEveryPackageItNeeds` |
| Needed package takes its own target | tui_update_peer_test.go:295 `TestNeededPackageMovesToItsUpdateTarget` |
| `u` reads dependencies first, then runs | nuget_dropped_test.go:261 `TestUpdateKeyChecksDependenciesFirst` |
| `v` skips the needs check | tui_update_preflight_test.go:75 `TestExplicitUpdatesBypassCompatiblePreflight` |
| Pin question from All Projects | tui_update_pins_test.go:117 `TestUpdatesFromAllProjectsAskBeforeMovingExactPins` |
| Queued pin press moves only to the agreed version | tui_merged_targets_test.go:217 `TestQueuedPinUpdateMovesOnlyToTheAgreedVersion` |
| Single `u` on a shared property only names the sharers | tui_nuget_update_shapes_test.go:315 `TestQuickUpdateOfASharedPropertyNamesThePackagesSharingIt` |
| Linked projects share a version | linked_projects_test.go:73 `TestLinkedProjectsShareOneVersion` |
| `Ctrl+U` shared definition | shared_version_test.go:145 `TestCtrlUGivesPackagesSharingAVersionOneTheyAllHave` |
| CLI `update` shared definition | shared_version_test.go:179 `TestCLIUpdateGivesPackagesSharingAVersionOneTheyAllHave` |
| Sharers stay together when one is held | shared_version_test.go:210 `TestPackagesSharingAVersionStayTogether` |
| `Ctrl+U` holds back clashes | tui_update_peer_test.go:277 `TestUpdateShownMindsTheVersionsItWrites` |
| `Ctrl+U` writes one NuGet project once | tui_update_shown_batch_test.go:173 `TestCtrlUBatchWritesANuGetProjectOnce` |
| Overlapping Go updates in one press | tui_update_shown_batch_test.go:215 `TestCtrlUWritesOverlappingGoUpdatesInOnePress` |
| One lockfile for two packages | tui_restore_install_test.go:186 `TestCtrlUWritesOneLockfileForTwoPackages` |
| Conflicts inside one package are left and counted | tui_ecosystem_pending_test.go:96 `TestUpdateLeavesConflictingEditsForAnotherRun` |
| CLI question for needed packages | cli_update_needed_test.go:96 `TestCLIUpdateAsksOnceForEveryPackageThatMustMove`, :159, :243 (NuGet) |
| CLI pins | cli_mutation_test.go:116 `TestUpdateLeavesExactPinsOfEveryEcosystemToInclusion`, holds_test.go:291 `TestCLIRespectsHolds` |
| CLI `update` writes each lockfile once | cli_update_all_locks_test.go:63 `TestCLIUpdateAllWritesEachLockfileOnce` |
| Stopped, interrupted and timed out runs | cli_update_all_locks_test.go:181, :211, :231 |
| Dry run differs from the real run on overlap | cli_update_all_locks_test.go:255 `TestCLIUpdateAllDryRunSaysWhichEditItsLockfilePlanLeavesOut` |
| Two definitions per target framework | bulk_definitions_test.go:73, :99, :222 |
| Add: CLI version choice | cli_ecosystem_manage_test.go:271, :313 |
| Add: TUI default version | eco_add_default_test.go:12 `TestAddOffersTheNewestUsableVersion` |
| Add to several projects | tui_actions_test.go:327, :779, :823 |
| Remove | tui_ecosystem_manage_test.go:268, cli_ecosystem_manage_test.go:187, cli_scope_test.go:151 |
| Remove rolls back | cli_ecosystem_manage_test.go:227 `TestRemoveRollsBackWhenAWriteFails` |
| Adopt | tui_ecosystem_adopt_test.go:66, :130, cli_libman_adopt_test.go:54 |
| Transitive fix | cli_transitive_fix_test.go:85, :133, :168, :267, cli_transitive_fix_nuget_test.go:80-403 |
| Waiting lockfile moves | lockfile_move_test.go:78, :167, :351 |
| Transactions | internal/edit/plan_test.go:70, :205, :357, internal/edit/merge_test.go:35, :67, :89, :104 |

No test found:

| Gap | Pattern | Matches |
| --- | --- | --- |
| G1 the "again" texts of section 4 | `in the same file`, `run the command again`, `edits the same part of`, `another fix here writes` | 0 each |
| G2 `with` and `again` refusal (TM:434) | `share a part of one file` | 0 |
| G3 `Ctrl+U` with `again` inside one package | `\.again\b` | 2, both in the `makeChanges` test above. In non-test code no TS line matches |
| G4 CM:665 refusal | `cannot write together` | 0 |
| G5 a failed `Ctrl+U` group next to a good one | `save failed` | 0 |
| G6 `SettleShared` on its own | `SettleShared\(` | 0, covered only by the end-to-end shared-version tests above |
| G7 a waiting move lost by a refused press | `without\(` | 0 |
| G8 TUI and CLI choosing the same versions from one fixture | none searched exhaustively. The shared-version tests use one fixture (`eachSharedVersion`) in two separate tests | n/a |

## 6. TUI against CLI

| Difference | TUI | CLI | Status |
| --- | --- | --- | --- |
| Settle order for one package | needs, then read | read, then needs | observed, TA:159-192, CE:141-194 |
| Part of a needed set conflicts | refuses all, TM:434 | no such check. It warns and writes the rest | observed. The partial write is inferred |
| Same for NuGet needed packages | same as above | `others.again` is never read, cli_update_needed.go:340 | observed |
| Source did not answer, one package | asks, TA:209 | warns, `ExitPartial`, writes, CE:108-113 | observed |
| Add or remove with some refusals | writes the rest | refuses everything | observed, TM:730, :809, CG:183, :305 |
| Default version for add | picker code | `ChooseAdd` | observed. Whether they ever differ was not checked |
| Bulk choice | `ChooseUpdate`, linked projects apply | listed rows. Linked rule for NuGet only | observed. Effect on other ecosystems is inferred |
| Bulk transaction | one per group with lockfiles | one per package, then one for all lockfiles | observed |
| Bulk failure | other groups go on | the run stops | observed, TS:998-1003, CO:875 |
| Durability | buffered | flushed | observed, TM:580, CM:241 |
| `SettleShared` policy | `""`, TS:667 | the run's policy, cli_update_shared.go:62 | observed |
| Adopted name kept for restore | no | yes, CG:286-287 | observed |
| Transitive fix | shows it | writes it | observed |

## 7. The ledger's Findings

| Finding | Result |
| --- | --- |
| CLI `update` settles once, then runs nested updates, about a dozen fields | Confirmed. 12 fields |
| Dry run differs from the real run | Confirmed |
| NuGet is planned twice | Confirmed, but the CLI also uses the adapter in three cases (2.13) |
| An overlap is handled in six places with four outcomes | Too low. It leaves out EM:138, CT:120-168 and cli_deferred_locks.go:77-120 |
| All seven adapters read the file inside `UpdateVersion` | Confirmed for manifest edits, with the limits below |
| `Ctrl+U` computes its plan once and again | Too low. It chooses three times and settles twice |
| The rules run in a different order, single `u` skips shared definitions | Confirmed. `v` and CLI `update PACKAGE` skip them too |

What "read inside `UpdateVersion`" hides:

| Adapter | Read site | What gets in the way of planning on top of earlier edits |
| --- | --- | --- |
| gomod | edit.go:67 | Done already (`UpdateVersionAfter` :42). `readThrough` ignores deletes (lockwrite.go:69) |
| cargo | edit.go:118, :130 | Refuses when the spec is no longer the loaded one, :149 |
| npm | edit.go:235 | Replaces the loaded spec, :245-258 |
| pypi | edit.go:400 | Finds the nth declaration with the loaded spec, :412-430 |
| maven | edit.go:187, :204, catalog.go:53, pom.go:111 | `spliceSpan` refuses when the old text changed, :94-97. Four read paths, not one |
| libman | libman.go:700 | Counts the exact old text, :716-718 |
| nuget | adapter.go:653-657, plus projectedit's own reads (editor.go:184, :246, :307, plan.go:71, :92, :111, values.go:32) | A parse hook exists (`NewProjectParserReading`, project_parser.go:376). projectedit has none |

- cargo, npm and pypi return before any read when only the lockfile moves (cargo/edit.go:26, npm/edit.go:29, pypi/edit.go:159).
- Inferred, and the main risk for step 2: today two packages that write one shared entry give the same edit, and `Merge` drops the repeat. Planned on top of each other, the second finds the new text where it expects the old and refuses as "changed since it was read". The nth-declaration searches shift for the same reason. The contract must say that an entry already at the version is a success with no change. Go does this at edit.go:95.

## 8. Proposal (not today's code)

Everything in this section is a suggestion.

### 8.1 One settle function, in `internal/model`

```go
type SettleRequest struct {
    Refs         []Ref      // what the user asked for
    Pick         UpdatePick // each declaration's own target
    Options      UpdateOptions
    EveryProject bool
    // Needs says what to do when a move needs another package:
    // AddNeeds (u, update PACKAGE), HoldBack (Ctrl+U, update),
    // or IgnoreNeeds (v, --version).
    Needs NeedsMode
}

type SettledMove struct {
    Ref    Ref
    At     string  // where it is
    Own    string  // its own target
    To     string  // what is written, empty when it stays
    Why    *Reason // nil when To == Own
    Role   Role    // Asked, Needed, Sharer
    Pinned bool    // moving it needs a yes
}

type Settlement struct {
    Moves   []SettledMove // movers and stayers
    Stop    *Blocker      // AddNeeds could not be met
    Waiting string
    Unread  []ecosystem.PlannedMove // read these, then settle again
}

func Settle(ws *Workspace, req SettleRequest) Settlement
```

`Reason` covers linked, shared, limit, need, clash, pin, hold, read-only, loading and unanswered. Suggested order: `ChooseUpdate`, `SettleShared`, then `Together` or `SettleBulk`, repeated until nothing changes.

### 8.2 One file planner

```go
// Step is one declaration's edit, planned on top of pending.
type Step struct {
    Project *Project
    Name    string
    Plan    func(ctx context.Context, pending []edit.Change) (ecosystem.Update, error)
}

type FileGroup struct { // one transaction
    Steps     []int
    Changes   []edit.Change // one per manifest, plus guards
    Locks     []edit.Change
    ToolMoves []ToolMove // wait for a restore
    Touched   []*Project
    Notes     []Note // lockfile left, held, raised
}

type FilePlan struct {
    Groups  []FileGroup
    Refused map[int]error // by step
}

func PlanFiles(ctx context.Context, ws *Workspace, steps []Step) (FilePlan, error)
```

A `Plan` function per step lets update, add, remove, adopt and a transitive fix share the planner without one adapter method for all of them.

### 8.3 What each entry point passes and reads

| Entry | Settle | Files | Reads back |
| --- | --- | --- | --- |
| `u`, `U` | `AddNeeds` | one step per move | question from `Moves` with `Role` or `Pinned`, then groups |
| `v`, `--version` | `IgnoreNeeds`, `Exact`, `Downgrade` | the same | the same |
| `Ctrl+U`, `update` | `HoldBack`, `SkipPins` | the same | counts and reasons from `Moves` |
| `update PACKAGE` | `AddNeeds` | the same | `alsoUpdates` and rows from `Moves` |
| add, remove, adopt, transitive fix | none | their own steps | groups, `Refused` |

A dry run stops after `PlanFiles` and reports the same groups the real run writes.

### 8.4 What does not fit today

1. **The read loop.** Reading needs can change the choice. The TUI requeues the press and the CLI loops. `Unread` leaves that to the caller.
2. **Needs have two policies.** `u` adds moves and `Ctrl+U` holds them back. One function needs the mode, or the owner picks one policy.
3. **`SettleShared` lowers versions but lists no sharers.** It checks every user in the workspace (shared.go:62-70) and returns only the moves it was given. A single `u` needs the sharers added as moves to ask about them.
4. **Lowering can change needs.** `Together` and `SettleShared` each assume the other's versions are final. The order needs a loop or a proof.
5. **CLI bulk starts from listed rows,** not `ChooseUpdate`. Switching adds the linked-project rule to the other ecosystems and may change output.
6. **CLI NuGet has no assessments** in this path. It uses `cliMetadata` until step 6.
7. **Guards join groups.** If guards count, one `NuGet.Config` joins every NuGet project. The planner should group by written files only and copy the guard into each group.
8. **Single updates are one transaction today.** Groups would let `U` succeed in part, so the single status line and the JSON need a partial result.
9. **All or none for needed packages.** Needed moves in different projects can fall into different groups. A set the user agreed to as a whole needs either one group or a rule for a failed part.
10. **Creates and deletes.** LibMan deletes files and `Merge` cannot join those. Reading through pending edits must know about a deleted file.
11. **A lockfile left to its tool.** `writeLockfile` can hand the moves back to a restore. The plan has to be able to turn `Locks` into `ToolMoves`, as TS:956-970 does.
12. **`UpdateVersions`.** NuGet writes several framework definitions in one change. It can go only if planning on top of pending edits works through projectedit's own file reads.
13. **Network inside planning.** Go, LibMan and NuGet can contact a source while planning (gomod/edit.go:110, libman.go:725, nuget/adapter.go:695). Planning must stay off the event loop and honor the context.

## 9. Open questions

1. Do read-only guards join projects into one transaction?
2. When one group fails in CLI `update`, do the others go on as in the TUI, or stop as today?
3. Does a needed set that spans groups have to be all or none?
4. For add and remove with some refusals, which behavior wins: write the rest or refuse everything?
5. Should `v` and `--version` lower or refuse a version the sharers do not have? Today they write it for all of them.
6. Buffered or flushed writes for both?

## 10. Not traced

- The inside of `planNuGetMutation`, by instruction.
- The inside of `remediation.FixPlan`, beyond that it calls `UpdateVersion` (internal/remediation/plan.go:641) and that the Go and Maven fixes do too (gomod/fix.go:32, maven/fix.go:53).
- The lockfile writers' own resolution, which the ledger puts out of scope.
