Also review each pinned module that `go list -u -m all` reports (from guget/) and what `govulncheck ./...` flags, and each package that `npm outdated` and `npm audit` report in vscode-guget/.

| Item | Path | Version | Checked | Check for new | Note |
| --- | --- | --- | --- | --- | --- |
| Marketplace token VSCE_PAT | .github/workflows/release.yml | global tokens stop 2027-01-27 | 2026-12-24 | devblogs.microsoft.com/devops, retirement of global personal access tokens | Whether ours is global is unknown; a failing verify-pat stops the whole stable release. Replacement: Trusted Publishing (`vsce publish --oidc`, `id-token: write`, and a policy the owner creates on the Marketplace) |
| pnpm, yarn and bun lockfile writers | guget/internal/ecosystem/npm/pnpmlock/reuse12.go | pnpm 12.30.1, yarn 4.19, bun 1.5 | 2026-12-28 | npm view pnpm, @yarnpkg/cli and bun version | behind: pnpm 12.31.0. Newer minors never block. Record a release with GUGET_ORACLE_PNPM12=<version> GUGET_ORACLE_RECORD=1; raise Newest12 when it differs |
| npm lockfile writer | guget/internal/ecosystem/npm/arbor | npm 11.21.3 and 12.2.3 | 2026-12-28 | npm view npm version | Compare another release with GUGET_ORACLE_RECORD=1 and GUGET_ORACLE_NPM_IMAGE=<image with that npm>; no change in the recorded lockfiles means it matches |
| yarn `npmScopes` release age | guget/internal/ecosystem/npm/yarngate.go | read from yarn 4.17.0; checked to 4.19.0 | 2026-12-29 | npm view @yarnpkg/cli version, yarn's changelog | An entry without `npmMinimalAgeGate` defaults to 1 day whatever the top level says |
| Deno lockfile writer | guget/internal/ecosystem/npm/lock_deno.go | deno 2.9.9 | 2026-12-28 | npm view deno version | behind: 2.9.10 |
| Python lockfile writers | guget/internal/ecosystem/pypi/testdata/lockwrite/Containerfile | uv 0.14.0, poetry 2.5.3, pdm 2.29.8, pip-tools 7.7.0 | 2026-12-28 | pypi.org | behind: poetry 2.5.4, pdm 2.30.0 |
| Ported NuGet.Frameworks tables | guget/internal/ecosystem/nuget/framework/target_framework_mappings.go | ported in 48d1db8d, release not recorded | 2026-12-28 | nuget.org/packages/NuGet.Frameworks | 8.0.1 is the newest; not compared |
| vsce | vscode-guget/package.json | 4.1.1 | 2026-12-28 | npm view @vscode/vsce version | Runs through npx, so npm outdated does not list it |
| VS Code types | vscode-guget/package.json | held: 1.85 | 2026-12-24 | code.visualstudio.com/updates | Must match engines.vscode; raise both together, only for an API we need |
| GitHub Actions pins | .github/workflows | see the files | 2026-12-28 | each action's releases page | behind: setup-dotnet 6.1.0, setup-go 7.1.0, setup-node 7.2.0, azure/login 3.1.1, goreleaser-action 7.3.0 |
| jsign | .github/workflows/release.yml | 7.6 | 2026-12-28 | github.com/ebourg/jsign releases | behind: 7.7. Used only once signing is on; its SHA-256 is pinned beside it |
