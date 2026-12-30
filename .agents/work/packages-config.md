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
Plan: 1. read-only listing (a worker); 2. facts on what NuGet writes for these projects (a research worker), then the supervisor's edit design and questions to the owner; 3. edits in the steps the owner agrees to
Dependencies: none
Integration: workers build in worktrees; the supervisor reviews, runs the full checks of TESTING.md and fast-forwards local main
Next action: review the read-only worker's branch and the research worker's report when they return

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Read-only listing first, editing after a design the owner agrees to | The listing is needed either way and closes the gap the owner hit; an edit touches several files per package | the owner's request; the supervisor's reply of 2026-12-30 |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| At f1a57817 `guget list` on such a project prints `packages.config mutation is not supported` and an empty table | the supervisor's run on a scratch project | open until step 1 |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |

## Risks and unknowns
- What an update must write besides `packages.config`: `HintPath`s, the assembly identity in `Reference`, imports of a package's build files, content files and their transforms, binding redirects. The research step settles what `nuget.exe update` and Visual Studio each write.
- What counts as proof: `nuget.exe` runs only on Windows or Mono. Assumed: the owner's VM `guget-win11`, or a container with Mono.
- Not asked yet: which kinds of packages the owner's projects use (libraries only, or packages with content files such as scripts and styles), and whether editing must be in 2.0 stable.
