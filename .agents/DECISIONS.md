# Decisions

All decisions here are the owner's unless the line says otherwise.

## Binding decisions
- 2026-12-04-major-release: The multi-ecosystem rework ships as breaking 2.0.0, pre-releases only until the owner says stable; push, tag and release need the owner's word each time. Evidence: tags v2.0.0-rc.*.
- 2026-12-06-license: GPL-3.0, holder "nulifyer"; licensing and credit are the owner's to handle. Evidence: LICENSE, .scripts/winres.sh.
- 2026-12-11-release-tracks: Installers and self-update take the latest stable; a pre-release install follows pre-releases until a stable is highest. Evidence: a67e50db.
- 2026-12-11-worktrees: Work in a temporary worktree, merge into local main, push and tag from main, then remove worktree and branch. Evidence: CONTRIBUTING.md, Release.
- 2026-12-14-no-1-12-backport: Fixes ship in 2.0 only; no 1.12.x patch.
- 2026-12-15-windows-signing-off: No certificate for now, and not a stable blocker (rejected: SignPath). Evidence: .github/workflows/release.yml. Revisit when: signing is needed; then Azure Artifact Signing.
- 2026-12-22-green-before-tag: Tag only after `go test -race ./...` locally and green CI and Integration on main for that commit.
- 2026-12-28-release-reuses-ci: A release relies on the green CI run on main for exactly the tagged commit, stops without one, and repeats only the vulnerability checks (rejected: running every check again). Evidence: .scripts/require-green-ci.sh.
- 2026-12-24-marketplace-token: Keep publishing the extension with the `VSCE_PAT` token; it worked for v1.12.0 on 2026-11-25 (not taken: Trusted Publishing). Evidence: .github/workflows/release.yml. Revisit when: `verify-pat` fails, or before the date in UPKEEP.md.
- 2026-12-28-tracked-records: Agent records are tracked in git under `.agents/`, also in this public repository; raw research, screenshots and audit reports stay out. Evidence: CONTRIBUTING.md, Submit changes.
- 2026-12-04-one-model: Each ecosystem, NuGet included, is an adapter behind one contract and one central model; TUI and CLI are written once against it. Evidence: guget/internal/ecosystem, guget/internal/model.
- 2026-12-04-opening-runs-nothing: Opening a repository never runs its code; credential provider programs run only from user-level config. Evidence: cbdcfbc2.
- 2026-12-07-no-tools-except-restore: Guget reads, edits and looks up itself; an ecosystem's CLI runs only for a restore or install the user starts, or a registry's credential helper. Ask the owner before any other tool call. Evidence: 3545622b.
- 2026-12-20-native-lockfiles: Guget writes existing lockfiles itself and never creates one; what it cannot write exactly it leaves to restore, saying why. `r` uses npm or bun, whichever is installed, for an npm-family lockfile. Evidence: f3db901b, [refusals](reference/lockfile-refusals.md).
- 2026-12-21-tool-versions: A newer minor or patch of a package manager never blocks a lockfile write; a new major may. Evidence: 2bfb6ec2.
- 2026-12-21-go-raises-requirements: A Go update or add raises requirements as `go get MODULE@VERSION` does.
- 2026-12-24-private-names: Private package names never reach public registries. Choosing an ecosystem or project is consent for its registries, with no NuGet-only extra rules. Evidence: f2f42b10.
- 2026-12-04-prerelease-rule: A prerelease reference is offered newer prereleases until a stable newer than it exists. Evidence: docs/tui.md.
- 2026-12-06-u-is-the-main-path: `u` takes the newest version the project's platform can use, across majors. Exact versions that tools write by default move with `u`. Evidence: docs/settings.md, update-target.
- 2026-12-06-pins-hold: Deliberate pins and narrowed ranges hold: `u` stays inside, a single move past one asks, bulk updates respect them silently. Evidence: dd22323a.
- 2026-12-09-linked-projects: On All Projects, projects linked by ProjectReference share the newest version all can use. Evidence: docs/tui.md.
- 2026-12-09-latest-flags: CLI `--latest` is the update target, as in 1.12. Evidence: 656fabca, e3970173.
- 2026-12-10-one-project-scope: One project's `u` or `update --file` changes that project only and warns about linked projects left lower; it never offers to change them. Evidence: 0b0d36c9.
- 2026-12-15-add-target: `add` without a version writes the update target; npm and LibMan choose as npm does. Evidence: fc8038fb.
- 2026-12-17-dropped-net: `u` and bulk pass over a version that stopped building for the project's .NET. Evidence: 9a322088, [model](reference/nuget-dropped-model.md).
- 2026-12-17-unchecked: Deliberate skips are "not checked" and exit 0; `update --all` leaves a package whose source failed, updates the rest, and exits 7. Evidence: 9a322088.
- 2026-12-22-one-question: `u` and `update PACKAGE` ask once, listing every other package that must move, from what packages publish, not a list of known pairs. Evidence: 781bb51b.
- 2026-12-23-listed-packages-target: Packages in that question move to their own update target, not the lowest version that fits. Evidence: guget/tui_update_peer_test.go.
- 2026-12-04-one-verb: Guget's verbs are the canonical words in CLI and TUI; an alias needs to be the main command in at least two ecosystems. Evidence: guget/cli_vocabulary.go.
- 2026-12-06-install-is-restore: `install` is an alias of `restore`.
- 2026-12-22-agent-friendly: A CLI question never waits without a terminal or with JSON; it exits with the data and names a flag that answers in advance. Evidence: docs/cli.md.
- 2026-12-23-no-flags: Everyday commands need no flags; flags narrow or answer in advance. Plain `update` writes without asking and covers everything below the folder. Evidence: 1352ec6d.
- 2026-12-23-ask-when-unsure: `add` asks where when several projects fit. Evidence: e3970173.
- 2026-12-24-search-one-ecosystem: `search` covers one ecosystem at a time, asking when several fit. Evidence: f2f42b10, 42ee4cc5.
- 2026-12-17-minimal-skill: The agent skill is a short starter; `guget help` carries the detail. Evidence: d49d315e, CONTRIBUTING.md.
- 2026-12-04-status-motion: Status indicators animate under reduced motion; the log reads as a history of actions.
- 2026-12-05-questions: Questions focus Cancel, and Esc never quits the main screen. Evidence: 173df87a.
- 2026-12-14-terse-text: The TUI shows values and short tokens; only exceptions get a sentence.
- 2026-12-22-graph: `T` draws the whole graph and only selects (rejected: focus views); Esc and q return to the main view. Evidence: 30d93ac9.
- 2026-12-24-add-from-all-projects: `/` from All Projects starts on the first ecosystem present and does not ask.
- 2026-12-16-manages-guget: The extension offers to install guget and keeps it updated without asking, across majors too (rejected: a prompt); only a `guget.binaryPath` binary is asked about, and that setting is user level only. Evidence: cad9b9af.
- 2026-12-24-sessions: Opening a folder or project that is already open shows its tab; unsaved project files are offered for saving first. Evidence: 53b9a339.
- 2026-12-28-shared-definitions: Packages that share one property or catalog version move together to the newest release all have, spelled alike; with none they stay. Confirmed by the owner 2026-12-28. Evidence: docs/tui.md.
- 2026-12-28-no-latest-stable-action: No key or flag writes the latest stable version regardless of compatibility; `a`, `A`, `Ctrl+A` and `--latest-stable` are removed. Past the update target only by picking a version, `v` or `--version`; a newer stable version an update will not take is still shown (rejected: a compatibility shim, new uses for the keys). Evidence: e308e0b5, docs/upgrading.md. Revisit when: users need a bulk move past limits.
- 2026-12-28-one-settle-function: Outside the CLI's NuGet path, every update decides with `model.Settle` alone: `Ctrl+U` and `update` hold back a move that needs another package, `u`, `U` and `update PACKAGE` take that package along, `v` and `--version` write what was picked (rejected: settling in each caller, which gave differing results in 12 of 47 bulk and 17 of 41 single workspaces). Evidence: 1b947a26, c86cc2c7, guget/bulk_same_versions_test.go, guget/single_same_versions_test.go.
- 2026-12-28-entry-counts-every-user: An entry several projects use (property, catalog, Cargo workspace dependency) moves to the newest version all of them can take, in the update's scope or not; a declaration that cannot be edited stays and the others move, whatever the project order. Confirmed by the owner 2026-12-28. Evidence: 1b947a26, docs/cli.md.
- 2026-12-28-two-interfaces: The TUI and the CLI are two interfaces to the same actions: they share code paths as far as they can and do not differ in behaviour, and no older path is kept beside the shared one. So CLI `update` covers what `Ctrl+U` covers, Go `// indirect` rows included, and the CLI's NuGet commands move onto the adapter before 2.0 stable. Owner, 2026-12-28. Evidence: .agents/work/one-update-flow.md.
- 2026-12-28-dry-run-questions: A dry run of a command that would ask (other packages to move, a pin of the package) exits 0, plans what yes writes, lists the rows in `alsoUpdates` and adds a note naming the flag; the real run where nobody can answer exits 4 and writes nothing. One question, one behaviour (rejected: exit 4 for a dry run with a pin). Supervisor, 2026-12-28, not yet confirmed by the owner. Evidence: d1814077.
- 2026-12-28-list-target: Outside NuGet, `list` reports as `updateTarget` the version `update PACKAGE` writes, as the TUI's rows show what `u` writes; a read-only row keeps its own target in both, with `editReason` saying why (rejected: dropping read-only rows from `list --outdated`). Supervisor, 2026-12-28, from 2026-12-28-two-interfaces. Evidence: 57e43ae9, 0f55f4ca.
- 2026-12-28-named-versions: `add --version` writes a version the project's sources have and its restore accepts, with a warning when it is marked: an unlisted NuGet version, a retracted Go one, a deprecated one. A version no source has is refused (exit 4), as is a yanked Cargo or Python version, which their tools refuse too. Nothing that chooses a version for the user picks a marked one (rejected: refusing unlisted NuGet versions, which v1.12.0 wrote). Supervisor, 2026-12-28, from the owner's "users can always manually select whatever version". Evidence: d2ea682c, `TestNothingChoosesAnUnlistedVersion`.
- 2026-12-28-update-target-names: Update targets stay, and may get names such as latest, stable, unstable, prerelease, rc, beta as aliases; each name needs one written definition before any is added or renamed. Owner, 2026-12-28. Revisit when: the definitions are proposed and agreed.
- 2026-12-28-single-update-asks: `u`, `U` and `update PACKAGE` ask only when a declaration of another package moves (needed, or on the same definition) or a pin or hold is crossed; other projects' declarations of the same package on the entry written move along unasked, and one that caps the entry is named in one line. `v` and `--version` write the version picked and warn of a sharer that lacks it. A source that failed for one project leaves `update PACKAGE` with nothing written and exit 3. Confirmed by the owner 2026-12-28. Evidence: 64002b9c, docs/cli.md, docs/tui.md.
- 2026-12-28-lower-version-that-fits: When another package caps a declaration's newest version and a lower newer one fits, every update writes that one and says why in one line, for an entry several projects use and for one project's own declaration; a hold or pin is never crossed for it, and the `stable` target is left as it was. A single update first takes the needed package along. An entry with a user whose source failed stays, in scope or not. From 2026-12-06 (newest usable version); confirmed by the owner 2026-12-28. Evidence: b095680f, 3665bb4e, fee3332c, docs/cli.md.
- 2026-12-28-rows-show-what-u-writes: A row offers the version `u` writes, settled per row off the event loop, and keeps `⇑` with the newer version when that is lower or nothing; its own target shows until then (rejected: one `Ctrl+U` settle per view, which differs from `u` in 6 of 44 single and 19 of 65 bulk workspaces). Confirmed by the owner 2026-12-28. Evidence: ebc34b00, docs/tui.md.
- 2026-12-28-nuget-property-entries: A NuGet version read from an MSBuild property is described as that property's in every row, also for one framework and in an imported file's own rows, numbered when frameworks read different definitions, so the shared-definition rule applies without NuGet code in the callers; an update made from an imported file's own row marks every project that reads the entry. Evidence: b84d73b0, 04ad7f51, a7c76f23.
- 2026-12-29-same-across-ecosystems: What guget shows and does is the same in every ecosystem unless the ecosystem cannot supply it; a behaviour one adapter alone has is a gap to close (first: the version picker's vulnerable and unusable marks). Owner, 2026-12-29: "most of guget behavior should be the same across Eco systems because it isn't specific".

## Open decisions
- Should a transitive-pin row need a project that actually receives the package?
- Should guget add a line for advisories that `NuGetAuditLevel` hides?

## Superseded decisions
- 2026-12-28-go-indirect-scope: `Ctrl+U` updated Go `// indirect` rows and CLI `update` only direct packages; replaced by 2026-12-28-two-interfaces.
- 2026-12-06-per-project-u: each NuGet project moved to its own newest version even when linked; replaced by 2026-12-09-linked-projects.
- 2026-12-07-tools-write-lockfiles: lockfiles were left to the package managers; replaced by 2026-12-20-native-lockfiles.
- 2026-12-10-mapped-query: only a query equal to a privately mapped name stayed off nuget.org; replaced by 2026-12-24-private-names.
- 2026-12-23-search-everywhere: `search` asked every ecosystem; replaced by 2026-12-24-search-one-ecosystem.
- 2026-12-09-latest-stable-action: `a` and `--latest-stable` wrote the latest stable version whatever the project could use; replaced by 2026-12-28-no-latest-stable-action.
