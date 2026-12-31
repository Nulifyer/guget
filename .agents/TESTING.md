# Testing

[CONTRIBUTING.md](../CONTRIBUTING.md) describes the commands, the profiler, and the timing bench. This file adds what counts as proof.

## Evidence standard
- Unit tests prove guget's own logic. Oracle tests, which run the real tool on the same input, prove that guget matches it.
- A test about wording checks the value that matters; golden frames own full layouts (`GUGET_GOLDEN_RECORD=1` records them again).
- A change to updates or lockfiles also needs a run of the built binary on a real project.
- A tag needs the full checks locally, then green CI and Integration on main for that commit.
- Never fix a flaky test by raising its limit. Find what it waits for and wait for that; a long limit (`hangLimit`) only ends a hang. Prove "does not wait for X" by holding X open, "does little work" by counting, and in-memory timing with `testing/synctest` and `internal/memhttp`. Speed belongs in the timing bench, which gates nothing.
- Test private package names without network access, or through a local proxy.
- A unit test of the main package that asks for a public host fails the run, which names the host and the test. Give it a fake on localhost.

## Fast checks
Run from `guget/`, naming the package you changed:

```bash
gofmt -l . && go vet ./... && go test ./internal/model
```

## Full checks
Run from `guget/`:

```bash
go vet ./... && go vet -tags=integration ./... && go vet -tags=profile ./...
GOOS=windows go vet . ./internal/... && GOOS=darwin go vet .
mkdir -p /tmp/guget-real && ln -sfn /tmp/guget-real /tmp/guget-link
TMPDIR=/tmp/guget-link go test -race -timeout=15m ./...
```

The linked temporary folder stands in for macOS, where `/var` is a link to `/private/var`. Run this before every push. Before a tag, and after a change to paths, processes, the console, or file writes, also run the suite in the Windows VM.

For the extension, run [its checks](../CONTRIBUTING.md#check-extension-changes) and `npm run test:host`. Before a tag, also run `gh workflow run integration.yml --ref main`.

## Environment
- The full race run takes about 4 minutes.
- Real package managers and code from other repositories run only in containers.
- The host suites need a display, and a PATH without an installed guget: the install-offer suite fails otherwise.
- Windows checks beyond CI use the owner's disposable VM `guget-win11`. The suite there needs the whole repository, not `guget/` alone: tests read `test-dotnet`, `.goreleaser.yaml` and `vscode-guget/package.json`. The source goes there as an archive, so the run does not prove that Git on Windows can check the repository out; `TestRepositoryPathsWorkOnWindows` checks the names on every system.

## Known gaps
- The extension is not tried by hand on Windows, in a multi-root workspace, or in VS Code's Agents window.
- The host suites that need a stand-in guget are skipped on Windows.
- The light theme in the legacy Windows console is not checked.
- The integration build and `./internal/...` do not fail a test that asks for a public host.
- `TestParseConfigMatchesGit` skips two cases below git 2.45, which turns whitespace inside a value into spaces.
