# packages.config projects

Status: active
Owner: nulifyer (the supervisor session reviews and merges)
Repository: guget (Go module in `guget/`)
Base: main at f1a57817
Project: none; [one-update-flow](one-update-flow.md) holds the release state
Request source: the owner in chat, 2026-12-30: guget found no packages in an older Visual Studio .NET Framework 4.8 project whose references have `HintPath`s into `packages\`, where `msbuild` reported its vulnerabilities; "I have projects at work like this and want to manage them with guget"

## Goal
Guget manages the NuGet packages of projects that list them in `packages.config`: it shows them with their versions, updates and vulnerabilities, and edits them, with the same behaviour as for other projects where the format allows.

## Acceptance checks
- [ ] `list`, the TUI, `show`, `why` and `graph` show the packages of a `packages.config` project with current and newest version, vulnerabilities and deprecation, from the project's own sources
- [ ] Until editing is built, `update`, `add` and `remove` refuse such a project with exit 4 and a reason, and the TUI marks its rows read-only
- [ ] Not decided; see Risks and unknowns: what an edit writes, and what proves it matches the tool

## Scope
In: reading `packages.config` and `packages.<ProjectName>.config` beside a project file; the edit design; then the edits the owner agrees to.
Out: converting a project to `PackageReference`; running install scripts; building old-style projects.

## Current state
Phase: definition for editing; the read-only step is being built
Plan: 1. read-only listing (a worker builds it); 2. the owner's answers to the edit design (Risks and unknowns); 3. edits in stages, proposed: update of library-only packages (`packages.config`, `Reference` identity and `HintPath`, dependency moves; about 1,100 to 1,500 lines with a .NET metadata reader and a flat resolver), then add and remove, then a package's build imports, then analyzers, redirects, content files and transforms as the owner's projects need them
Dependencies: none
Integration: workers build in worktrees; the supervisor reviews, runs the full checks of TESTING.md and fast-forwards local main
Next action: review the read-only worker's branch when it returns; ask the owner the open questions

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Read-only listing first, editing after a design the owner agrees to | The listing is needed either way and closes the gap the owner hit; an edit touches several files per package | the owner's request; the supervisor's reply of 2026-12-30 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| At f1a57817 `guget list` on such a project prints `packages.config mutation is not supported` and an empty table | the supervisor's run on a scratch project | open until step 1 |
| What `nuget.exe update` and Visual Studio write, what MSBuild needs of a `Reference`, and what an oracle can prove | [research.md](packages-config/research.md), a worker's reading of NuGet.Client and runs under Mono; not rerun | input to the design |
| The design rules hold for edits: guget can fetch a `.nupkg` and read it in memory. They cannot cover install scripts (arbitrary PowerShell against Visual Studio), and restore needs `msbuild` or `nuget.exe`, which is the user-started restore | research.md | told to the owner |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |

## Risks and unknowns
- Asked of the owner, 2026-12-30, not answered: which kinds of packages the work projects use (libraries only, or content packages such as scripts and styles); whether editing must be in 2.0 stable; whether a package with `install.ps1` is edited with a warning, as `nuget.exe update` does without running it, or refused; whether an existing binding redirect is moved to the new assembly version.
- The supervisor's calls, for the owner to overrule: a dependency that must move goes to its own update target and is asked about once, as in every ecosystem (NuGet's own defaults differ by command); `packages.config` keeps its comments, order and encoding, unlike NuGet's writer; restore for these projects runs `msbuild -t:restore -p:RestorePackagesConfig=true` or `nuget restore`.
- Proof for removal, redirects, content items and analyzers needs Visual Studio samples: no command-line tool writes them. Whether the owner's VM may get Visual Studio is not asked.
