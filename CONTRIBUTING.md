# Contributing to Guget

Use Go 1.26 or newer. Install the .NET SDK to exercise package inspection and
restore against real projects. Extension work also needs Node.js 22 or newer.

## Build and run

From the repository root, build the application:

```bash
cd guget
go build .
```

Run `./guget --project ../test-dotnet` on Linux or macOS, or
`.\guget.exe --project ..\test-dotnet` in Windows PowerShell.

For a local installation, run `.scripts/build-install.sh` or
`.scripts/build-install.ps1` from the repository root. Set `GUGET_INSTALL` to
choose the destination.

## Check Go changes

Run from `guget/`:

```bash
go mod verify
gofmt -l .
go vet ./...
go vet -tags=integration ./...
go test ./...
mkdir -p /tmp/guget-real && ln -sfn /tmp/guget-real /tmp/guget-link
TMPDIR=/tmp/guget-link go test -race ./...
```

The linked temporary folder catches paths that differ on macOS, where `/var`
is a link to `/private/var`.

Format any files reported by `gofmt -l` before submitting the change.

For MSBuild, NuGet source, restore, or SDK behavior, also run:

```bash
go test -tags=integration -timeout=20m ./...
```

Integration tests contact public services and use pinned external repository
fixtures. Keep unit tests deterministic with temporary projects, injected
runners, and local HTTP servers.

Some integration tests compare Guget with `dotnet` itself. They run
`dotnet restore`, `dotnet list package --outdated`, `dotnet package update`,
and `dotnet add package` or `dotnet remove package` against local sources. Each
test checks that Guget reaches the same result for NuGet configuration, package
declarations, framework compatibility, or the stable update target. The tests
give `dotnet` a temporary `HOME` and NuGet folders, and give Guget a temporary
settings file, so your configuration and caches do not affect them. These
tests need the .NET SDK on Linux or Windows. They skip on macOS, where NuGet's
machine-wide folder cannot be moved, and when `dotnet` is missing. The
encrypted-password case runs only on Windows. Run them when you change one of
those areas:

```bash
go test -tags=integration -run 'MatchesDotnet|MatchDotnet' -timeout=20m .
```

## Profile the TUI

A profiling build records where guget spends its time. It is never part of a
release:

```bash
go build -tags profile -o guget-profile .
GUGET_PROFILE_DIR=/tmp/guget-profile ./guget-profile --project ../test-dotnet
```

When you quit, the directory holds a CPU profile (`cpu.pprof`, for
`go tool pprof`), a runtime trace (`trace.out`, for `go tool trace`) and
`latency.tsv`. Each line of `latency.tsv` is either an event the TUI handled
(`event`, time since start in ms, event type, ms it waited in the queue, ms
its handler took) or a frame it drew (`frame`, time, ms to render, then for
each key read since the frame before, ms from reading the key to the frame).
A key press should reach a frame within a few milliseconds; a long handler or
render on the event loop is a bug.

`GUGET_PROFILE=cpu,trace,latency,spans` picks which files it writes (all by
default).

### Timing spans

The profiling build also writes `spans.jsonl`: one span per CLI command,
workspace walk and parse, adapter load and assess, package lookup, HTTP
request (host, path without the query, status, bytes, time to first byte,
memo hit), OSV query, update plan, lockfile write, edit apply, file read and
write, tool run and TUI action, plus the TUI's `first-frame` and `loaded`
marks. The same spans are tasks in `trace.out`. In a release build the calls
compile to nothing: `internal/timing`'s tests check that it allocates nothing
and that the release binary has no recorder in it.

Run from `guget/`:

```bash
go run ./tools/timing report /tmp/guget-profile
```

It prints wall time split into network, CPU, disk and subprocess (at each
moment, a subprocess if one runs, else the network if a request is in flight,
else the disk, else CPU), the spans with the most covered and self time, HTTP
per host (count, p50/p90/max, bytes, memo hits, most at once), GETs sent more
than once, stretches with one request in flight, and where to improve.

### Record, replay and bench

`GUGET_TIMING_NET=record:DIR` saves every answer and how long it took;
`replay:DIR` answers from DIR alone, waiting as long as the recording did
(`GUGET_TIMING_LATENCY=none` answers at once). A request DIR has no answer
for fails and is counted. DIR keeps no credential: a request that carries
one is sent but not saved, and counted (`net.record.refused`). Answers'
bodies are saved as they came, so record against public registries only.

`tools/timing/scenarios.json` lists the bench's scenarios: commands on the
committed fixtures and on public repositories pinned to a commit. The bench
copies fixtures and clones the repositories into `~/.cache/guget-timing`
(`GUGET_TIMING_CACHE` or `-cache` moves it), with git's own and the user's
configuration off and symlinks checked out as files. Each run gets an empty
HOME and a PATH holding only git: guget reads the clones and runs nothing
from them. Recordings stay in the cache, under `net/`.

```bash
go run ./tools/timing record                  # once, against the registries
go run ./tools/timing bench                   # replay; warm-up + 5 runs each
go run ./tools/timing bench -only 'ripgrep/' -latency none -n 10
go run ./tools/timing compare OLD/results.json NEW/results.json
go run ./tools/timing ab main HEAD            # both built, runs interleaved
```

Record again when a registry's answers have moved on, or when a change makes
guget ask for something new: replay reports those requests as missing.
A recording holds one sample of each request's latency, so compare results
made from the same recording; `-latency none` leaves guget's own work alone.
`bench -warm` keeps one HOME across a scenario's runs; `bench -net live`
measures the real network. `results.json` records the commit, Go version,
CPU and mode, and each run's spans stay beside it. `compare` flags a change
only above the noise: max(5%, 3×MAD, 2ms). `ab` builds each revision from
`git archive` in a temporary directory. A revision older than the spans
cannot replay: run it with `-net live`, where only its outside wall time
compares.

## Check extension changes

Run from `vscode-guget/`:

```bash
npm ci
npm run build
npx tsc --noEmit
npm test
npm run package
npm audit
```

`npm run test:host` runs the extension in a real VS Code. It runs `code` from
PATH, or the executable `VSCODE_EXECUTABLE_PATH` names, and needs a display;
on a headless Linux host, use `xvfb-run -a npm run test:host`.

## Windows icon and version information

Release builds embed the icon, version information, and an application
manifest in `guget.exe`. GoReleaser runs `.scripts/winres.sh VERSION` before
building, which writes `guget/rsrc_windows_amd64.syso` and
`guget/rsrc_windows_arm64.syso`. Git ignores these files, so an ordinary
`go build` for Windows has no icon. To check a Windows build locally:

```bash
bash .scripts/winres.sh 1.2.3
GOOS=windows GOARCH=amd64 go -C guget build -o /tmp/guget.exe .
go run .scripts/check-windows-resources.go 1.2.3 /tmp/guget.exe
```

The release workflow runs the same check before publishing. The icon comes
from `vscode-guget/icon.png`.

## Check shell changes

Run from the repository root:

```bash
shellcheck .scripts/*.sh
.scripts/test-install.sh
```

`test-install.sh` runs the download installer against a local fake release,
including `--prerelease` and the agent skill prompts. It sets its own `HOME`,
so it never touches your skills. Exercise PowerShell changes on a host with
PowerShell installed.

## Update the agent skill

`skills/guget` is the agent skill the installers and `guget self-update` copy
into `~/.agents/skills` and `~/.claude/skills`. They fetch it from the release
tag, so the skill a user gets always matches their binary. The skill only gets
an agent started: the workflow, the judgment calls, and the common commands.
`guget help` documents the rest, so keep flag and field detail there. When a
change alters something the skill names, or a default an agent relies on, such
as when guget writes, refuses, or restores, update `skills/guget/SKILL.md` in
the same change.

## Record the demo

`.scripts/demo.sh` creates one repository with .NET, npm, Go, and Python
projects, builds Guget, and records `docs/demo.gif` and `docs/screenshot.png`
with [VHS](https://github.com/charmbracelet/vhs). It needs `vhs`, `ttyd`,
`ffmpeg`, `bun`, `go`, and the .NET SDK, and network access to the public
registries. The xterm.js that ttyd 1.7.7 bundles drops a character such as `…`
when ttyd's read splits it after its second byte, so a row of the recording
can shift a column left. Serve a page with the fixed decoder through
`ttyd --index`, or record again after the content changes.

## Release

Releases are tagged from `main`:

1. Work happens in a worktree.
2. Merge the work into the local `main` checkout.
3. Push `main`, and wait until CI passes for that commit.
4. From `main`, run `.scripts/release.sh VERSION` (or `release.ps1`). It tags
   the current commit and pushes the tag. It does not check the branch or push
   `main`, so do both first.

The release workflow then builds and publishes the release. It does not run the
tests again: it needs a CI run on `main` that passed for exactly the tagged
commit, and stops when there is none, or when CI failed or is still running.
When CI passes later, rerun the workflow's failed jobs. It does check for known
vulnerabilities again, because those change without a commit. A version with a
suffix, such as `2.1.0-rc.1`, is published as a GitHub pre-release:

- On a stable installation, `guget self-update`, the TUI's update notice, and
  the installers skip it. Testers install it with `install.sh --prerelease`,
  `GUGET_PRERELEASE=1`, or `guget self-update --prerelease`. A pre-release
  installation then moves to each newer pre-release on its own, until a stable
  release is the highest.
- The VS Code extension is not published, because the Marketplace accepts only
  `X.Y.Z` versions. The next stable release publishes the extension changes
  since the last stable tag.

### Watch the workflows

A release isn't done when the tag is pushed. Whoever pushes it, maintainer or
agent, watches the workflows it starts until they finish:

- the **CI** workflow for the commit on `main`, before you tag it
- the **Release** workflow for the tag, which builds and publishes

```bash
gh run list --limit 5
gh run watch RUN_ID --exit-status
gh run view RUN_ID --log-failed
```

Agents report the result of each run, not only that the tag was pushed, and
check that the release page shows the expected assets and pre-release flag. When
CI passed only after a rerun, Release warns about it: read the failed attempt's
log and report the cause.

The **Integration** workflow runs only on its weekly schedule or by hand. When
a release changes how sources are looked up, start it against the tag with
`gh workflow run integration.yml --ref vVERSION` and watch it the same way.

## Update dependencies

Update Go dependencies with `go get -u -t ./...`, followed by `go mod tidy`
and the checks above.

For extension dependencies, update `package.json` and `package-lock.json`
together, then run the extension checks.

## Submit changes

Describe the user-visible change and the checks you ran. Add focused coverage
for behavior changes, especially ownership refusals, cancellation, stale results,
and failure recovery.

Keep README focused on the product. Put end-user instructions and examples in
`docs/`. Decisions, open tasks, and the upkeep list live in `.agents/`; its
[README](.agents/README.md) says how to keep them. Keep raw research,
screenshots, and audit reports outside the repository.
