# Manage Go modules

Guget manages the requirements in a module's `go.mod` and the `replace`
versions in a `go.work`. It reads these files and asks module proxies about
versions over HTTP, the same way the go command does, and builds the module
graph from `go.mod` files. When you opt in, it also looks up modules no proxy
serves in their own repositories. After an edit it writes `go.mod` and
`go.sum` itself, as `go get` and then `go mod tidy` leave them. It runs the go
command only to restore a module.

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `go.mod` | The module path, the `go` and `toolchain` lines, `require` lines (with `// indirect`), `replace`, `exclude`, and `tool` directives. Each `go.mod` is a project named by its module path. |
| `go.sum` | Its lines, to write it after an edit. It is the project's lockfile. |
| `go.work` | Its `go`, `toolchain`, `use`, and `replace` directives. A `go.work` is a project of its own, and each module it uses is a member of it. Guget reads the used modules even in folders it would otherwise skip, such as `vendor/`. |
| `go.work.sum` | Only whether it exists. It is the `go.work` project's lockfile. |
| `vendor/modules.txt` | Only whether it exists, to know that a module or workspace is vendored. |
| `.go` files | Their imports, before Guget removes a requirement or writes `go.sum`. To write `go.sum`, also the imports of the dependencies' packages, from the module cache or the module's zip (`@v/<version>.zip`). |
| The go env file | Settings made with `go env -w`, such as `GOPROXY`, `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB`, `GOSUMDB`, and `GOAUTH`. It is the file `GOENV` names, or `go/env` in your user configuration folder. |
| `$GOROOT/go.env` | The defaults your Go installation ships, such as `GOPROXY=https://proxy.golang.org,direct` and `GOSUMDB=sum.golang.org`. See [Settings](#settings). |
| `.netrc` | Credentials for module proxies: the file `NETRC` names, or `~/.netrc`. On Windows, `%USERPROFILE%\_netrc`, or `%USERPROFILE%\.netrc` when there is no `_netrc`, as the go command reads them. |

A requirement is a package of kind `require`, or `indirect` when its line
ends in `// indirect`. Its requested and installed version are the same
version, because `go.mod` names one exact version and minimal version
selection never goes below it. A `replace` in `go.work` that names a version
is a package of kind `replace`.

Guget cannot change some requirements, and says why in the detail panel:

- A module the workspace uses (`workspace module`). Its code comes from your
  folder, not a version.
- A module that a `replace` directive points somewhere else, in `go.mod` or
  in `go.work`. Change the `replace` instead.
- A version that is not a semantic version.

## Settings

Guget reads each go setting the way the go command does: the environment
wins over the go env file, which wins over `$GOROOT/go.env`. An empty
environment variable counts as unset. A setting the go env file names, even
with an empty value, hides the one in `go.env`.

Guget finds `GOROOT` from the `GOROOT` variable, then from the go env file,
then from the `go` command on your `PATH`: the folder two or three levels
above it, after following symlinks, when that folder holds `pkg/tool`. The
go command looks above its own executable in the same way. When Guget finds
no Go installation, it reads no `go.env`. `GOPROXY` then defaults to
`https://proxy.golang.org,direct`, and `GOSUMDB` is unset.

`guget sources` and the TUI's `s` panel name the variable or the file each
`GOPROXY` came from, and the project reloads when the go env file or
`go.env` changes.

## Sources and privacy

Guget uses the module proxies that `GOPROXY` names, in order, as the go
command does:

- After a `404 Not Found` or `410 Gone`, Guget tries the next entry.
- After any other error, it tries the next entry only when a `|` follows the
  failed entry. After a `,` the error stands. For example,
  `GOPROXY=https://a.example|https://b.example` asks `b.example` when
  `a.example` is down; `https://a.example,https://b.example` does not.
- `direct` and `off` end the list; later entries are ignored. Guget never
  fetches from version control, so a module that only `direct` would find
  shows `not found on proxy.golang.org; GOPROXY then falls back to direct,
  which guget does not fetch`, unless you [ask the go command](#modules-no-proxy-serves).
- An entry without a scheme, such as `goproxy.cn`, means `https://`. A
  `file://` entry is read from disk.

The row's source is the first proxy in `GOPROXY`. When a later one answers,
the detail panel names the proxy that did.

```bash
guget sources --project ./src --ecosystem go --format json
```

`guget sources` and the TUI's `s` panel list each `GOPROXY` entry the go
command uses, with the public proxy first. Each row says where it was
configured: `GOPROXY` for the environment, the go env file's path, the path
of `go.env`, or nothing for the default. A proxy URL is shown without its
user name and password. `direct` and `off` entries are listed as they are.
When `GOPRIVATE` or `GONOPROXY` is set, a last row named `direct` shows its
patterns, such as `GOPRIVATE=corp.example/*`.

**Authenticated** is set when the proxy's URL holds credentials, or when
`GOAUTH` gives credentials for it (see [Proxy credentials](#proxy-credentials)).

### Private modules

A module is private when its path matches `GOPRIVATE`, `GONOSUMDB`, or
`GONOPROXY`. `GONOSUMDB` and `GONOPROXY` default to `GOPRIVATE`. A private
module's path never reaches OSV, pkg.go.dev, or `proxy.golang.org`:

- A module that matches `GONOPROXY`, or `GOPRIVATE` when `GONOPROXY` is not
  set, is not fetched through any proxy. Its row says `private module
  (GOPRIVATE); guget does not fetch it`, or `(GONOPROXY)` when that is the
  setting that matched. Versions and dependencies refuse it with the same
  message.
- When you set `GONOPROXY` so that a private module goes through `GOPROXY`,
  Guget skips `https://proxy.golang.org` in the list for that module. The go
  command would try it after a corporate proxy that says `404`. When only
  `direct` or `off` is left, as with the default `GOPROXY`, the row says
  `private module (GOPRIVATE); guget does not send it to the public proxy`,
  naming whichever of `GOPRIVATE` or `GONOSUMDB` matched.
  With `GUGET_GO_LIST=1` and `direct` left, Guget looks the module up in its
  repository.

### Advisories

Guget checks advisories with [OSV](https://osv.dev) for public modules only.
A module is public when the go command checks it against the public checksum
database, `sum.golang.org`: it is not private, and `GOSUMDB` names
`sum.golang.org` (with or without a key or URL, or as its alias
`sum.golang.google.cn`). The go command already sends such a module's path to
`sum.golang.org`. A module that `https://proxy.golang.org` serves is public
too, since that proxy serves public modules only.

This does not depend on which proxy serves the module. Behind a corporate
proxy such as Artifactory or Athens, public modules still get advisories,
and so do modules fetched with `GOPROXY=direct`. Other modules show why they
were not checked:

| Message | Why |
| --- | --- |
| `Not checked: private module (GOPRIVATE)` | The path matches `GOPRIVATE`, `GONOSUMDB`, or `GONOPROXY`, as named. |
| `Not checked: GOSUMDB=off and <host> is not the public Go proxy` | No checksum database, and a proxy other than `proxy.golang.org` served the module. |
| `Not checked: GOSUMDB names <name> and <host> is not the public Go proxy` | Your own checksum database, which may serve private modules. |
| `Not checked: <host> is not the public Go proxy` | `GOSUMDB` is not set, as when Guget finds no Go installation. |
| `Not checked: GOSUMDB=off` | No checksum database, and no proxy served the module (`GOPROXY=direct` or `off`, or a private route). |
| `Not checked: GOSUMDB names <name>, not sum.golang.org` | Your own checksum database, and no proxy served the module. |
| `Not checked: GOSUMDB is not set` | No checksum database is known, and no proxy served the module. |

The module name links to `pkg.go.dev`, and Guget offers its repository for
release notes, only for public modules.

See [vulnerabilities and privacy](../tui.md#vulnerabilities-and-privacy) for
the rules across ecosystems.

### Proxy credentials

Guget sends credentials to `https://` proxies as `GOAUTH` (Go 1.24 and
later) says, the way the go command does. `GOAUTH` is a `;`-separated list;
without it, Guget uses `netrc`. Plain `http://` proxies get no credentials,
except those written in the proxy URL itself.

| Entry | What Guget does |
| --- | --- |
| `netrc` | Sends the `.netrc` login and password for the proxy's host. An entry needs both a login and a password, and a `machine` must name the host as the URL does, with its port: `machine proxy.example:8443` for `https://proxy.example:8443`. Entries after `default` are ignored. |
| `off` | Sends no credentials. It cannot be combined with other entries. |
| `git <dir>` | After a proxy answers `401` or `403`, runs `git credential fill` in `<dir>`, an absolute path, and sends the user name and password git returns. Git is told not to prompt. |
| any other command | Runs the command (words split on spaces, quotes allowed) once before the first request. It prints URL prefixes and the headers to send to them, as `go help goauth` describes. After a `401` or `403` (or another `4xx`, as described below), Guget runs it again with the URL as its last argument and the response's status line on its input, then retries once. |

Earlier entries win when two give credentials for the same URL prefix. A
request uses the credentials of its longest matching prefix.

Guget differs from the go command in a few ways, to keep the TUI quick and
free of side effects:

- The go command runs the commands again after any `4xx` answer. Guget does
  after `401` or `403`, and after any other `4xx`, such as `404` or `410`,
  only when the request carried no credentials and no earlier run for that
  host came up empty.
- A command's input holds the response's status line only, not its
  headers.
- Guget never runs `git credential approve` or `git credential reject`.

An invalid `GOAUTH`, such as `off;netrc`, makes every `https://` request
fail with the reason, as it does for the go command.

### Modules no proxy serves

Set `GUGET_GO_LIST=1` to have Guget look up modules it cannot fetch through
a proxy in their own repositories: private modules that `GONOPROXY` or
`GOPRIVATE` sends to version control, and modules `GOPROXY` leaves to
`direct`. Guget does this itself, the way the go command does, without
running the go command or git:

1. It finds the repository. Hosts the go command knows, such as
   `github.com` and `bitbucket.org`, and paths that name their repository,
   such as `git.example.com/team/lib.git`, need no request. Any other host
   is asked for `https://<path>?go-get=1`, and its `go-import` meta tag
   names the repository; when the tag's prefix is shorter than the path,
   the prefix's own page must give the same tag. A tag that names a module
   proxy (`mod`) is read as one.
2. It lists the repository's tags over git's smart HTTP protocol, and turns
   them into versions as the go command does: tags under the module's
   subdirectory for a module that is not at the repository's root, the
   major version the path asks for (`/v2`, or `.v2` on `gopkg.in`), and
   `+incompatible` versions only when the newest compatible version has no
   `go.mod`. A module with no version tags gets the pseudo-version of its
   default branch.
3. It reads `go.mod` at the latest version for the module's deprecation and
   retractions, from `vN/go.mod` when a major version lives in a
   subdirectory.

Guget never clones a repository. Where the server supports partial clones
(`filter`), as GitHub, GitLab, and current git servers do, it fetches each
commit alone and then only the folders on the way to `go.mod`. A server
without filters sends the whole commit, up to 64 MB.

Requests go over `https://` only, with the credentials of
[Proxy credentials](#proxy-credentials): `GOAUTH`, `.netrc` by default.
When a repository answers `401` or `403` and those give nothing new, Guget
asks `git credential fill` once, in your home folder, as git would when the
go command runs it. A project's own git settings never choose the helper.
`GOAUTH=off` turns this off too. `GOVCS` applies as it does for the go
command: by default, git for any module.

The row's source is the repository's URL. Retracted versions stay in the
list and are marked, as they are through a proxy; the versions have no
publication times, and the go-version filter below does not apply to them.
Advisories stay unchecked for private modules. A private module's path goes
only to its own host, never to `proxy.golang.org` or `sum.golang.org`.

Guget reads git repositories only. A module in a Mercurial, Subversion,
Bazaar, or Fossil repository shows an error that says so; serve it through a
module proxy instead.

## Search for a module

```bash
guget search yaml --project ./src --ecosystem go --format json
guget search github.com/spf13/cobra --project ./src --ecosystem go --format json
```

Guget searches [pkg.go.dev](https://pkg.go.dev) with its
[search API](https://pkg.go.dev/v1/api), best match first. Each result is a
module, with the synopsis of its best-matching package and the version
pkg.go.dev lists. pkg.go.dev ranks results by how many packages import them;
it reports no download counts, so `downloads` is empty.

When your query is a module path, Guget also looks it up through your
proxies, and that module comes first with its recommended version: the one
`go get path@latest` picks, the newest release that is neither retracted nor
excluded by your `go.mod`, then the newest prerelease, and for a module with
no tags, the pseudo-version the proxy's `@latest` names.

Your query reaches pkg.go.dev only under the rule that lets a module reach
OSV: it matches none of `GOPRIVATE`, `GONOSUMDB`, and `GONOPROXY`, `GOSUMDB`
names `sum.golang.org` or `GOPROXY` starts with `proxy.golang.org`, and
`GOPROXY` is not `off`. Otherwise Guget looks the query up as a full module
path through your proxies only, and refuses a query that is not one. Results
whose path matches those settings are left out.

The versions search lists come from pkg.go.dev, which follows the public
proxy. When `GOPROXY` does not start with `proxy.golang.org`, a company
proxy may serve other versions. Search, in the TUI too, then adds a note:
`versions from pkg.go.dev, not GOPROXY (HOST)`. Use `show MODULE --versions`
for the versions your proxy serves.

In the TUI, press `/` to look up a module and add it.

## List a module's versions

```bash
guget show github.com/spf13/cobra --versions --ecosystem go --project ./src
```

In the TUI, press `v`. Versions come from the version list of the first
proxy that has the module, newest first, with the publish time each
version's `.info` gives. They follow the go command's rules:

- Versions of another major version's path are not listed. `example.com/lib`
  lists `v1.x` and `v0.x` versions, and `+incompatible` versions for modules
  that never adopted a `/v2` path. `example.com/lib/v2` lists `v2.x`.
- Pseudo-versions are left out, unless the module has no tagged version. Then
  the list is the one pseudo-version `go get` would pick.
- Versions your `go.mod` excludes are left out.
- Versions that the module's latest `go.mod` retracts stay, marked with the
  retraction's reason, such as `retracted: broken build`.
- A module whose latest `go.mod` has a `// Deprecated:` comment shows that
  message for the whole module.

These match `go list -m -versions -retracted`.

For a public module, the details also name its license, as pkg.go.dev
detects it (`Apache-2.0, MIT`), and its repository. The repository is the
GitHub, GitLab, Bitbucket, or Codeberg repository for a path on those hosts,
otherwise the one pkg.go.dev names, otherwise the `Origin` URL in the newest
version's `.info`, which covers vanity paths such as `go.uber.org/zap`.

## Add a module

```bash
guget add github.com/spf13/cobra --version v1.8.1 --project ./src --file svc/go.mod --dry-run
```

The only kind is `require`; Go has no development dependencies. The version
must be a full semantic version with its `v`, such as `v1.8.1`, a
`+incompatible` version, or a pseudo-version. Its major version must match the
path: `v2.0.0` belongs to `example.com/lib/v2`, not `example.com/lib`. A new
major version is a different module, so add the `/v2` path.

Without `--version`, Guget adds the newest release your `go` line can use. A
module with no release gives its newest prerelease, and one with no tags the
pseudo-version of its newest commit, as `go get` does. `go get` raises your
`go` line when that version needs a newer Go; Guget refuses instead and names
the limit, and `--version` adds the version anyway.

When Guget writes `go.sum` too, `go.mod` ends as `go mod tidy` leaves it (see
[Guget writes go.mod and go.sum](#guget-writes-gomod-and-gosum)). When Guget
leaves `go.sum` to the restore, it writes a direct requirement where the go
command keeps direct requirements:

- From `go 1.17` on, the new line goes into the last `require` block that
  holds only direct requirements without comments, where sorting puts it.
  A single `require` line of that kind becomes a block of two.
- With no such block, a new `require` line goes before the block of
  `// indirect` requirements, or after the last `require` statement, or at
  the end of the file.
- Before `go 1.17`, the line goes into the last `require` statement.

```go
require (
	github.com/spf13/cobra v1.8.1
	golang.org/x/text v0.21.0
)

require github.com/inconshreveable/mousetrap v1.1.0 // indirect
```

It then keeps every other byte of `go.mod`: indentation, line endings,
comments, and the order of existing lines. The restore formats the file: the
go command splits a block that mixes direct and `// indirect` lines, and from
`go 1.27` it gathers all requirements into one direct and one indirect block.

`go get` itself writes a newly added module with `// indirect`, even when your
code imports it, and `go mod tidy` removes the marker later. Guget writes the
line without the marker.

An add, and a fix, raises the other requirements as an update does.

A fix of a module that only other modules require (`guget update MODULE
--version V`, with V above the version the build uses) adds it as `go get`
does: with `// indirect`, sorted into the last block of `// indirect`
requirements. A single `// indirect` line becomes a block of two. With
neither, the line goes where a direct one would.

Guget refuses to add a module that `go.mod` already requires, directly or
`// indirect`. Change its version instead. A `go.work` has no requirements;
add the module to the `go.mod` of a module the workspace uses. Guget also
refuses to add the module's own path.

## Remove a module

```bash
guget remove github.com/spf13/cobra --project ./src --file svc/go.mod --dry-run
```

Guget deletes what `go mod edit -droprequire=github.com/spf13/cobra` deletes:
every `require` line for the module, with the comment lines directly above
it. A block left with one line becomes a single `require` line, and an empty
block goes, as the go command writes them. The requirements that only the
removed module needed go too, when Guget writes `go.sum`. `replace` and `exclude` directives
for the module stay, as they do with the go command.

Guget refuses while the module is still used, because `go mod tidy` would add
it back:

- a `.go` file of the module, tests included, imports one of its packages;
- a `tool` directive names one of its packages.

The message names the file or tool, such as `example.com/svc still uses
github.com/spf13/cobra (imported by cmd/root.go)`. Remove the use first.
Guget ignores `vendor/`, `testdata/`, folders starting with `.` or `_`, and
folders with their own `go.mod`, as the go command does. An import belongs to
the required module with the longest matching path, so removing
`example.com/lib` is allowed while only `example.com/lib/sub`, a module of
its own, is imported.

When another module still needs the one you remove, `go mod tidy` lists it again
as `// indirect`, at the version that module asks for. Guget writes that, and
the plan has a `keep as indirect` row with the module that needs it:

```text
guget: github.com/spf13/pflag stays as indirect: github.com/spf13/cobra needs it
```

`d` shows the same text in the status line. When the requirement was
`// indirect` at that version already, nothing would change, so Guget refuses
with the same words. `go get path@none` is another thing: it lowers or removes
the module that needs it.

Without a `go.sum`, Guget only deletes the line, and the next restore lists the
module again.

A `replace` in `go.work` is not a requirement. Guget refuses to remove it and
suggests `go work edit -dropreplace=<path>`.

## Update a module

`u`, `v`, and `guget update` rewrite the version on the requirement's line,
or the replacement version of a `go.work` `replace`. `go.mod` names one exact
version, so the version replaces the old one.

`Ctrl+U` and `guget update` without a module also update the `// indirect`
requirements, each to its own update target. To move one module and only what
it needs, use `u` or `guget update MODULE`.

### Name a version below what another module needs

Go refuses a `go.mod` that requires a module below the version its own module
graph selects (`updates to go.mod needed`). So Guget writes the lowest version
Go accepts, the one `go mod tidy` would write, for `v`, `guget update MODULE
--version V`, and `guget add MODULE --version V`:

```text
guget: warning: github.com/spf13/pflag v1.0.3 (go.mod): github.com/spf13/cobra v1.8.0 needs v1.0.5, so go.mod gets v1.0.5
```

When nothing is left to write, Guget refuses with exit 4. That is so when
`go.mod` has that version already, and when it has no line for the module,
because the build uses that version already:

```text
guget: edit refused: github.com/spf13/pflag v1.0.3: github.com/spf13/cobra v1.8.0 needs v1.0.5, which the build uses already
```

A `replace` of the module does not change this: Go checks the `require` line
all the same.

In a `go.work` workspace, Go builds with the highest version any member needs
and accepts every member's `go.mod`. Guget still holds each `go.mod` to what its
own graph needs, because `go mod tidy` and `GOWORK=off` read it alone. A version
below what only another member needs is written as you name it, with a warning:

```text
guget: warning: github.com/spf13/pflag v1.0.3 (m/go.mod): builds with go.work use v1.0.5, which example.com/n needs
```

Guget finds the `go.work` as Go does: the one `GOWORK` names, or the nearest one
above the module, also outside the folder you point Guget at. With `GOWORK=off`
it checks none. When it cannot read a module graph, it writes the version you
name and warns `could not check what else needs MODULE`.

### What moves with it

In a `go.mod`, Guget writes the rest of what `go get path@version` writes,
following the module's own graph, as with `GOWORK=off`:

- Each requirement the new graph selects higher rises to that version, until
  every requirement is the version minimal version selection picks. A raised
  line keeps its place and its `// indirect`.
- When the module has a package at its root, the module of each package that
  package imports, directly or not, is required too when `go.mod` lacks it:
  `// indirect`, in the last `// indirect` block, or on a `require` line of
  its own when `go.mod` has no `// indirect` line. To find those packages,
  Guget reads the module's zip, from the module cache or its proxy. It skips
  this when no requirement rises and `go.mod` already names every module of
  the graph, because nothing could be added.
  When several modules move at once and `go.sum` exists, Guget first downloads
  the zips that writing `go.sum` needs anyway, up to 16 at a time.

- The `go` line rises to the highest `go` line of the modules in the graph. A
  `toolchain` line that names that release or an older one is removed.
- A `go.mod` with `tool` lines gets at least `go 1.24`.

`go mod tidy` then adds the requirements that are missing, drops those no
package needs, and sets `// indirect`. Guget writes that too, together with
`go.sum`.

`Ctrl+U`, and `guget update` without a module, end as one `go get` of all the
updates. When `go mod tidy` drops a module that was updated, what only that
update raised goes back to where the other updates need it.

The status line names the changes, such as `raises golang.org/x/net to
v0.30.0; adds golang.org/x/image v0.45.0; drops golang.org/x/sys`. The CLI plan
has an `update version`, `add reference`, or `remove reference` row for each.
The package of the `go` line's row is `go`.

Guget edits only the module's own line, and leaves `go.sum` to the restore,
when it cannot match `go get`:

- a module of the new graph requires the module at a higher version, which
  `go get` meets by lowering other modules;
- an imported package is missing or ambiguous, which `go get` looks up or
  fails on;
- the `go` line is older than 1.17, or missing;
- `go.mod` has `replace` or `exclude` directives;
- a `go.mod` or module of the graph cannot be read.

Guget writes the raises but not the `go` line, and leaves `go.sum` to the
restore, when the `go` line cannot rise:

- The `go.work` that uses the module names an older Go. `go get` raises that
  line too, and Guget does not: `go.work needs go raised to 1.23`.
- `GOTOOLCHAIN` is `local` or one release, and that release is older: `go.mod
  needs go 1.23; GOTOOLCHAIN has go 1.22.12`.

Guget offers the versions the go command would. The latest stable version is
what `go get -u` and `go list -m -u` upgrade to:

- The newest release that is neither retracted nor excluded and is not older
  than the current version. A prerelease is offered only when the current
  version is itself a prerelease or pseudo-version and no release reaches it.
- `+incompatible` versions count only when the current version is one, when
  the module has nothing else, or when the module's newest version without
  `+incompatible` that is not retracted has no `go.mod` of its own. A
  `go.mod` there means the author moved to major-version paths such as
  `/v2`, and the go command then leaves `+incompatible` versions out.
- For a module at a pseudo-version that no tag reaches, the version the
  proxy's `@latest` names, when it is newer. That is usually a newer
  pseudo-version.

`u` writes the safe update: the newest of those versions in the current
major version whose own `go.mod` does not ask for a newer Go than your
project. It takes a `+incompatible` version only when the current version is
one. The `go` line check is Go's counterpart of the framework compatibility
Guget checks for NuGet packages. Since Go 1.21, `go get` and `go mod tidy`
raise your `go` line to the highest `go` line of the modules they select, so
a version that needs a newer Go would change your project's minimum Go
version:

- The limit is your `go.mod`'s `go` line, or its `toolchain` line when that
  names a newer release. With `go 1.21` and `toolchain go1.22.3`, a module
  that needs `go 1.22` is offered; `go get` still raises your `go` line to
  `1.22`, which the toolchain you build with supports.
- A `go` line without a patch number, such as `go 1.21`, counts as
  `go 1.21.0`: every Go 1.21 release builds a module that says `go 1.21.0`.
  `go get` still rewrites your line to `go 1.21.0` when it selects one. A
  module that says `go 1.21.3` is held back.
- A version whose `go.mod` has no `go` line, or that Guget cannot read, is
  not held back. A project with no `go` line holds nothing back.
- Guget reads the `go.mod` of the four newest candidates one by one and
  stops at the first that fits. When none of them fits, it searches the
  older ones by halves, because a module's `go` line rises with its
  versions, and offers the newest version whose `go.mod` it read and that
  fits.
- Guget reads at most 16 `go.mod` files for a module, which is enough for a
  module with 4,000 newer versions. If the module lowered its `go` line
  again in some release, Guget can miss a newer version that fits; `v` lets
  you pick it. Opening `v` reads up to 32 more, to mark the versions that need
  a newer Go.
- When no version fits, `u` offers nothing, and `v` still lists the newer
  versions.
- For a `go.work` replacement, the limit comes from the `go.work`.

`v` ignores the `go` line, so you can still pick a version that needs a newer
Go. With `update-target` set to `stable`, `u` ignores it too and writes the
latest stable version. See [update target](../settings.md#update-target).

A newer major version lives at another path, such as `example.com/lib/v3`,
so changing the version cannot reach it. The detail panel names it, such as
`example.com/lib/v3 v3.1.0 is published under a new module path`. Add the
new path and change your imports to move to it.

To find it, guget asks the proxy for the next major paths. The first time
proxy.golang.org is asked for a path that does not exist, it can take many
seconds to answer, so the rows do not wait for it. The TUI adds the note to
the detail panel when the answer comes. The CLI does not look for newer
majors.

A current version that is retracted shows the retraction's reason. A
deprecated module shows its deprecation message.

## Restore and update go.sum

`r` in the TUI, `guget restore`, and `--restore` on `add`, `update`, and
`remove` run, in the module's folder:

1. `go mod tidy`, which records the checksums of every module the build
   needs, raises requirements the new versions need, and drops requirements
   nothing imports.
2. `go get path@version` for each module the same command, or the TUI
   since its last restore, added or changed that no `.go` file imports yet,
   with `GOWORK=off`. `go mod tidy` drops such a module, so this puts it back
   the way `go get` adds a module, marked `// indirect` until code imports
   it. A separate `guget restore` knows no earlier edits and skips this step,
   so the module stays dropped.
3. `go mod vendor`, when the module has `vendor/modules.txt`. In a workspace
   it runs with `GOWORK=off`.
4. `go work vendor` in the workspace's folder, when the workspace is
   vendored.
5. `go mod download`, when the module does not vendor, which fills the
   module cache so the build needs no network. No code runs.

An add, a removal, or an update, in the TUI or with `guget add`, `update`,
or `remove` without `--restore`, edits `go.mod` and writes `go.sum` (see
[Guget writes go.mod and go.sum](#guget-writes-gomod-and-gosum)), and runs
nothing. When Guget leaves `go.sum` to the restore, it stays behind until the
restore runs these steps. Guget plans them from `go.mod` as written, so `go get` fetches
the version an update wrote and the module an add declared.

After a `guget add` of a module no code imports, the warning says to import
it first:

```text
go.sum is behind: import github.com/pkg/errors, then run guget restore --file go.mod, which drops a module no package needs; add --restore keeps it
```

Every command runs with `GOTOOLCHAIN=local`, so the go command never
downloads the toolchain a `go.mod` asks for. A module with requirements but
no `go.sum` yet gets the same commands, which create `go.sum`. A `go.work`
has a command only when the workspace is vendored: building the workspace
updates `go.work.sum`.

`go mod download` alone is not enough after a change: it records only the
`go.mod` checksums, and the build then fails with `missing go.sum entry`.
That is why it runs after `go mod tidy`.

### Guget writes go.mod and go.sum

After an edit, Guget writes `go.mod` and an existing `go.sum` byte for byte as
`go get` and then `go mod tidy` (Go 1.27) would. It never creates a `go.sum`,
and without one it writes only the edit and [what `go get` moves with
it](#what-moves-with-it). It loads the packages
tidy loads: the main module's, with tests and `tool` packages, what they
import, and what the tests of those packages import. Every file counts
whatever its build tags, except files that need `ignore`. Kept lines stay
as they are. New hashes come from the module zip and `go.mod` Guget read,
and are checked against the checksum database `GOSUMDB` names, unless
`GOSUMDB=off` or `GONOSUMDB` (or `GOPRIVATE`) matches the module. A hash
that differs from `go.sum` or the database fails the write.

Guget leaves `go.sum` to the restore, with the reason on the status line,
as in `go.sum is left to restore: go.mod needs golang.org/x/net raised to
v0.30.0`, when:

- the edit added a module that no `.go` file imports yet, which tidy would
  drop.
- Guget could not match `go get` for the edit, or the `go` line cannot rise
  (see [What moves with it](#what-moves-with-it)).
- `go.mod` had a requirement below what another module needs before the edit.
- tidy would raise a module again that the edit lowers.
- the `go` line is older than 1.17, or missing.
- the `go` line is 1.17 and Go 1.16 would load a package from another module.
  Tidy fails there too.
- `go.mod` has `tool` lines, a `toolchain` line, and a `go` line older than 1.24.
- `go.mod` has `replace`, `exclude`, or `ignore` directives.
- the module is vendored.
- an import is ambiguous.
- no module of the graph provides an import, as in `no module in go.mod
  provides go.uber.org/zap`. Tidy would look for its latest version.

`go.work.sum` is always left to the go command.

## Dependency trees

`t` in the TUI shows what a version of a module requires: the `require` lines
of that version's `go.mod`, as the proxy serves it (`@v/<version>.mod`).

`T` and `guget list --include-transitive` show the resolved module graph.
Go keeps no graph in a file, so Guget builds it the way `go mod graph` does,
from the `go.mod` of every module version the graph reaches, and reports
where the graph came from as `go.mod files`. It runs no go command and
writes nothing.

- For a `go.mod`, the module's own graph, as with `GOWORK=off`. For a
  `go.work`, the workspace's graph.
- A module whose `go.mod` says `go 1.17` or later is pruned: the graph has
  its requirements but not theirs. Below a module with an older `go` line,
  or none, every requirement is followed. In a workspace, a module whose
  selected version is higher than a workspace module asks for is followed
  again at that version, as the go command does.
- `replace` directives of the main module say where a module's `go.mod`
  comes from: another version, or a folder. In a workspace, `go.work`'s
  `replace` wins over those of the modules it uses. An `exclude` directive
  drops a requirement on that version.
- A `go.mod` the module cache holds (`GOMODCACHE`, or `pkg/mod` under
  `GOPATH`) is read from there, as the go command reads it. Any other comes
  from the module's `GOPROXY` (`@v/<version>.mod`), with the same
  credentials and privacy rules as version lookups. A module that only
  version control serves, through `GOPRIVATE`, `GONOPROXY`, or `direct`,
  must already be in the module cache; otherwise the tree names it and
  says to run `go mod download`.

Each module appears once, at the version minimal version selection picks: the
highest version of it anywhere in the graph, as `go list -m all` reports.
Each module's children are the modules its own `go.mod` requires, at their
selected versions. A module is direct when the project's `go.mod` requires it
without `// indirect`.

## Limits

- Modules that match `GOPRIVATE` or `GONOPROXY`, and modules only `direct`
  would find, show their versions from `go.mod` but no updates or versions,
  unless you set `GUGET_GO_LIST=1`. Private modules get no advisories.
- Guget reads git repositories over `https://` only: not over SSH, not
  `GOINSECURE` hosts over plain HTTP, and not Mercurial, Subversion,
  Bazaar, or Fossil repositories.
- Search needs pkg.go.dev. With your module settings private or `GOPROXY`
  off, it finds a module by its full path only.
- A `go.work` `replace` can have its version changed but cannot be removed.
- Guget does not change `replace`, `exclude`, `retract`, or `tool` directives
  in `go.mod`. It changes the `go` and `toolchain` lines only as an edit of a
  requirement does.
- Moving to a new major version means changing the module path and your
  imports. Guget names the successor but does not make that change.

## Troubleshooting

**`search` says it does not send the query to pkg.go.dev.** The query
matches `GOPRIVATE`, `GONOSUMDB`, or `GONOPROXY`, `GOPROXY` is `off`, or
neither `GOSUMDB` nor `GOPROXY` points at the public Go services. Search for
the full module path, such as `github.com/spf13/cobra`.

**A module shows `private module (GOPRIVATE); guget does not fetch it`** (or
`(GONOPROXY)`). Its
path matches `GOPRIVATE` or `GONOPROXY`, so only its repository serves it.
Set `GUGET_GO_LIST=1` to have Guget look it up there (see
[Modules no proxy serves](#modules-no-proxy-serves)).

**A private module shows `401 Unauthorized` with `GUGET_GO_LIST=1`.** Guget
found no credentials for the repository. Add its host to `.netrc`, set
`GOAUTH`, or set up a git credential helper for the host; check the helper
with `git credential fill` from your home folder.

**A module shows `no go-import meta tag at https://<path>?go-get=1`.** The
host did not name a repository for the path. Check the path, or that the
host's go-get page answers without signing in; `GOAUTH` credentials are sent
with that request too.

**A module shows `not found on <host>`.** No proxy in `GOPROXY` has it, and
the list does not fall back to `direct`. Check the path, or add a proxy that
serves it.

**A module shows `<host>: 403 Forbidden` though a later proxy has it.** The
entry is followed by `,`, which moves on only after `404` or `410`. Use `|`
after it to move on after any error, or check the proxy's credentials.

**A proxy answers `401 Unauthorized` though `.netrc` has its host.** The go
command, and Guget, match the `machine` against the host and port, need a
`password`, and read nothing after `default`. Write `machine
proxy.example:8443` for a proxy on port 8443, or set `GOAUTH` (see
[Proxy credentials](#proxy-credentials)). Credentials go to `https://`
proxies only.

**`u` does not offer the newest version.** That version's
`go.mod` asks for a newer Go than your `go` or `toolchain` line, so `go get`
would raise your project's minimum Go version. Press
`v` to pick it anyway. See [Update a module](#update-a-module).

**Removing a module is refused because something uses it.** Delete the
imports or the `tool` directive the message names, then remove it again.

**An added module disappeared after `go mod tidy`.** Nothing imports it yet,
and `go mod tidy` drops unused requirements. `guget restore` runs it too, and
drops the module as well. Import one of the module's packages to keep it.
Until then, `guget add MODULE --restore` keeps the module as `// indirect`,
and so does `r` in the TUI session that added it, up to the next `go mod
tidy` or `guget restore`.

**`go build` reports `missing go.sum entry`.** `go.sum` is out of date after
an edit Guget left to the restore. Press `r` in the TUI or run
`guget restore`.

**The restore fails with `go.mod requires go >= 1.xx (running go
1.yy; GOTOOLCHAIN=local)`.** The `go.mod` asks for a newer go than the one
installed, and Guget runs the go command with `GOTOOLCHAIN=local` so that it
never downloads a toolchain. Install that Go version.
