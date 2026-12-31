# packages.config projects

Status: active
Owner: nulifyer (the supervisor session reviews and merges)
Repository: guget (Go module in `guget/`)
Base: main at 5d871ec2
Project: none; [one-update-flow](one-update-flow.md) holds the release state
Request source: the owner in chat, 2026-12-30: guget found no packages in an older Visual Studio .NET Framework 4.8 project whose references have `HintPath`s into `packages\`, where `msbuild` reported its vulnerabilities; "I have projects at work like this and want to manage them with guget"

## Goal
Guget manages the NuGet packages of projects that list them in `packages.config`: it shows them with their versions, updates and vulnerabilities, and edits them, with the same behaviour as for other projects where the format allows.

## Acceptance checks
- [x] `list`, the TUI, `show`, `why` and `graph` show the packages of a `packages.config` project with current and newest version, vulnerabilities and deprecation, from the project's own sources
- [x] Until editing is built, `update`, `add` and `remove` refuse such a project with exit 4 and a reason, and the TUI marks its rows read-only
- [x] `update` moves library-only packages and leaves `packages.config` and the project file's `Reference` items as `nuget.exe update` does
- [x] `update` moves the package kinds the owner's projects have: content files (11 packages in the owner's project), install scripts (4), build imports (1)
- [ ] Content items, config transforms and kept files are compared with Visual Studio samples
- [ ] Binding redirects of moved assemblies end as Visual Studio leaves them
- [x] `add` and `remove` work for these projects

## Scope
In: reading `packages.config` and `packages.<ProjectName>.config` beside a project file; the edit design; then the edits the owner agrees to.
Out: converting a project to `PackageReference`; running install scripts; building old-style projects.

## Current state
Phase: edits built; Visual Studio samples and follow-ups
Plan: 1. read-only listing (done); 2. update of library-only packages (done, 3d567432..792efcb0); 3. content files, install scripts, analyzers and build imports (done, 67281476..f0498e61); 4. binding redirects, add and remove, linked SDK-style libraries, folded output (done, 22cd4f75..406198d3); 5. the 17 Visual Studio samples in the worker's report of 2026-12-31, then what they change; 6. the follow-ups under Findings
Dependencies: none
Integration: workers build in worktrees; the supervisor reviews, runs the full checks of TESTING.md and a run against `nuget.exe` under Mono, and fast-forwards local main
Next action: a worker records the Visual Studio samples in the Windows VM (running); the packages.config worker fixes `add` for a dependency whose newest version does not fit, then takes the samples

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Read-only listing first, editing after a design the owner agrees to | The listing is needed either way and closes the gap the owner hit; an edit touches several files per package | the owner's request; the supervisor's reply of 2026-12-30 |
| A `packages.config` that NuGet ignores is not read, and one warning names it | NuGet ignores the file when the project has a `PackageReference` item, is SDK style, or sets `RestoreProjectStyle=PackageReference`; listing it made its old versions hold back linked projects | `BuildTasksUtility.GetProjectRestoreStyle` in NuGet.Client; a577aab5 |
| An edit ends as `nuget.exe update` leaves the files; what only Visual Studio does (install scripts, analyzers) is not done and one warning says so; binding redirects follow Visual Studio | The owner's rule to follow the tools; the supervisor's reading for the two tools that differ | DECISIONS.md 2026-12-30-follow-the-tools |
| Content files and their items follow Visual Studio, not `nuget.exe`: an old file is deleted only when unchanged, a changed file stays with a warning, new files are written, and the project file's items follow; in a web project the config transforms go to `Web.config` | `nuget.exe update` loses files both versions have, edits no items, and under Mono writes `App.config` in a web project | the worker's observations and the supervisor's run, f0498e61 |
| guget keeps what NuGet's writers drop: a `Reference`'s `Aliases`, `Private` and `SpecificVersion`, the order of `packages.config` entries, comments, encoding | They are the user's own settings and do not change what builds; the supervisor's call, for the owner to overrule | the worker's report on 792efcb0 |
| A project whose adapter cannot write a package is left out with a warning, and the package moves in the other projects | A refusal in a `packages.config` project must not block an SDK-style project | 24ba41af |
| `guget restore` refuses a project that only has `packages.config`, and names `nuget.exe restore` and Visual Studio | `dotnet restore` does not restore these projects | dd1d57e6 |
| The first package of an old-style .NET Framework project goes in a new `packages.config`, as Visual Studio does by default; `--kind PackageReference` or `format` 1 in `NuGet.Config` gives the other | Follow the tools. v1.12.0 wrote a `PackageReference`, so `docs/upgrading.md` says it; the supervisor's call, for the owner to overrule | 848ba862; told to the owner 2026-12-31 |
| `remove` leaves the dependencies nothing else needs, and refuses a package another listed package needs | NuGet's uninstall has `RemoveDependencies` off by default | 848ba862; the supervisor's run on the MVC project |
| An existing `bindingRedirect` follows its strong-named assembly; guget adds none and warns once per project when a moved assembly has none | Visual Studio rewrites redirects and no command-line tool does; sample 7 can still change when one is rewritten | 5efd31c2 |
| An SDK-style library goes no further than the `packages.config` project that references it, by the linked-project rules; where guget cannot write the package there, the library stays | Same behaviour as for other linked projects | 406198d3 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| On an old-style .NET Framework 4.8 web project with seven packages, against nuget.org, `list` shows versions, update targets and vulnerabilities, `allowedVersions` holds a package inside its range, `why` shows the listed packages that need a package, `update PACKAGE` exits 4 with `guget does not edit packages.config`, and a bulk `update` skips the seven with one warning | the supervisor's run of the built binary at 5d871ec2 on a scratch project | done |
| An SDK-style library referenced by a `packages.config` project is held to it: a bulk update moves both to one version, and `update PACKAGE --file` on the library moves it alone with the linked-project warning | the supervisor's run on the MVC project with a netstandard2.0 library, 406198d3 | done |
| The owner's project has 11 packages with a `content` folder, 4 with `tools` and 1 with `build` | the owner's counts, 2026-12-30 | sets the order of stage 2 |
| Against nuget.exe 8.0.1 under Mono on a real net48 project with 15 packages from nuget.org: 8 of 11 single updates leave the same `Reference` items and entries; Polly and FluentValidation differ only in where added `Reference` items are placed; log4net (listed without a `Reference`) and StackExchange.Redis (a new dependency has analyzers) are refused. A bulk `nuget.exe update` changed nothing, because the newest AutoMapper does not support net48; guget moved six packages to versions that do and exited 7 with five refusals that do not name the package that stays | the supervisor's run of the built binary at 792efcb0, files in the session scratch folder | open: placement, the refusal lines, the listed package without a `Reference` |
| On a real MVC web project (12 packages from nuget.org with content, scripts, build imports and config transforms) a bulk `guget update` moved all 12 and exited 0: old content files deleted, new ones written, `Content` items renamed in place, `Import` and `Error` lines moved, `Web.config` given the packages' sections and redirects. `nuget.exe` under Mono cannot serve as the oracle for much of it: it fails on jQuery 3.7.1, writes `App.config` in a web project, and leaves files it should delete | the supervisor's run of the built binary at f0498e61 | needs Visual Studio samples |
| A bulk update of the MVC project now prints one line per package for its own files (`bootstrap 5.3.9: 38 files created, 9 deleted, 6 changed in App`), about 18 lines where it printed 77; the plan rows on stdout still name every file | the supervisor's run, 22cd4f75 | done |
| On the MVC project at 406198d3: existing redirects of Newtonsoft.Json and System.Web.Mvc follow their assemblies and an unrelated one is untouched; `add` writes the package, what it needs, `Reference`s, framework references, imports and content; `remove` takes them out again byte for byte; removing a package another needs exits 4 | the supervisor's runs with public packages in a scratch workspace | done |
| `update` writes a missing framework reference as `add` does; NuGet's update is an uninstall and an install, and the install adds them (`MSBuildNuGetProject.InstallPackageAsync`) | the supervisor's update of EntityFramework 6.2.0 to 6.5.2 on the MVC project, 3bf4e808; not yet seen in Visual Studio | done |
| The line of two spaces that removing EntityFramework leaves in `Web.config` is NuGet's own output, byte for byte | the worker's run of NuGet's code, fixture `remove-sections`, 7f4c723a; not rerun | recorded |
| `add` and `update` refuse a package with nothing for the project's framework, as NuGet does: `Microsoft.AspNetCore.App.Ref 11.0.1: the package has nothing for net48`, exit 4. A package with only analyzers and scripts (StyleCop.Analyzers) is still added | the supervisor's runs, ddc6de8c | done |
| `add Microsoft.AspNet.WebApi` is refused at every version in a project with Newtonsoft.Json 12.0.3: a dependency that is being added is tried only at its newest version (`Microsoft.AspNet.WebApi.Client` 6.0.0, which needs Newtonsoft.Json 13.0.1), where adding that package itself stops at 5.2.9 | the supervisor's run on the MVC project at ddc6de8c | open, sent to the worker |
| Known differences from NuGet that stay: Visual Studio skips a facade assembly the machine lacks and guget writes the `Reference`; guget refuses a package whose `lib` fits no framework even when its content fits; a new dependency is written at the newest version that fits, where Visual Studio's default writes the lowest | the worker's report on ddc6de8c; the supervisor's `add Serilog.Sinks.File` | recorded; the last is the supervisor's call, told to the owner |
| EntityFramework 6.5.1's `install.ps1` does not run on net45 and later, so guget warns of no script there | the worker's reading of `MSBuildNuGetProject.cs` and the package's files; not rerun | recorded |
| Serilog 4.4.2 ships `build/Serilog.targets`, and nuget.exe imports `build/netstandard2.0/*.targets` into a net48 project | the worker's report; not rerun | input to build imports |
| What `nuget.exe update` and Visual Studio write, what MSBuild needs of a `Reference`, and what an oracle can prove | [research.md](packages-config/research.md), a worker's reading of NuGet.Client and runs under Mono; not rerun | input to the design |
| The design rules hold for edits: guget can fetch a `.nupkg` and read it in memory. They cannot cover install scripts (arbitrary PowerShell against Visual Studio), and restore needs `msbuild` or `nuget.exe`, which is the user-started restore | research.md | told to the owner |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| `guget/internal/ecosystem/nuget` (`packages_config_package.go`, `packages_config_update.go`, `projectedit/packages_config.go`), `docs/project-support.md` (7f4c723a..ddc6de8c) | `update` adds missing framework references; a package with nothing for the framework is refused | gofmt, every vet and the race suite at ddc6de8c (48 packages ok); the supervisor's runs on the MVC project |
| `guget/internal/ecosystem/nuget` (`configmerge/redirect.go`, `packages_config_edit.go`, `NuGet.Config` `repositoryPath` and default format), `ecosystem.WarningManager`, `filePlan.stayed`, `ecoUpdate.heldBack`, `model.NeedsOf`, `guget/written_files.go`, `docs/project-support.md`, `docs/cli.md`, `docs/upgrading.md`, the guget skill (22cd4f75..406198d3) | Binding redirects follow their assemblies; `add` and `remove` for `packages.config` projects; SDK-style libraries held to the project that uses them; a package's own files fold into one output line | gofmt, every vet and the race suite at 406198d3 (48 packages ok); the supervisor's runs on a real MVC project; the worker's 13 real-package updates and 8 recorded add and remove cases against nuget.exe 8.0.1, not rerun. Not run on Windows, not compared with Visual Studio |
| `guget/internal/ecosystem/nuget` (`clrname` reads assembly identities, `packages_config_*.go`, `projectedit/packages_config.go`), `guget/file_plan.go`, `guget/ecosystem_update.go`, `guget/update_batch.go`, `guget/testdata/packages-config` (22 recorded cases), `docs/project-support.md` | `update` moves library-only packages; other kinds are refused with a reason | gofmt, every vet and the race suite at 792efcb0 (47 packages ok); the supervisor's run above. Not run on Windows; not compared with Windows `nuget.exe` or Visual Studio |
| `guget/internal/ecosystem/nuget` (content files, build imports, config transforms and the XDT subset), `guget/internal/edit` (files in new folders), `Dependency.HoldByHand`, `docs/project-support.md`, `docs/cli.md` (67281476..f0498e61) | `update` writes content files, build imports and config transforms; install scripts and analyzers get a warning; added `Reference` items are placed as nuget.exe places them; a bulk refusal names the package that stays; the `--include-pinned` hint shows only for holds it moves | gofmt, every vet and the race suite on the rebased branch (48 packages ok); the supervisor's run above; the worker's 13 real-package cases and about 7,000 random config merges against NuGet's own code, not rerun. Not run on Windows; not compared with Visual Studio |
| `guget/internal/ecosystem/nuget` (`msbuild` reads the file, `ConfigDependencies` lists it read-only), `guget/workspace_walk.go`, `docs/ecosystems/nuget.md`, the guget skill | The packages of `packages.config` projects are listed read-only; edits and restore are refused with a reason | gofmt, every vet and the race suite at 5d871ec2 (46 packages ok); the real-project run above. Not run on Windows, and not compared with `nuget.exe` or Visual Studio |

## Risks and unknowns
- Not answered by the owner: whether editing must be complete in rc.27. The edits the owner's package kinds need are built; the Visual Studio samples and the three open findings still hold rc.27 until the owner says otherwise.
- Answered on 2026-12-30 by the rule to follow the tools (DECISIONS.md 2026-12-30-follow-the-tools): a package with `install.ps1` is edited and a warning says the script did not run, as `nuget.exe update` leaves it; binding redirects end as Visual Studio leaves them; the supervisor may install Visual Studio on the VM to get samples.
- The supervisor's calls, for the owner to overrule: a dependency that must move goes to its own update target and is asked about once, as in every ecosystem (NuGet's own defaults differ by command); `packages.config` keeps its comments, order and encoding, unlike NuGet's writer; restore for these projects runs `msbuild -t:restore -p:RestorePackagesConfig=true` or `nuget restore`.
- Limits between listed packages hold updates since stage 1; `list` still does not flag a need that is already unmet; a project that sets `RestoreProjectStyle=PackagesConfig` and has `PackageReference` items still lists those items as editable.
- Item types and places, kept files, `Web.config` transforms and redirects are not compared with Visual Studio: no command-line tool writes them. Visual Studio is not installed on the VM yet. A library project with a new content file of unknown type is refused until then.
