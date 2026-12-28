# Ecosystem parity with NuGet

Status: complete
Owner: main session (Claude), coordinating workers
Repository: this one (Go module in guget/)
Base: branch worktree-multi-ecosystem at c7dfa8a (v1.13.0-rc.1 is tagged there)
Request source: user, 2026-12-04: "Yes add/remove are in scope we want this to be a proper package manager across the ecosystems. Go flush this out and finish it so they all have the same level of attention." Follows an audit showing NuGet had real-tool oracle tests, add/remove/search, version picker, dependency trees, release notes, sources, and full docs, while the other ecosystems had list/update/lockfile only.

## Goal
Every ecosystem (npm with pnpm/yarn/bun, LibMan, Go, Cargo, Python, Maven/Gradle) gets what NuGet has: search, add, remove, version picker, declared and resolved dependency trees, release notes, sources, CLI verbs, real-tool oracle tests, and its own docs.

## Acceptance checks
- [x] Each adapter implements ecosystem.PackageManager (internal/ecosystem/ecosystem.go) with unit tests, and the conformance suite covers the new methods, including the privacy rule.
- [x] Each ecosystem has `//go:build integration` tests that run the real tool against an offline fake registry and compare it with guget: update targets/version order, add and remove edits accepted by the tool, lockfile refresh.
- [x] CLI: search, add, remove, show (versions), sources, and list --include-transitive work for every ecosystem, with JSON output, dry runs, refusals, and exit codes matching NuGet's conventions.
- [x] TUI: / add (search, version, kind, project), v version picker, d remove, t declared dependencies, T resolved graph, n release notes, and sources for ecosystem projects.
- [x] Docs: docs/ecosystems/<id>.md per ecosystem; docs/cli.md, docs/tui.md, README, skills/guget/SKILL.md updated.
- [x] integration.yml installs every tool and runs the oracle tests.
- [x] gofmt, vet, go test, race, integration tests, extension tests pass on Linux; Go tests and extension tests on the Windows VM.

## Scope
In: internal/ecosystem/** adapters, root package CLI/TUI, docs, skill, integration workflow.
Out: publishing packages; toolchain/SDK upgrades; global tools; packages.config.

## Current state
Phase: 5 - delivered. Committed and pushed on worktree-multi-ecosystem; v1.13.0-rc.2 tagged and published (pre-release) and installed locally; follow-up fixes pushed after rc.2 (installer Done line, Gradle daemon pipes on Windows, CI oracle pins); Integration workflow run 47392734716 green on all three jobs.
Verified 2026-12-04: gofmt, vet (linux and GOOS=windows), go test -race (25 packages), integration oracles (1292 pass, 0 skip, 0 fail), extension build/test/tsc, shellcheck, test-install.sh, homecheck (no new HOME writes), Windows VM go test (all packages), extension typecheck/unit/host smoke, build-install skill refresh.
Dependencies: ecosystem.PackageManager and ecosystem.SourceChooser (ecosystem.go, uncommitted).
Integration: adapter workers own only internal/ecosystem/<id>/ and docs/ecosystems/<id>.md; the root worker owns package main and shared docs; the main session owns conformance_test.go, ecosystem.go, integration.yml, the skill, and commits.
Next action: user tests rc.2; on request, tag v1.13.0-rc.3 with the post-rc.2 fixes, or merge to main (the documented install one-liners read main's installers, which lack --prerelease until then).

## Decisions
| Decision | Reason | Evidence |
| --- | --- | --- |
| One PackageManager interface every adapter implements; unsupported operations return an explanatory error | Parity is the goal; root code can type-assert once | ecosystem.go |
| Oracle tests follow NuGet's pattern: build tag integration, httptest fake registry, real tool | Offline, deterministic, matches existing *_dotnet_integration_test.go | guget/update_target_dotnet_integration_test.go |
| Tools for local runs live in the scratchpad (tools/env.sh); tests skip when a tool is missing | No system installs; CI installs its own | scratchpad get-tools.sh |
| Superseded 2026-12-28 by tracked records: ledger is local-only (.agents/ excluded in .git/info/exclude) | CONTRIBUTING keeps plans out of the repo | CONTRIBUTING.md |
| Workers do not commit; the main session commits | Single history owner | git-delivery |
| SourceChooser optional interface for manifest-named sources (LibMan providers, Cargo registries); kind always means section | LibMan used kinds for providers, making Package/Search check the wrong CDN; Cargo could not add from alternate registries | worker reports; ecosystem.go |
| RefreshCommands may run for a project without a lockfile (LibMan restore, first go.sum) | Parity with NuGet restore after an edit | ecosystem.go, conformance_test.go |
| add keeps NuGet's rule: --version required; written in the tool's default style (npm save prefix etc.) | Consistency with NuGet CLI; documented per ecosystem | npm report |
| Oracle job in integration.yml installs every tool and fails on any skip | A skipped oracle proves nothing | .github/workflows/integration.yml |

## Findings
| Finding | Evidence | Status |
| --- | --- | --- |
| Gap audit: only npm ran a real tool (bun) in tests; add/remove/search NuGet-only; docs NuGet-centric | earlier session audit | addressed by phase 1 |
| Real-tool disagreements fixed: npm (.npmrc port keys dropped tokens; Wanted/Latest vs npm-pick-manifest; peer meta; pnpm/bun section moves; unpublished packument), PyPI (< > with post/dev; local version rewrite; pip vs uv yanked choice), Go (pseudo-version upgrades; pseudo-versions in list), Maven (ComparableVersion dotted qualifiers, MNG-6964), LibMan (JSONC libman.json) | worker reports, oracle tests | fixed |
| Test/tool runs leaked into real HOME (gradle native, uv cache/credentials, corepack cache, npm logs, libman cache) | homecheck.sh | cleaned; npm root -g now --logs-max=0; corepack cache moved to scratchpad tools |
| Maven sent no credentials at all; Python lacked .netrc/uv/poetry credential sources | maven, pypi reports | fixed: maven/creds.go (settings.xml servers, Gradle credentials, origin-bound redirects), pypi/credentials.go; oracle tests behind basic auth |
| Conformance fixture could read the real ~/.gradle/gradle.properties and Maven conf/settings.xml | maven report | fixed: MavenGlobalSettings and GradleUserHome point at temp dirs |
| Go adapter read HOME and only _netrc on Windows; go uses USERPROFILE, prefers _netrc, falls back to .netrc | Windows VM TestRegistries failure; cmd/go/internal/auth/netrc.go | fixed: gomod/env.go netrcPathFor + TestNetrcPath |
| Windows-only test assumptions (pypi expected "/" paths; maven expected mvnw, Windows runs mvnw.cmd) | Windows VM run | fixed in tests |
| Gradle daemon on Windows inherits the client's pipes; Wait on captured output never returned (CI hang) | Integration run 47385606759 windows job | fixed: ecosystem.ToolWaitDelay + ToolErr in maven runCommand and ecosystem_refresh |
| Oracles depend on the reference tool's release: packaging 26.1 and node-semver 7.8.4 changed rules guget follows | pkgprobe/semverprobe in scratchpad | oracles report the release and skip older ones; package-managers job pins pip 26.3 and Node 26 |
| Installers printed `guget --version` from PATH, so a shadowing older guget made a pre-release install report the old version | Windows VM rc2install job | fixed in install.sh/install.ps1 with a warning; test-install.sh case; VM-verified |
| Docs said package managers run "only to update lockfiles"; now also libman restore and graph commands | review | fixed in cli.md, installation.md, skill |

## Changes
| Path or artifact | Change | Verification |
| --- | --- | --- |
| guget/internal/ecosystem/ecosystem.go | PackageManager, SourceChooser, RefreshCommands wording | go build, conformance |
| guget/internal/ecosystem/<id>/** | PackageManager per adapter, oracle tests (integration tag) | race + integration, 0 skips (before follow-ups) |
| guget/*.go (root) | CLI search/add/remove/sources/show --versions/--include-transitive; TUI / v d t T n s detail | go test, race, golden frames unchanged |
| guget/internal/ecosystem/conformance_test.go | PackageManager privacy, Registries without credentials, AddKinds, AddSources | passes |
| .github/workflows/integration.yml | package-managers oracle job | actionlint |
| docs/ecosystems/*.md, docs/cli.md, tui.md, sources.md, troubleshooting.md, settings.md, installation.md, README | per-ecosystem guides and shared docs; sources.md credential list per ecosystem | spot-checked; long lines reflowed |
| skills/guget/SKILL.md | search/sources/show --versions, add --kind/--source, remove everywhere, LibMan restore, exit codes | checked against guget help |

## Risks and unknowns
- Go and PyPI have no search API; Search falls back to exact-name lookup. Confirm in docs.
- Maven/Gradle Graph needs mvn dependency:tree / gradle dependencies, which are slow and may need network; decide per worker.
- Root worker and adapter workers run concurrently; root code must type-assert and handle adapters that are not finished yet.
- Known documented limits: Gradle plugins not added/removed; Cargo target-specific add; LibMan remove leaves library files; Python keyring; PDM/pip add have no oracle; npm remove takes one declaration (tools remove all sections).
- CI oracle job not yet run on GitHub; tool versions pinned to what ran locally.
- ~/.cargo (crates.io index config only, 144K) appeared 2026-12-04 00:26; origin unclear (worker probe or user); left in place and reported.
