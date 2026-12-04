# Ecosystem test scenarios

Small, real repositories for guget's multi-ecosystem tests. Every lockfile was
written by the real package manager, not by hand. Generated on 2026-12-03 in a
scratch directory, then copied here without `node_modules`, `bin`, `obj`, or
`.git`.

The `.gitignore` in this directory re-includes `dist/`, which the repository
`.gitignore` excludes. Vendored client libraries keep their files under
`wwwroot/lib/<name>/dist`. A test that walks these fixtures with git ignore
rules applied must see those files.

Resolved versions below were read from the lockfiles. Registry state moves, so
regenerating a lockfile can change them; update this table if you do.

## Tools

| Tool | Version | Invocation |
| --- | --- | --- |
| .NET SDK | 10.0.114 | `dotnet new webapi`, `dotnet new webapp`, `dotnet new sln`, `dotnet sln add` |
| npm | 10.9.11 | `bunx --bun npm@10 install --package-lock-only --ignore-scripts` |
| bun | 1.4.5 | `bun install --lockfile-only` |
| pnpm | 9.15.9 | `bunx pnpm@9.15.9 install --lockfile-only --ignore-scripts` |
| yarn | 1.22.22 | `bunx yarn@1 install --ignore-scripts --ignore-engines --non-interactive`, then `node_modules` deleted |

Node itself was not installed; npm, pnpm, and yarn ran under bun.

## 1. `aspnet-react/`

A .NET solution with a React front end. `AspnetReact.slnx` lists
`Api/Api.csproj` and `Web/Web.csproj`. `ClientApp/` is not in the solution,
as with most real setups.

- `Api/` comes from `dotnet new webapi --framework net10.0`. Two references are
  pinned old: `Swashbuckle.AspNetCore` 6.5.0 and `Serilog.AspNetCore` 8.0.0.
  `Microsoft.AspNetCore.OpenApi` 10.0.14 is the template's own reference.
- `Web/` comes from `dotnet new webapp` (Razor Pages). The template vendors four
  client libraries under `wwwroot/lib` with **no manifest**. Every `.js` and
  `.css` file was cut to its first 15 lines and at most 2,000 bytes, so the
  version banner survives but the code does not. `.map` files were deleted.
  `LICENSE` files are intact.
- `Web/libman.json` is a hand-written LibMan manifest. Its libraries were not
  downloaded; the destinations do not exist.
- `ClientApp/` is a Vite + React + TypeScript app modeled on `create-vite`'s
  react-ts template, with `package-lock.json` from npm 10.9.11
  (`lockfileVersion: 3`).
- `Properties/launchSettings.json`, `Api.http`, and `favicon.ico` were removed.

`dotnet build` failed on the generating machine with NETSDK1226 (missing prune
package data for `Microsoft.AspNetCore.App`), a local SDK installation issue.
The projects are unmodified template output plus the PackageReferences above.

### Vendored libraries in `Web/wwwroot/lib` (no manifest)

| Directory | Library | Version | Banner forms to parse |
| --- | --- | --- | --- |
| `jquery/` | jQuery | 3.7.1 | `jquery.js`: ` * jQuery JavaScript Library v3.7.1`. `jquery.min.js`: `/*! jQuery v3.7.1 \| (c) ...`. `jquery.slim.min.js`: `/*! jQuery v3.7.1 -ajax,-ajax/jsonp,...` |
| `bootstrap/` | Bootstrap | 5.3.3 | JS: `  * Bootstrap v5.3.3 (https://getbootstrap.com/)`. `bootstrap.min.css` starts `@charset "UTF-8";/*!` and then ` * Bootstrap  v5.3.3` with **two spaces**. Partial builds: `Bootstrap Grid v5.3.3`, `Bootstrap Reboot v5.3.3`, `Bootstrap Utilities v5.3.3` |
| `jquery-validation/` | jQuery Validation | 1.21.0 | `jquery.validate.js`: ` * jQuery Validation Plugin v1.21.0`. `.min.js`: `/*! jQuery Validation Plugin - v1.21.0 - 7/17/2024` |
| `jquery-validation-unobtrusive/` | jquery-validation-unobtrusive | 4.0.0 | No name in the banner: `/** @license Unobtrusive validation support library ...` then ` * @version v4.0.0` |

On npm these are `jquery`, `bootstrap`, `jquery-validation`, and
`jquery-validation-unobtrusive`.

### `Web/libman.json`

`version` "3.0", `defaultProvider` "cdnjs", no `defaultDestination`.

| `library` | Effective provider | `destination` | `files` |
| --- | --- | --- | --- |
| `jquery@3.5.1` | cdnjs (default) | `wwwroot/lib/jquery-libman/` | all |
| `bootstrap@5.1.3` | jsdelivr | `wwwroot/lib/bootstrap-libman/` | all |
| `@microsoft/signalr@6.0.0` | unpkg | `wwwroot/lib/microsoft/signalr/` | `dist/browser/signalr.js`, `dist/browser/signalr.min.js` |

`@microsoft/signalr@6.0.0` is a scoped name: split name from version at the
**last** `@`.

### `ClientApp/package.json` → `package-lock.json`

Package manager: npm (`package-lock.json`, no `packageManager` field). Not a
workspace.

| Dependency | Section | Declared | Resolved |
| --- | --- | --- | --- |
| `axios` | dependencies | `0.21.1` (exact) | 0.21.1 |
| `react` | dependencies | `^18.2.0` | 18.3.1 |
| `react-dom` | dependencies | `^18.2.0` | 18.3.1 |
| `react-router-dom` | dependencies | `~6.20.0` | 6.20.1 |
| `@types/react` | devDependencies | `^18.2.43` | 18.3.32 (`dev: true`) |
| `@types/react-dom` | devDependencies | `^18.2.17` | 18.3.7 (`dev: true`) |
| `@vitejs/plugin-react` | devDependencies | `^4.2.1` | 4.7.0 (`dev: true`) |
| `typescript` | devDependencies | `>=5.2.2 <5.4.0` | 5.3.3 (`dev: true`) |
| `vite` | devDependencies | `^5.0.0` | 5.4.21 (`dev: true`) |
| `fsevents` | optionalDependencies | `~2.3.3` | 2.3.3 (`optional: true`) |

Old on purpose: `react`, `vite`, `typescript`, and `react-router-dom` are held
a major or minor behind. `npm audit --package-lock-only` on 2026-12-03
reported, among others, `axios` (high, `<=0.32.0`, including
GHSA-jr5f-v2jv-69x6), `@remix-run/router` (high, via `react-router-dom`), and
`esbuild` (moderate, via `vite`). Lockfile keys are
`node_modules/<name>`; the root project is the `""` key.

## 2. `bun-workspaces/`

Package manager: bun (`bun.lock`, text format, `lockfileVersion: 2`,
`configVersion: 1`). The root `package.json` uses the object form of
`workspaces` with a bun catalog:

```json
"workspaces": { "packages": ["apps/*", "packages/*"], "catalog": { "react": "^18.2.0" } }
```

`bun.lock` is JSONC with trailing commas. Its `workspaces` map is keyed by
path (`""`, `apps/web`, `packages/ui`, `packages/utils`), and its `packages` map
holds `"name": ["name@version", registry, { deps }, integrity]`. Workspace
members appear as `"@acme/ui": ["@acme/ui@workspace:packages/ui"]`.

| Project | Manifest | Workspace root |
| --- | --- | --- |
| `acme-monorepo` | `package.json` | itself |
| `@acme/web` | `apps/web/package.json` | `package.json` |
| `@acme/ui` | `packages/ui/package.json` | `package.json` |
| `@acme/utils` | `packages/utils/package.json` | `package.json` |

| Project | Dependency | Section | Declared | Resolved |
| --- | --- | --- | --- | --- |
| root | `prettier` | devDependencies | `~3.1.0` | 3.1.1 |
| `@acme/web` | `react` | dependencies | `catalog:` (→ `^18.2.0`) | 18.3.1 |
| `@acme/web` | `react-dom` | dependencies | `^18.2.0` | 18.3.1 |
| `@acme/web` | `@acme/ui` | dependencies | `workspace:*` | workspace `packages/ui` |
| `@acme/web` | `@types/react` | devDependencies | `^18.2.43` | 18.3.32 |
| `@acme/ui` | `react` | peerDependencies | `>=17.0.0` | 18.3.1 (shared) |
| `@acme/ui` | `react` | devDependencies | `catalog:` | 18.3.1 |
| `@acme/ui` | `typescript` | devDependencies | `~5.3.0` | 5.3.3 |
| `@acme/utils` | `lodash` | dependencies | `4.17.15` (exact) | 4.17.15 |
| `@acme/utils` | `chalk` | optionalDependencies | `^4.1.0` | 4.1.2 |

Old on purpose: `lodash` 4.17.15 has known prototype-pollution and
command-injection advisories. `@acme/ui` declares `react` in both
`peerDependencies` and `devDependencies`.

## 3. `pnpm-workspace/`

Package manager: pnpm, from `"packageManager": "pnpm@9.15.9"` in the root
`package.json` and from `pnpm-lock.yaml` (`lockfileVersion: '9.0'`).
`pnpm-workspace.yaml`:

```yaml
packages:
  - 'packages/*'
catalog:
  zod: ^3.22.0
  '@types/node': ^20.10.0
```

The lockfile's `importers` map is keyed by path (`.`, `packages/app`,
`packages/shared`); each dependency has `specifier` and `version`.
`catalogs.default` records each catalog entry's specifier and resolved version.

| Project | Manifest | Workspace root |
| --- | --- | --- |
| `pnpm-workspace-root` | `package.json` | itself |
| `@demo/app` | `packages/app/package.json` | `package.json` |
| `@demo/shared` | `packages/shared/package.json` | `package.json` |

| Project | Dependency | Section | Declared | Resolved |
| --- | --- | --- | --- | --- |
| root | `typescript` | devDependencies | `~5.3.3` | 5.3.3 |
| `@demo/app` | `@demo/shared` | dependencies | `workspace:^` | `link:../shared` |
| `@demo/app` | `express` | dependencies | `4.17.1` (exact) | 4.17.1 |
| `@demo/app` | `zod` | dependencies | `catalog:` (→ `^3.22.0`) | 3.25.76 |
| `@demo/app` | `@types/express` | devDependencies | `~4.17.21` | 4.17.25 |
| `@demo/app` | `@types/node` | devDependencies | `catalog:` (→ `^20.10.0`) | 20.19.43 |
| `@demo/shared` | `date-fns` | dependencies | `^2.30.0` | 2.30.0 |

Old on purpose: `express` 4.17.1 has known advisories fixed in later 4.x
releases; `date-fns` is a major behind.

## 4. `npm-workspaces/`

Package manager: npm (`package-lock.json`, `lockfileVersion: 3`). Root
`"workspaces": ["packages/*"]`.

| Project | Manifest | Workspace root |
| --- | --- | --- |
| `npm-workspaces-root` | `package.json` | itself |
| `@nw/core` | `packages/core/package.json` | `package.json` |
| `@nw/cli` | `packages/cli/package.json` | `package.json` |

Workspace members appear twice in the lockfile: as `packages/core` with their
own `version`, and as `node_modules/@nw/core` with `"link": true` and
`"resolved": "packages/core"`.

| Project | Dependency | Section | Declared | Resolved |
| --- | --- | --- | --- | --- |
| root | `eslint` | devDependencies | `^8.50.0` | 8.57.1 (deprecated) |
| root | `rimraf` | devDependencies | `^3.0.2` | 3.0.2 (deprecated) |
| `@nw/core` | `request` | dependencies | `2.88.2` (exact) | 2.88.2 (deprecated) |
| `@nw/core` | `semver` | dependencies | `~7.5.0` | 7.5.4 |
| `@nw/core` | `debug` | peerDependencies | `>=4.0.0` | 4.4.3 (npm installs peers) |
| `@nw/cli` | `@nw/core` | dependencies | `^1.0.0` | workspace link `packages/core` |
| `@nw/cli` | `commander` | dependencies | `^9.0.0` | 9.5.0 |
| `@nw/cli` | `minimist` | dependencies | `1.2.5` (exact) | 1.2.5 |
| `@nw/cli` | `@types/node` | devDependencies | `^18.0.0` | 18.19.130 |

The lockfile's `deprecated` field is set for `request` ("request has been
deprecated, see https://github.com/request/request/issues/3142"), `eslint`
8.57.1, and `rimraf` 3.0.2.

`npm audit --package-lock-only` on 2026-12-03 reported 6 vulnerable packages
(3 moderate, 3 critical). Direct: `minimist` (critical, 1.0.0 - 1.2.5) and
`request` (critical, all versions). Transitive through `request`: `form-data`
(critical), `qs`, `tough-cookie`, and `uuid` (moderate).

`@nw/cli` depends on the sibling workspace by **version range**, not
`workspace:`.

## 5. `yarn-classic/`

Package manager: yarn 1 (`yarn.lock`, header `# yarn lockfile v1`). Single
package, not a workspace.

| Dependency | Section | Declared | Lockfile entry | Resolved |
| --- | --- | --- | --- | --- |
| `@babel/runtime` | dependencies | `^7.20.0` | `"@babel/runtime@^7.20.0":` | 7.29.17 |
| `chalk` | dependencies | `^2.4.2` | `chalk@^2.4.2:` | 2.4.2 |
| `lodash` | dependencies | `~4.17.15` | `lodash@~4.17.15:` | 4.17.23 |
| `moment` | dependencies | `2.29.1` (exact) | `moment@2.29.1:` | 2.29.1 |
| `jest` | devDependencies | `^26.6.3` | `jest@^26.6.3:` | 26.6.3 |
| `@types/jest` | devDependencies | `^26.0.0` | `"@types/jest@^26.0.0":` | 26.0.24 |

Traps: the lockfile also holds `chalk@^4.0.0` → 4.1.2 and `lodash@^4.7.0` →
4.18.1 for transitive dependents. A parser must match the direct dependency by
its exact `name@range` key, not by name. Scoped entries are quoted
(`"@babel/runtime@^7.20.0":`); unscoped ones are not. One entry can list
several comma-separated keys. Old on purpose: `moment` 2.29.1 has known
path-traversal and ReDoS advisories; `jest` is several majors behind.

## 6. `standalone-libman/`

`StandaloneLibman.csproj` (`Microsoft.NET.Sdk.Web`, net10.0, no
PackageReferences) and `libman.json`. Nothing is downloaded.

`version` "3.0", `defaultProvider` "cdnjs", `defaultDestination`
"wwwroot/lib".

| `library` | Effective provider | Effective destination | `files` |
| --- | --- | --- | --- |
| `jquery@3.4.1` | cdnjs (default) | `wwwroot/lib/jquery/` | all |
| `bootstrap@4.6.2` | unpkg (override) | `wwwroot/lib/bootstrap/` | all |
| `font-awesome@5.15.4` | cdnjs (default) | `wwwroot/lib` (default) | `css/all.min.css`, `webfonts/fa-solid-900.woff2` |

Old on purpose: jQuery 3.4.1 is before 3.5.0, which fixed the `htmlPrefilter`
XSS advisories (CVE-2020-11022, CVE-2020-11023). Bootstrap 4.6.2 is a major
behind and end of life. `font-awesome` uses the cdnjs library name; on npm the
same files are `@fortawesome/fontawesome-free`.
