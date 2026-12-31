# Best-in-class ecosystem support (guget 2.0)

Status: active
Owner: nulifyer
Repository: this one (Go module in guget/, extension in vscode-guget/)
Base: main
Project: none; follows [ecosystem-parity](../archive/ecosystem-parity.md)
Request source: user, 2026-12-04: "go ahead and handle this stuff, have proper tests where we can, again this will need to be a first-class tool for handling packages in each eco system"

## Goal
Every ecosystem guget covers (NuGet, npm/pnpm/yarn/bun, LibMan, Go, Cargo, Python, Maven/Gradle) is at least as good as its native tools for list, outdated, vulnerable, update, add, remove, restore, search, auth and sources, under one design. Ship it as guget 2.0.0 when the owner says so.

## Acceptance checks
- [x] Privacy and correctness fixes, each with a test.
- [x] Per-ecosystem auth and source blockers closed.
- [x] One vocabulary across CLI, TUI and help.
- [x] Update model: update target, latest stable, prerelease rule, change labels, compatibility.
- [x] NuGet is an adapter; one row model for TUI and CLI.
- [x] Transitive packages assessed in every ecosystem, with `why` paths and fix plans.
- [x] Lockfiles written by guget ([native-lockfiles](../archive/native-lockfiles.md)).
- [x] Long-running tools show progress, can be cancelled, time out, and never block input; the log reads as a history.
- [x] Fable's gate reviews against v1.12.0 ran three rounds on Linux and the Windows VM; every blocker and before-stable finding is fixed.
- [x] VS Code extension checked against a 2.0 release binary (rc.23, on Linux).
- [x] The npm lockfile writer matches npm 12.
- [ ] The release commit is green: race suite, CI, Integration, and the tests on the Windows VM.
- [ ] v2.0.0 tagged on the owner's word, with hand-written notes that link docs/upgrading.md.

## Scope
In: guget/ Go module, docs/, skills/guget, installers, vscode-guget.
Out: publishing packages, SDK/toolchain/global tool upgrades, packages.config, a 1.12.x backport.

## Current state
Phase: release candidates until the owner says stable (2026-12-31). The newest v2.0.0-rc tag is the newest pre-release.
Plan: the owner tried rc.27 and it works on their `packages.config` project (2026-12-31). What that day's checks found is fixed on local main after the rc. Left: push main, green CI and Integration, and the tag v2.0.0-rc.28, on the owner's word. The release notes wait for stable.
Dependencies: the owner's word for stable.
Integration: everything is on local main; an rc is tagged only on a commit with green CI and Integration. At a4ab7fde: gofmt, every vet and the race suite (48 packages ok); the suite on the Windows VM (48 ok, the main package 510 s); the built binary on scratch workspaces for the LibMan and exit 4 cases; the v1.12.0 comparison at 2bf06315 (423 scenarios, 268 differ, the new one being `add` with two projects, exit 1 to 4, which the guide names; a 424th scenario for another ecosystem's form of name was added after). At 351ee61d, which differs in the CLI's choice of project and ecosystem only: the 31 Visual Studio samples with real packages; the TUI in the legacy Windows console (`u`, `Ctrl+U`, `r` on a `packages.config` project).
Next action: the owner says go; then push main, wait for CI, run Integration, and tag v2.0.0-rc.28.

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| Project-wide choices are in [DECISIONS.md](../DECISIONS.md) | They bind work after 2.0 | |
| A clicked project gets its own VS Code tab when its folder has others | A running guget cannot be told to select another project | vscode-guget/src/sessions.ts |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| A pin with an `Update` under a framework condition moves in one entry only, and restore fails with NU1109; the same for a conditional central pin that is not counted as a limit | Y6, X5 (stable-2.0-rc21) | later |
| In a workspace member's directory guget reads every member's documents (1502 requests against 7) | N3 (REPORT-final.md) | later |
| A linked .NET project outside the directory guget runs in is left lower without a warning, and restore fails with NU1605 | C5 (REPORT-cli.md) | later; the rest of C5 is fixed in 22ff1c9e |
| npm `overrides` that replace a peer are not read; two hold warnings name each other; npm's own color setting beats `--no-color` | C7, C11, C9 (REPORT-cli.md) | later |
| LibMan offers a version that lacks files libman.json names; npm `--version` below the installed one reports a lockfile move that did not happen; NuGet `--version` writes one package without a warning | N6, N7, N8 (stable-2.0-rc21/REPORT-parity.md) | later |
| `list --outdated` peaks at twice v1.12.0's memory; idle CPU rose since rc.14 | N10, R4 (stable-2.0-rc21) | later |
| Ctrl+U leaves one Go module for a second press; self-update leaves guget.exe.old on Windows | R5, R8 (stable-2.0-rc21/REPORT-tui.md) | later |
| Small wordings and stray warnings; shell completion offers no project names | N9 (REPORT-final.md), R9 (REPORT-tui.md) | later |
| Cargo: a failed `--restore` reported `unchanged` beside exit 6 | ripgrep runs, 2026-12-17; at 7ba5b348 `update --restore` on a project whose `cargo fetch` fails prints `changed`, the tool's error and exits 6, and the lockfile warning prints once (rust 1.99.1 container) | not reproduced, closed |
| One project's `u` may pass a sibling's `engines.node` on a shared catalog entry | suspicion, untested | open |
| `update --all` is slow on big repositories (sqlmodel 22 s to dialogporten 396 s) before the shared lockfile work of 2026-12-21 | real-repository runs, 2026-12-20 | measure again |

The reports are on the owner's machine only, in ~/.cache/claude-guget-briefs under stable-2.0-rc21 and stable-2.0-rc22.

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| main | every 2.0 pre-release | CI, Integration and Release runs of each tag |
| guget/tui_section_sources.go | Sources links only web addresses | race suite on 53b9a339 |
| vscode-guget/ | Shows an open session again, names tabs, offers to save project files | 114 tests, 5 host suites and a live run on VS Code 1.151.1, Linux |
| guget/internal/ecosystem/npm/arbor | Compared with npm 12.2.3 | the 63 recorded scenarios, and `npm update` on vscode-guget from v1.12.0, write the same lockfile |

## Risks and unknowns
- A second reader reviewed 52bfa43e, f2f42b10, 42ee4cc5 and 53b9a339 as they are on main on 2026-12-31. Fixed from it: a Maven query with a colon that was not exactly `group:artifact` went to Maven Central's search, as did free text in a project that mirrors Central privately and declares another public repository (68e90947); a project named as its folder took the folder's session, and an unsaved shared file above the folder was not offered for saving (359eb0ad). Closed on the owner's comments of 2026-12-31 (0f3857ec, 444c5cf0): the `which project` and `which ecosystem` questions of `add` and `search` exit 4 with every choice in `couldTake` or `couldSearch`; a name of npm's form goes to a `libman.json` beside .NET projects; in a workspace of .NET projects alone `search com.corp:lib` is refused as everywhere else, which is the supervisor's call and the owner may overrule it. A second reader reviewed 3d4494bb..2bf06315 the same day; fixed from it (a4ab7fde): a project of copied libraries with no `libman.json`, and a `libman.json` beside an unread `package.json`, sent an npm name to LibMan's providers. Left from it: a query that mixes two ecosystems' forms goes whole to the first word's ecosystem, as before these commits; with npm turned off by the `ecosystems` setting, an npm name goes to a `libman.json`.
- `/` in the TUI searches while the user types, so the start of a private name can reach the search service of a registry the project uses (docs/tui.md says so).
- The next stable release is the first to publish the 2.0 extension. The Marketplace token's state is in [UPKEEP.md](../UPKEEP.md).
- Shift+R hang on a dotnet and npm repository was reported once and never reproduced.
- Not built: loading the readable projects when one NuGet import is missing; retrying the extension's automatic update after an offline failure; the unlisted-version warning outside NuGet.
