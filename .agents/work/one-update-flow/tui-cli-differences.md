# Where the TUI and the CLI still differ

Code read at `0b411e67`. Paths are relative to `guget/` unless they start with `docs` or `.agents`. The owner's rule is that both are "two interfaces to trigger the same actions", with the same behavior and the same code (DECISIONS 2026-12-28-two-interfaces).

I found 25 differences outside the CLI's NuGet path. 17 are small to fix, 7 medium, 1 large. Choosing versions for an update already runs the same code. Most differences come before or after that step.

How to read the tables:

- **Evidence.** "Run" is a small test against fake registries on localhost, run and discarded. "Read" is code reading only.
- **Size** is my estimate for making the CLI use the TUI's code. Small is under 50 lines.

## Part 1. Differences by action

### Do they run the same code?

| Action | TUI | CLI | Choose | Plan edits | Write |
| --- | --- | --- | --- | --- | --- |
| Update one | `u`, `U`: `updateEcoPackageAsked`. `v`: `applyEcoVersion` | `update PACKAGE`, `--version`, `--file`, `--all`: `planEcoUpdateCommand` | Same, `settleEcoPackage` | Same, `ecoUpdate.makeChanges` | Two: `writeEcoChanges`, `applyMutation` |
| Update all | `Ctrl+U`: `pressUpdateShown`, `planShownUpdate` | `update`: `runUpdateOutdated`, `settleEcoUpdate` | Same, `settleEcoPackages` | Same | Same, `writeUpdateBatch` |
| Add | `/`: `addEcoPackageKinds` | `add`: `planEcoAddCommand` | Two, row 10 | Same, `planEcoAddFrom` | Two, as for update one |
| Remove | `d`: `removeEcoPackage` | `remove`: `planEcoRemoveCommand` | No choice | Same, `planEcoRemove` | Two |
| Adopt a LibMan copy | `u`, `v`: `adoptEco` | `add NAME --file`: `planEcoAdoptCommand` | Same, `Adopter.Adopt` | Two, row 18 | Two |
| Restore | `r`, `R`: `startRestore`, `restoreEcoProjects` | `restore`, `--restore`: `planNuGetRestore`, `planEcoRestoreEdited` | No choice | Same `Restorer.Restore`, two callers | Two runners, row 19 |
| Transitive fix | `T` shows it: `assessEcoTransitive` | `update PACKAGE`: `planTransitiveFixCommand` | Same, `fixPlan` | CLI only | CLI only |
| List, show | Rows, detail panel: `ecoRows`, `settleRows` | `list`, `show`: `ecoListRows` | Same row model. Only the TUI settles, row 23 | None | None |
| Search | `/`: `ecoSearchStream` | `search`: `ecoSearchFrom` | Two, row 25 | None | None |
| Sources | `s`: `ecoRegistries` | `sources`: `runSources` | Same outside NuGet | None | None |

`TestSingleUpdatesWriteTheSameVersions` and `TestCtrlUAndUpdateWriteTheSameVersions` compare the versions both sides write. The differences below are cases those tests leave out or exempt.

### Update one package

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 1 | `one` pins `a = "=1.0.0"`, `two` has `a = "1.0.0"`. `u` on All Projects or `U` asks, and yes moves both. `update a` moves `two`, skips the pin, and asks nothing, on a terminal too. | tui_ecosystem_actions.go:`updateSkipsPins`, `confirmPinsAsked`. cli_ecosystem_update.go:`planEcoUpdateCommand` (`skipPins`) | Run without a terminal. That it stays silent on one is read | Fixed, 5b62aa27 to d1814077 |
| 2 | Both projects have `a = "~1.0.0"`, and 1.0.4 and 2.0.0 exist. `u` writes `~1.0.4`. `update a --include-pinned` writes `~2.0.0`. With `>=1.0.0 <1.1.0` in one project and `^1.0.0` in the other, `U` updates the second and the CLI refuses both, exit 4. | tui_ecosystem_actions.go:`ecoKeyPick`. cli_ecosystem_update.go:`planEcoUpdateCommand` (`UpdatePastHolds`) | Run | Fixed, 5b62aa27 to d1814077 |
| 3 | `one` has `~1.0.4`, already the newest inside. `two` has `~1.0.0`. `u` on All Projects writes `~1.0.4` in `two`. `update a --file one/Cargo.toml --file two/Cargo.toml` exits 4 and writes nothing. | tui_ecosystem_actions.go:`updateEcoPackageAsked` decides for the row. `planEcoUpdateCommand` (`pick`) decides per declaration, then `pinRefusal` | Run | Fixed, 5b62aa27 to d1814077 |
| 4 | `one` has `>=1.0.0 <1.1.0`, `two` has `^1.0.0`. Picking 2.0.0 with `v` refuses both. `update x --version 2.0.0` writes `two` and skips `one`, exit 0. | tui_ecosystem_manage.go:`applyEcoVersion` (`holdRefusal`). `planEcoUpdateCommand` (`skipPins`) | Run | Fixed, 5b62aa27 to d1814077 |
| 5 | One of a package's sources fails. `u` asks "Update anyway?" with Cancel focused. `update` writes, warns and exits 7. | tui_ecosystem_actions.go:`updateEcoPackageAsked` (`unansweredOf`). cli_ecosystem_update.go:`planEcoUpdateCommand` (`unansweredWarning`) | Run | Fixed, 5b62aa27 to d1814077 |
| 6 | `update x --version 9.9.9` writes `^9.9.9`, exit 0, though no registry has it. `v` lists published versions only. `add --version` refuses it. | tui_ecosystem_overlays.go:`ecoVersionPicker`. `planEcoUpdateCommand` | Run for the CLI, read for `v` | Fixed, 386105de: `update --version` refuses it with exit 4 |
| 7 | `web` has `x` in `dependencies` and `devDependencies`. `u` in that project updates the selected row's section. `update x --file web/package.json` updates both. | tui_ecosystem_manage.go:`ecoScopeRefs` over internal/model/model.go:`Build`. cli_ecosystem_ops.go:`ecoDeclarations` | Run | Fixed, cd33df2b |

Row 1 goes against 2026-12-28-single-update-asks, which says `update PACKAGE` asks when it crosses a pin. The CLI already has the parts, `confirmNeeded` and `--include-pinned`.

Row 6 is deliberate. The comment on `assessToolPicks` says `--version` asks no registry for a check. It needs the owner's word before a change.

For row 7, nothing in the CLI can name one section. Either `update` takes `--kind`, or `u` moves all sections.

### Update all packages

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 8 | A Go module has `b v1.0.0 // indirect`. `Ctrl+U` moves it to v1.1.0. `update` leaves it, unless the same module also moves as a direct one. | tui_update_shown.go:`planShownUpdate`. cli_update_settle.go:`settleEcoUpdate`, `alsoMoving`. cli_update_outdated.go:`runUpdateOutdated` | Run for `Ctrl+U`. Existing case "Go modules, one listed for another", bulk_same_versions_test.go:429 | Fixed in efa31489 |

This confirms the known difference (b). `list --outdated` lists the indirect row too, and `list --outdated --direct` is what `update` follows today.

### Add

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 9 | Two targets, and the adapter refuses one. The TUI adds to the other and says `1 not added: reason`. `add` writes nothing and exits 4. | tui_ecosystem_manage.go:`addEcoPackageKinds`. cli_ecosystem_manage.go:`planEcoAddCommand` (`plan.refused > 0`) | Read. My test could not build a refusing target | Small |
| 10 | The version offered. Feed: 3.0.0-rc.1, 2.1.0 deprecated, 2.0.0 not usable here, 1.0.0. The picker starts on 1.0.0 under every update target. With no recommended version, `add` chooses 2.1.0 under `compatible-stable` and `stable`, and 3.0.0-rc.1 under `compatible`. | tui_ecosystem_overlays.go:`defaultCursor`. internal/model/versions.go:`ChooseAdd` | Run on the two functions, not on the commands | Fixed, c9950b54 |
| 11 | From All Projects, a chosen project's registries lack the version. `add` checks every target and exits 4. The TUI checks none of them, because the picker lists the versions of the project that found the package. | tui_ecosystem_manage.go:`chooseEcoTargets`, `addInPlaces`. cli_ecosystem_manage.go:`planEcoAddCommand` (`versionPublished`) | Read | Fixed, f3c449ff |
| 12 | One target lacks the chosen section. The TUI passes the section on, and the adapter refuses that target alone. `add --kind` exits 1 for all. | tui_ecosystem_manage.go:`addKinds`. ecosystem_manager.go:`addKind` | Read | Fixed, 57666cc5 |
| 13 | A project declares `x` in `dependencies`. `add x --kind devDependencies` adds it there too. The TUI refuses, or disables that project in its list. | tui_section_search.go:`chooseEcoResult`, tui_ecosystem_manage.go:`chooseEcoTargets`. `planEcoAddCommand` | Read | Fixed, 4b125db9: `/` moves it, as `add --kind` does |

Row 9 confirms the known difference (a) by reading only.

For row 11, the TUI needs the CLI's check. In row 10 neither side is right. The picker ignores the update-target setting, and `ChooseAdd` takes a deprecated version while a usable one exists. I would give both `ChooseAdd`, and make it pass over deprecated versions.

### Remove

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 14 | `one` and `two` have `x`, and an override in `one` refers to `$x`. `d` removes it from `two` and says `1 not removed: reason`. `remove x --all` writes nothing and exits 4. | tui_ecosystem_manage.go:`removeEcoPackage`. cli_ecosystem_manage.go:`planEcoRemoveCommand` | Run | Small |
| 15 | `x` is in `dependencies` and `devDependencies` of one project. `d` removes the selected row's. `remove x --file web/package.json` removes both. | As row 7 | Run | Fixed, cd33df2b |

Row 14 confirms the known difference (a) for removal.

### LibMan copies

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 16 | A library copied into `wwwroot/lib`. `u` offers to add it to `libman.json`. `update NAME` refuses it as read-only, and only `add NAME --file` adopts it. | tui_ecosystem_adopt.go:`adoptEco`. cli_ecosystem_update.go:`readOnlyRefusal` | Read for `update`. `TestUAdoptsACopiedLibraryAfterAQuestion` for `u` | Fixed, 6db284f2 |
| 17 | `u` asks before it writes. `add` writes at once, on a terminal too, and has no exit 4 or flag for the question. | tui_ecosystem_adopt.go:`handleAdoptPlanned`. cli_ecosystem_manage.go:`planEcoAdoptCommand` | `TestAddAdoptsACopiedLibrary`, and read | Small |
| 18 | I found no visible difference. The TUI writes the adapter's changes as they are. The CLI sends them through `ecoChangePlan` and records the name for the next restore. | `applyAdoption`. `planEcoAdoptCommand`, `finishEcoEdit` | Read | Small |

### Restore

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 19 | In a mixed workspace `R` starts .NET and the other ecosystems at the same time. `restore --all` runs .NET first, then the others. | tui_actions.go:`startRestore`, `runRestoreSteps`, tui_ecosystem_refresh.go:`runLockfileSteps`. cli_restore.go:`runRestorePlan` | Read | Medium |
| 20 | After an edit of a shared file, `r` also restores the projects it affects and regenerates a locked `packages.lock.json`. `guget restore --file` in a later run does only the named project, without `--force-evaluate`. `--restore` on the edit itself matches `r`. | tui_actions.go:`pendingRestoreChanges`. cli.go:`runRestore`. docs/cli.md:1190-1198 | Read | Large |
| 21 | npm skips an install script. The TUI names the package in a notice. The CLI prints npm's own output and no line of its own. | ecosystem_refresh.go:`noticeOf`, used in `runLockfileSteps`. cli_restore.go:`runRefresh` | Read | Fixed, e0a34f21 |

Row 20 comes from state. The TUI remembers its unrestored edits, and a CLI run remembers nothing. I would leave it and call it an exception, unless `restore` learns to see a stale lock file by itself.

### Transitive fixes

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 22 | `update PACKAGE` applies the best usable fix. The TUI has no key for it. `T` shows the plan and a `guget update` command to run, for at most 20 packages. | tui_transitive.go:`transitiveFindingLines`, `fixCommand`, `ecoTransitivePlanLimit`. cli_transitive_fix.go:`planTransitiveFixCommand` | Read | Fixed, 6355db0f: `u` in `T` applies the fix through `readTransitiveFix` and `plan`, which the CLI uses; `t` has no cursor and no `u` |

The comment on `fixCommand` is out of date. It says `update` without `--file` is refused.

### List and show

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 23 | `plugin ^1.0.0` allows only `host ^1.0.0`. Feed: host 1.0.0, 1.5.0, 2.0.0. The TUI row shows `1.5.0 (2.0.0)`. `list --outdated` shows `updateTarget` 2.0.0. `update host` writes 1.5.0. Without 1.5.0 in the feed the TUI shows `(2.0.0)`, `list` still says 2.0.0, and `update host` exits 4. | tui_settled_rows.go:`settleRows`. cli_ecosystem_ops.go:`ecoListRowOf` (`row.UpdateTarget`) | Run, and `TestACappedRowOffersTheLowerVersion` | Fixed, 57e43ae9 |

`show` builds its rows the same way, by reading. docs/cli.md:641 says `update` can write an older version than `list` shows, for NuGet. 2026-12-28-rows-show-what-u-writes settles what the TUI does, and by the two-interfaces rule `list` should follow.

### Search, sources and settings

| # | What a user sees | Code | Evidence | Size |
| --- | --- | --- | --- | --- |
| 24 | A Go search. The CLI can warn that the versions come from pkg.go.dev, not from the first `GOPROXY` entry. The TUI does not. | cli.go:`runSearch`. internal/ecosystem/gomod/manager.go:`SearchNote` | Read | Fixed, 6ef57b13 |
| 25 | Several projects with different registries. The TUI lists results in the order the registries answer, the CLI in the order of the projects. Both put an exact name first. | ecosystem_manager.go:`ecoSearchStream`, `ecoSearchWith` | Read | Small |

I found no difference in sources outside NuGet. Both read `ecoRegistries`.

Settings give both sides the same update target, `effectiveSettings` in `cliUpdateTarget` (cli_assessment.go:35) and `builtFlags.UpdateTarget` (main.go:293). Both take `--include-ignored`. Pins outside `update PACKAGE` follow the same rule. `Ctrl+U` and `update` skip them.

### What only one side has

| Only in the TUI | Only in the CLI |
| --- | --- |
| `t` declared dependencies, `n` release notes | |
| Choosing where a central version goes when adding | `--include-pinned` for `update` without a package |
| A queue of changes, and lockfile moves kept until `r` | `--update-target` and `--ecosystem` for one run |
| | A new Python section through `add --kind`, `list --include-transitive`, `detect`, `config`, `completion`, JSON and TSV |

`T` pairs with `graph` and `why`, and `v`'s list with `show --versions`. I did not compare their contents. The TUI only announces a new Guget release, and `self-update` installs it.

### Only the way of asking or printing differs

These are expected and not counted.

| Case | TUI | CLI |
| --- | --- | --- |
| Other packages must move too | y/n question | y/n on a terminal. Else exit 4 with `alsoUpdates`, and `--include-needed` |
| Remove from several projects | y/n question | y/n on a terminal. Else exit 4 with `removesFrom`, and `--all` |
| Update all | One question | None. `--dry-run` shows the plan |
| Which project to add to | Project list | Numbered list, or exit 4 with `couldTake`, and `--file` |
| Which ecosystem to search | Starts on the first, `Tab` moves | Numbered list, or exit 4 with `couldSearch`, and `--ecosystem` |
| A lockfile move that waits | Kept for `r` | The same command with `--restore` |
| A move the restore did not make | Notice | Warning, exit 6 |
| Results and reasons | Status line and log | Rows, warnings, JSON |

### Only from the CLI's NuGet path

Step 6 is moving this path. I list these and go no further. The [NuGet report](nuget-cli-gap.md) has the output for its cases B1 to B5 and R1 to R16.

| Difference | Where |
| --- | --- |
| `update` runs one nested update per package, and a failed write stops the ecosystems after it | cli_update_outdated.go, ledger |
| Another package's upper limit is not asked about (B1). Needs are missed with two target frameworks (B2) | cli_update_needed.go |
| Two sources stop a central pin (B3). Per-framework definitions fall behind (B4) | cli_ecosystem_ops.go, cli_linked.go |
| A property two packages share (B5, R5) | cli_update_shared.go |
| `Sub` pinned, `Auto` 2.0.0 needs it. `Ctrl+U` moves `Auto` to 1.5.0, `update` leaves it | Ledger finding |
| Each framework's own newest version | `TestCLIUpdateGivesEachFrameworkDefinitionItsOwnNewest`, skipped |
| A bounded range is left with a warning (R8). `add` of a package already there exits 0 (R15) | `planNuGetMutation` |
| `add` for several targets chooses with `chooseAddVersion`. The TUI uses the adapter's `AddVersion` for one project | cli_update_outdated.go |
| Inherited and `GlobalPackageReference` references exit 4 on `remove`, and the TUI can remove them from All Projects | docs/cli.md:1112-1115 |
| `search` has its own code, sorts by name and lists an ID once. The TUI lists it once per source | cli.go:`searchNuGet` |
| `sources` lists the configured sources from the scan, not `ecoRegistries` | cli.go:`runSources` |
| `list` shows `PackageDownload` rows. The TUI hides them | tui_ecosystem_rows.go:`ecoRows` |

### What I would fix first

1. Row 23. Scripts and agents read `updateTarget`, and it can name a version `update` refuses to write.
2. Row 1. It breaks a decision the owner confirmed, and a user on a terminal gets only a warning.
3. Rows 9 and 14. The rule is settled, the change is small, and it belongs in step 6's add and remove stages.
4. Row 2. `--include-pinned` crosses a major version where `u` would stay inside the range.
5. Row 10. Two functions choose the same thing, and `add` can write a deprecated version.

## Part 2. Update-target names

### What Guget accepts today

There are three values and no aliases. Any letter case works (internal/updates/policy.go:42).

| Name | Accepted in | Checks what the project can use | Prereleases for a stable reference | Reference already on a prerelease |
| --- | --- | --- | --- | --- |
| `compatible-stable`, the default | Setting, `GUGET_UPDATE_TARGET`, `--update-target` | Yes | No | Follows newer prereleases until a newer stable version is listed |
| `compatible` | Same | Yes | Yes. For npm, not past the `latest` tag | Always follows |
| `stable` | Same | No. The choice also ignores pinned ranges and other packages' limits, though the update can still hold the move back | No | As `compatible-stable` |
| `--latest` | `add`, `update` | As the update target | As the update target | As the update target |
| `--latest-compatible` | `add`, `update` | As `compatible-stable` | No | As `compatible-stable` |
| `--version V`, `v` | `add`, `update`, TUI | No | Writes what was named | Writes what was named |
| `--prerelease` | `search`, NuGet only | Not relevant | Shows them | Not relevant |

Under every value, an update never goes below the version in use, and a Python package with only prereleases is offered one (internal/updates/choose.go, `specChecks`).

| Where | Lines |
| --- | --- |
| Values and rules | internal/updates/policy.go:36-64, internal/updates/choose.go:582-650 |
| Setting | settings.go:26, 77 |
| Flags and checks | cli_spec.go:176, cli.go:318-321, 341-350, cli_assessment.go:35 |
| Help text | cli.go:60, 70, 118, 227, 239-242, cli_help.go:313, tui_keys.go:143-190 |
| Docs | docs/settings.md:88-135, 200-240, docs/cli.md:299-311, 563-583, 1016-1020, 1367-1377, 1490-1492, docs/tui.md:161-171, 265-275, 1250, docs/upgrading.md:32-47 |
| Skill | skills/guget/SKILL.md says "update target" and names no value |

### Where docs, help and code disagree

| Name | Disagreement |
| --- | --- |
| `stable` | docs/settings.md:208 says "The latest version, whatever the ecosystem's check says". docs/tui.md:1250 says "the latest stable version". The code leaves prereleases out. |
| `stable` | docs/settings.md:98 says it is what `dotnet package update` writes. docs/settings.md:117-120 and docs/cli.md:571-573 give the exception for a reference on a prerelease. |
| `stable` | 2026-12-28-no-latest-stable-action says no key or flag writes the latest stable version regardless of compatibility. `--update-target stable` does, and docs/upgrading.md:42 recommends it for that. |
| `compatible-stable` | The comment at internal/updates/policy.go:13-16 says the spec must allow the version. docs/settings.md:206 says "inside the declared range or past it", and the code agrees with the docs for every ecosystem but Go. |
| `compatible` | docs/settings.md:207 says prereleases count too. For npm they do not once the registry has a `latest` tag. `^1.0.0`, tag 1.5.0 and 2.0.0-rc.2 listed gives 1.5.0. Run on the row model. Lines 228-230 describe the tag rule but not this result. |
| `--latest` | The word means "newest" elsewhere. Here it means the update target. docs/cli.md:581 already needs a note. |
| `latestVersion` | docs/cli.md:387 says prereleases included. docs/cli.md:1373 says it is the recommended version outside NuGet. |
| Update target in the TUI | The sample question at docs/tui.md:403 says "to the latest stable version". The code says "to the update target" (tui_update_shown.go:1029). |
| `a/A stable/all` | docs/tui.md:1560 still lists the removed keys. |

Two more stale passages turned up. docs/tui.md:199 says `U` goes past a pinned range, and `U` does so only when nothing newer is inside. docs/cli.md:600-603 says `U` chooses one target for all projects, and the case "U from one project" in single_same_versions_test.go gives each project its own.

### What the words mean elsewhere

| Tool | Word | Meaning |
| --- | --- | --- |
| [npm](https://docs.npmjs.com/cli/v11/commands/npm-dist-tag) | `latest` | The tag a plain install takes. Publishing moves it unless `--tag` is given, so it is usually stable, by habit and not by rule. |
| npm | `next`, `beta`, `rc` | Tags a project may choose to publish. npm gives them no meaning. |
| [dotnet package add](https://learn.microsoft.com/en-us/dotnet/core/tools/dotnet-package-add) | `--prerelease` | Allows prereleases. The command checks frameworks first. |
| [dotnet package update](https://learn.microsoft.com/en-us/dotnet/core/tools/dotnet-package-update) | no word | "the highest version available". The page does not mention prereleases. |
| [cargo update](https://doc.rust-lang.org/cargo/commands/cargo-update.html) | no word | Moves `Cargo.lock` inside the declared requirements. [Prereleases](https://doc.rust-lang.org/cargo/reference/specifying-dependencies.html) count only when the requirement names one. |
| [cargo upgrade](https://github.com/killercup/cargo-edit) | `--compatible`, `--incompatible` | Whether the version is SemVer compatible with the declared one. This is not what Guget's `compatible` means. |
| [pip install](https://pip.pypa.io/en/stable/cli/pip_install/) | `--pre` | Includes prereleases and development releases. A specifier that names one includes them too. |
| Maven | `RELEASE`, `LATEST` | Newest release, and newest of any kind with snapshots. Maven 3 [dropped both for plugins](https://issues.apache.org/jira/browse/MNG-4205). From a search summary, not the reference docs. |
| [Gradle](https://docs.gradle.org/current/userguide/component_metadata_rules.html) | `latest.release`, `latest.integration` | Highest version with status `release`, and highest of any status. |
| [Go](https://go.dev/ref/mod) | `@latest` | Highest release, or highest prerelease when there is no release. |
| Go | `@upgrade`, `@patch` | `latest` but never lower than now. Newest with the same major and minor version. |

`latest` mostly means the newest stable version, with no promise that the project can use it. Words for prereleases include stable versions too.

### Proposal for the owner

This is a proposal. Nothing here is decided or built.

| Name | Aliases | Which versions count | Offers one the project cannot use | Definition | Change |
| --- | --- | --- | --- | --- | --- |
| `stable`, the default | `compatible-stable` | Stable only | No | The newest stable version this project can use. | **`stable` changes.** `compatible-stable` keeps its meaning. |
| `rc` | none | Stable, and prereleases from rc up | No | The newest version this project can use that is stable or a release candidate. | New |
| `beta` | `preview` | Stable, and prereleases from beta up | No | The same, with betas, previews and milestones too. | New |
| `prerelease` | `unstable`, `compatible` | Stable and every prerelease | No | The newest version this project can use, of any kind. | `compatible` keeps its meaning, except that npm looks past the `latest` tag. |
| `latest` | none | Stable only | Yes | The newest stable version, even when this project cannot use it. | New name for what `stable` does today. |

Rules for all of them:

- A reference already on a prerelease keeps following prereleases until a newer stable version is listed, as today.
- Only `latest` chooses past pinned ranges and other packages' limits, as `stable` does today.
- `rc` and `beta` need one written table of labels per ecosystem. I would count `preview` and `milestone` as beta, and count `alpha`, `dev`, `canary`, `nightly`, `SNAPSHOT` and any unknown label only under `prerelease`.
- These names are not npm dist-tags. `beta` means the label in the version, whatever the registry's `beta` tag says.

What a v1.12.0 script sees. There, `--update-target stable` needed `--latest` and a scope, and worked for `update` only (`git show v1.12.0:guget/cli.go`, lines 151-217).

| Script | At `0b411e67` | With the proposal |
| --- | --- | --- |
| `update P --all --latest --update-target stable` | Still chooses the newest stable version. It can now exit 4 when other packages must move. | Exit 0 with an older version when the project cannot use the newest. No error tells the script. |
| The same with `latest` | Exit 1, unknown value | Today's `stable` |
| `update-target = "stable"` in the settings file | Today's `stable`, in the TUI too | The new, safer `stable` |

The silent change is the cost. I would still take it in 2.0, with a line in docs/upgrading.md and a warning whenever `stable` passes over a newer version. The first name people try should be the safe one. If that is too much, keep `stable` as it is, add only `rc`, `beta` and `prerelease`, and no script changes.

Questions for the owner:

1. May `stable` change its meaning in 2.0?
2. Should `latest` exist at all? 2026-12-28-no-latest-stable-action removed every key and flag that ignores compatibility, and `--version` covers a single package.
3. If `latest` exists, `--latest` beside `--update-target latest` is confusing. `--latest` equals no flag, so it could be deprecated. v1.12.0 scripts use it, so I would not remove it.

## What I could not determine

| Question | What would settle it |
| --- | --- |
| Row 9 with real output | A fixture where an adapter refuses one of two add targets. The fake Python adapter supports no adding. |
| Whether `applyEcoVersion`'s check that every spec can be rewritten ever changes a result | A spec that is editable, not held, and not rewritable. In my one try, `>=1.0.0 <1.1.0 \|\| 1.0.4`, both sides skipped it as read-only. |
| Whether row 19's order ever changes a result | A workspace where one ecosystem's restore reads the other's output. I ran no restore. |
| Whether `graph`, `why` and `show --versions` print what `T` and `v` show | A comparison like the ones above. |
