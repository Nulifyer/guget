# Testing

[CONTRIBUTING.md](../CONTRIBUTING.md) describes the commands, the profiler, and the timing bench. This file adds what counts as proof.

## Evidence standard
- Unit tests prove guget's own logic. Oracle tests, which run the real tool on the same input, prove that guget matches it.
- A test about wording checks the value that matters; golden frames own full layouts (`GUGET_GOLDEN_RECORD=1` records them again).
- A change to updates or lockfiles also needs a run of the built binary on a real project.
- A tag needs the full checks locally, then green CI and Integration on main for that commit.
- Test private package names without network access, or through a local proxy.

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
go test -race -timeout=15m ./...
```

For the extension, run [its checks](../CONTRIBUTING.md#check-extension-changes) and `npm run test:host`. Before a tag, also run `gh workflow run integration.yml --ref main`.

## Environment
- The full race run takes about 4 minutes.
- Real package managers and code from other repositories run only in containers.
- The host suites need a display, and a PATH without an installed guget: the install-offer suite fails otherwise.
- Windows checks beyond CI use the owner's disposable VM `guget-win11`.

## Known gaps
- The extension is not tried by hand on Windows, in a multi-root workspace, or in VS Code's Agents window.
- The host suites that need a stand-in guget are skipped on Windows.
- The light theme in the legacy Windows console is not checked.
