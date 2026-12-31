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
- [ ] An edit writes what Visual Studio or `nuget.exe update` writes for the cases the owner agrees to, proved against the tool's own output; the cases are open in Risks and unknowns

## Scope
In: reading `packages.config` and `packages.<ProjectName>.config` beside a project file; the edit design; then the edits the owner agrees to.
Out: converting a project to `PackageReference`; running install scripts; building old-style projects.

## Current state
Phase: definition for editing; the read-only listing is on main (dd1d57e6..5d871ec2)
Plan: 1. read-only listing (done); 2. the owner's answers to the edit design (Risks and unknowns); 3. edits in stages, proposed: update of library-only packages (`packages.config`, `Reference` identity and `HintPath`, dependency moves; about 1,100 to 1,500 lines with a .NET metadata reader and a flat resolver), then add and remove, then a package's build imports, then analyzers, redirects, content files and transforms as the owner's projects need them
Dependencies: none
Integration: workers build in worktrees; the supervisor reviews, runs the full checks of TESTING.md and fast-forwards local main
Next action: brief a worker on stage 1 of the edits (update of library-only packages, proved against `nuget.exe update`)

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Read-only listing first, editing after a design the owner agrees to | The listing is needed either way and closes the gap the owner hit; an edit touches several files per package | the owner's request; the supervisor's reply of 2026-12-30 |
| A `packages.config` that NuGet ignores is not read, and one warning names it | NuGet ignores the file when the project has a `PackageReference` item, is SDK style, or sets `RestoreProjectStyle=PackageReference`; listing it made its old versions hold back linked projects | `BuildTasksUtility.GetProjectRestoreStyle` in NuGet.Client; a577aab5 |
| `guget restore` refuses a project that only has `packages.config`, and names `nuget.exe restore` and Visual Studio | `dotnet restore` does not restore these projects | dd1d57e6 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| On an old-style .NET Framework 4.8 web project with seven packages, against nuget.org, `list` shows versions, update targets and vulnerabilities, `allowedVersions` holds a package inside its range, `why` shows the listed packages that need a package, `update PACKAGE` exits 4 with `guget does not edit packages.config`, and a bulk `update` skips the seven with one warning | the supervisor's run of the built binary at 5d871ec2 on a scratch project | done |
| A project with `packages.config` that references an SDK-style project is not held to it: a bulk update moved the library's Newtonsoft.Json to 13.0.4 while the web project stays on 12.0.3. Restore does not refuse this for `packages.config`, but the app can fail at run time | the same run | open; a question for the edit design |
| What `nuget.exe update` and Visual Studio write, what MSBuild needs of a `Reference`, and what an oracle can prove | [research.md](packages-config/research.md), a worker's reading of NuGet.Client and runs under Mono; not rerun | input to the design |
| The design rules hold for edits: guget can fetch a `.nupkg` and read it in memory. They cannot cover install scripts (arbitrary PowerShell against Visual Studio), and restore needs `msbuild` or `nuget.exe`, which is the user-started restore | research.md | told to the owner |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| `guget/internal/ecosystem/nuget` (`msbuild` reads the file, `ConfigDependencies` lists it read-only), `guget/workspace_walk.go`, `docs/ecosystems/nuget.md`, the guget skill | The packages of `packages.config` projects are listed read-only; edits and restore are refused with a reason | gofmt, every vet and the race suite at 5d871ec2 (46 packages ok); the real-project run above. Not run on Windows, and not compared with `nuget.exe` or Visual Studio |

## Risks and unknowns
- Asked of the owner twice, not answered: which kinds of packages the work projects use (libraries only, content packages such as scripts and styles, build imports, analyzers), and whether editing must be in 2.0 stable. Stage 1 (update of library-only packages) is needed in every case.
- Answered on 2026-12-30 by the rule to follow the tools (DECISIONS.md 2026-12-30-follow-the-tools): a package with `install.ps1` is edited and a warning says the script did not run, as `nuget.exe update` leaves it; binding redirects end as Visual Studio leaves them; the supervisor may install Visual Studio on the VM to get samples.
- The supervisor's calls, for the owner to overrule: a dependency that must move goes to its own update target and is asked about once, as in every ecosystem (NuGet's own defaults differ by command); `packages.config` keeps its comments, order and encoding, unlike NuGet's writer; restore for these projects runs `msbuild -t:restore -p:RestorePackagesConfig=true` or `nuget restore`.
- Not built in the listing: limits between the packages `packages.config` lists are not assessed (a listed package below what another listed package needs is not flagged); a project that sets `RestoreProjectStyle=PackagesConfig` and has `PackageReference` items still lists those items as editable.
- Proof for removal, redirects, content items and analyzers needs Visual Studio samples: no command-line tool writes them. Visual Studio is not installed on the VM yet.
