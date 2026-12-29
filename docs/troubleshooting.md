# Troubleshoot Guget

Start by checking the executable and SDK:

```bash
guget version
dotnet --version
```

Use an explicit workspace directory in subsequent commands. The examples assume
`src/App/App.csproj` exists beneath your current directory.

## The command is not found

On Linux or macOS, check the executable selected by your shell:

```bash
command -v guget
```

The default installer uses `/usr/local/bin` or `~/.local/bin`. Open a new terminal
after installation and confirm its installation directory is on PATH.

On Windows PowerShell:

```powershell
Get-Command guget
```

The default Windows installation is
`%LOCALAPPDATA%\Programs\guget\guget.exe`. Restart VS Code if it was running
when PATH changed. A custom `GUGET_INSTALL` destination also needs to be on PATH.

## VS Code opens a different version

Set `guget.binaryPath` to the absolute executable you want. The extension checks
standard installation directories before PATH, so it may find a different copy
from your shell. See the [extension settings](../vscode-guget/README.md#settings).

## No projects or unexpected projects appear

`--project` takes a directory, not a solution or project filename:

```bash
guget list --project ./src --format json
```

Choose a directory above the intended projects. Guget scans its descendants and
excludes common build-output and tool directories, such as `bin`, `obj`, and
`build`, but finds a project there when a `.sln` or `.slnx` file lists it.
Inside a Git repository it also skips paths that Git ignores. If a project is missing because its directory is
ignored, pass `--include-ignored`. See
[project support](project-support.md). Check that project XML is readable and
complete, especially during an editor save.

A .NET project file Guget cannot read stops the scan. Guget names the file and
the cause first, and exits with code 2:

```text
guget: cannot read b/B.csproj: missing import missing/Common.props
```

Create the missing file, or make the import optional with
`Condition="Exists('...')"`. In the TUI the status row says the same; fix the
file and press Ctrl+R.

A `package.json`, `go.mod`, `Cargo.toml`, or `pom.xml` Guget cannot read is
left out with a `cannot read` warning. `list`, `update`, `remove`, `add`, and
`restore` then work on the other projects. They exit with code 7 when they were
asked about that file too: `list`, `restore`, and `update` without `--file`,
and `remove` and `update PACKAGE` without `--file` when the file may have the
package. `--file` for another project, and `add` once it has a project to write
to, exit with code 0. They exit with code 2 and name the file when no other
project was read, when no other project has the package you named, or when
`--file` names that manifest. `update` without a package or `--file` exits with
code 7 in either case. `add` also exits with code 2 when the file is in the
workspace directory itself and no readable manifest is beside it. The TUI names
the file on the status row.

A folder that does not exist gives `guget: src: no such folder`, exit code 2.

For CLI changes, `--file` is relative to `--project`:

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --dry-run --format json
```

The VS Code context menu opens a project's workspace root, such as the folder of
its solution, or the VS Code folder when it has none. Guget then selects the
project. See
[the folder each kind of project opens at](../vscode-guget/README.md#open-a-project-directory).

## The TUI asks for a larger terminal

Resize to at least 70 columns by 12 rows. In VS Code, widen the terminal editor
or hide surrounding panels. Smaller dimensions show a resize message and disable
package actions.

## An update waits or is ignored

Guget makes one package change at a time. A change you press while a save or
reload runs waits in a queue and runs when it ends; the status row shows it as
`queued: NAME`. An update key pressed on the package being updated is
ignored until its update ends and its versions load again. The row being
updated shows the spinner from the key press until its save ends. The footer
shows `reloading...` during a reload, and `saving...` for a save that takes
longer than 80 ms, so a quick save can finish before you see it. `Esc` clears
the queue. See [queued changes](tui.md#queued-changes).

Use `Ctrl+R` if an external edit has not appeared, especially after changes to
parent props or configuration files.

For a controlled single-project change, use the CLI preview/apply steps in the
[CLI guide](cli.md#preview-and-apply-an-update).

## An update is refused, or changes more than one file

Guget edits a version where it is written and never runs MSBuild to decide
where; see [how Guget edits versions](project-support.md#how-guget-edits-versions).
Two results can surprise:

- **More than one file changes.** A condition Guget cannot decide, such as
  `'$(Configuration)' == 'Release'`, a conditional import, or a duplicate
  declaration means restore may read either version, so Guget updates both.
  The preview (`--dry-run`) lists every file. A version taken from a property
  changes every package that reads the property; the status line and the
  preview name them.
- **The update is refused.** The version is computed, for example by a
  property function or from a property no file defines, or it comes from a
  property such as `$(TargetFramework)` that also decides how the project
  builds. Write the version as text, or as a property defined in a file,
  then update again.

Guget does not read MSBuild files outside the workspace that a user's machine
adds, such as an `ImportAfter` directory or a `CustomAfterMicrosoftCommonTargets`
variable. If such a file sets a package's version, restore uses that version
whatever the project's files say; change it there.

## Private source authentication fails

Inspect the source names and URLs:

```bash
guget sources --project ./src --format json
```

Check the source's V3 service-index URL and the credentials or credential provider
used for that source. Guget names a NuGet source by its key in `NuGet.Config`,
here `company`, and says what it answered in the same words in the CLI and the
TUI.

A CLI command warns once for each thing the failure left unknown, and names up
to three of the packages:

```text
guget: warning: nuget: metadata unavailable: source company wants credentials, and none were found for it (Acme.Widgets)
guget: warning: nuget: vulnerabilities not checked: source company wants credentials, and none were found for it (Newtonsoft.Json)
```

`metadata may be incomplete` means another source answered, so the package may
have newer versions than Guget shows. With `--format json`, the package's row has
the reason in `metadataError`, whether no source answered or only some did, and a
row whose vulnerabilities were not checked has it in `advisoryError`.

In the TUI, `u` on a package whose lookup failed, and the detail panel's
`lookup failed`, say the same. The status line starts with
`✗ Cannot update NAME:` and ends with `; ctrl+r retries · l for logs`. The log
has one line for the source, such as
`NuGet company: 1 package not checked: did not answer within 30s`.

| Words | Meaning | Next step |
| --- | --- | --- |
| `company wants credentials, and none were found for it` | A 401 or 403, and Guget sent no credentials. | Add credentials for it to `NuGet.Config`, or install a credential provider. |
| `company refused the credentials` | A 401 or 403 to the credentials from `NuGet.Config` or a credential provider. | Check its credentials in `NuGet.Config`, or sign in again. |
| `company could not be found (DNS)` | The host name in the source URL does not resolve. | Check its URL in `NuGet.Config`. |
| `company is not a NuGet V3 service index` | The URL answers with something else, such as a web page or a NuGet V2 feed. | Check that its URL in `NuGet.Config` is a NuGet V3 service index. |
| `company answered with a server error (500)` | The server failed. | Try again later. |
| `company did not answer` | No answer within the 15 seconds Guget gives a request. | None. |
| `HOST refused the request as unauthorized (credentials missing or refused)` | A 401 from a registry of another ecosystem. | None. |
| `HOST refused access (403 Forbidden)` | A 403 from a registry of another ecosystem. | None. |
| `HOST is limiting requests (rate limited); try again in a few minutes` | The source is throttling requests. Credentials are not the problem: wait, then press `Ctrl+R`. | None. |

Python indexes are worded the same way: `HOST wants credentials, and none
were found for it`, `HOST refused the credentials`, and `HOST refused
access; no credentials were sent`. Other ecosystems show the 401 and 403 lines
above. Search and restore can differ, so check both:

```bash
guget search Newtonsoft.Json --project ./src --source company --format json --timeout 30s
guget restore --project ./src --file App/App.csproj --interactive
```

Replace `company` and the package ID with values from your source. Run interactive
authentication in a terminal.

If Guget sends no credentials or the wrong ones, check how they reach it:

- A `NuGetPackageSourceCredentials_<source name>` variable must match the
  source key exactly, including case on Linux, and have the form
  `Username=<user>;Password=<token>`. It overrides the configuration file.
- A `%NAME%` reference in a configuration value expands only when `NAME` is set
  in the environment that runs Guget. An undefined `%NAME%` stays as written,
  and `$NAME` is never expanded.
- A `<packageSourceCredentials>` entry needs both a username and a password.
  Otherwise Guget, like `dotnet restore`, rejects the whole file.
- Encrypted `Password` values work only on Windows. Use `ClearTextPassword`
  with a `%NAME%` reference elsewhere.

Keep credentials out of committed files and shared logs. See
[private sources](sources.md#use-a-private-source).

## Authentication fails in npm, Python, Cargo, Go, or Maven/Gradle

Guget finds credentials where each package manager finds them. List the
sources and check that the private one shows credentials:

```bash
guget sources --project ./src --ecosystem npm --format json
```

| Ecosystem | Where credentials go |
| --- | --- |
| npm | `.npmrc`: `//HOST/PATH/:_authToken=${TOKEN}`, or `_auth`, or `username` with `_password`. Yarn 4 uses `.yarnrc.yml`. See [npm sources](ecosystems/npm.md#sources-and-authentication). |
| Python | The project tool's index settings: `UV_INDEX_<NAME>_USERNAME` and `_PASSWORD`, Poetry's `http-basic`, PDM's `[pypi.<name>]`, or `.netrc` and the keyring. See [Python sources](ecosystems/python.md#sources-and-authentication). |
| Cargo | A credential provider: `cargo:token` with `CARGO_REGISTRIES_<NAME>_TOKEN`, or `cargo:token-from-stdout`. See [registry authentication](ecosystems/cargo.md#registry-authentication). |
| Go | `GOAUTH`, or `.netrc` when `GOAUTH` is not set. See [proxy credentials](ecosystems/go.md#proxy-credentials). |
| Maven/Gradle | A `<server>` in `settings.xml` whose `<id>` is the repository's, or the repository's `credentials` block in Gradle. See [Maven/Gradle credentials](ecosystems/maven.md#credentials). |

Every ecosystem words a failed lookup the same way: the host, then the
reason. The row's `lookup failed` line in the TUI, and `metadataError` in
`list --format json`, read:

| Message | Meaning |
| --- | --- |
| `HOST: 401 Unauthorized (credentials missing)` | The source wants credentials, and Guget found none for it. |
| `HOST: 401 Unauthorized (credentials refused)` | Guget sent credentials, and the source refused them. Check that they are current. |
| `HOST: 403 Forbidden (credentials refused)` | The credentials, or their account, may not read this package. |
| `HOST: unreadable answer for NAME` | The source answered with something else, such as a login page or a captive portal. Check the URL and any proxy. |

When a source fails while another one answers, Guget uses the versions it
has, and warns that they may be incomplete:

```text
maven: metadata may be incomplete: repo.corp.example: 401 Unauthorized (credentials missing) (org.slf4j:slf4j-api)
```

`list` then exits 7. When a private registry's advisory check fails,
`list` warns `vulnerabilities not checked` with the host and reason, and
exits 7 too.

## Sources exist but search returns no results

Local and UNC sources are `restore-only`; they cannot supply search metadata.
For an HTTP(S) source, check the configured source name and any package-source
mapping patterns. A package with no eligible mapped source will not fall back
to unrelated sources. See [source mapping](sources.md#restrict-packages-to-sources).

Empty results can also mean that no matching package was found. Check the JSON
`warnings` and exit status to distinguish a successful empty search from source
failure or incomplete results.

When one source fails and others answer, the TUI search lists their results
with a last row naming the failed source, such as `✗ company failed`. The log
says why, for example `NuGet search: company did not answer`.

PyPI has no search service. For Python, Guget looks the query up as an
exact package name, so `search djang` finds nothing while `search django`
finds the package. Go search uses pkg.go.dev; a query that matches your
`GOPRIVATE`, `GONOSUMDB`, or `GONOPROXY` patterns is never sent there, and
is looked up as an exact module path through your proxies instead. In a
workspace with projects in several ecosystems, `guget search` searches one of
them, which `--ecosystem` chooses; in the TUI, `/` searches the selected
project's ecosystem.

## Adding or removing another ecosystem's package is refused

`add` and `remove` exit 4, and the TUI shows the reason, when:

- The version is not published in the registries the manifest uses. Check
  the versions with `guget show PACKAGE --versions`, or press `v` in the TUI.
- The package is already declared in that section. Use `update` to change
  its version, or `--kind` to add it to another section.
- The declaration is inherited or vendored, such as a Cargo dependency with
  `workspace = true` in a member, or a client library copied into
  `wwwroot/lib`. Remove it from the workspace root's manifest, or delete the
  files.
- The package is declared in more than one ecosystem, such as a NuGet
  package and an npm package with the same name. Pass `--ecosystem`.

An add, update, or remove changes the manifest and the lockfile. It runs
no package manager, so nothing is installed. A lockfile Guget cannot write
as its tool would stays behind, and the status line or a warning says why.
To install and update such a lockfile, press `r` in the TUI, run `guget
restore`, or pass `--restore`. An update inside the declared range in such
a lockfile waits for that restore: in the TUI, `r` makes it; on the command
line, run the update again with `--restore`. See
[lockfiles follow a restore](tui.md#lockfiles-follow-a-restore).

## JSON listing is partial or has no restored version

Exit code 7 indicates a useful partial read result. Inspect `warnings` in full
JSON output:

```bash
guget list --project ./src --format json
```

A project that has not been restored, or whose restore is out of date, gets a
warning that quotes `dotnet` and names the `guget restore` command for that
project. Confirm that the SDK required by the project is installed. Restore the
selected project and inspect again:

```bash
guget restore --project ./src --file App/App.csproj
guget list --project ./src --format json
```

A restore for other target frameworks than the project has now, such as
`net8.0` after the project moved to `net9.0`, is out of date too. Restore the
project again.

Other warnings that make a listing partial:

- `cannot read FILE: REASON`: a manifest Guget could not read is left out. Fix
  the file.
- `framework unknown: $(Name) is not set`: Guget cannot tell which versions
  the project can use. Define the property, or set `TargetFramework` in a file
  Guget reads.
- `package-lock.json is out of date: REASON` (or another lockfile), with
  `Restore it with` when `guget restore` can restore the project: the lockfile
  no longer fits the manifest and Guget could not resolve the difference, often
  because the registry did not answer. The graph shown is the old one. Run the
  command the warning names, or the project's own tool when it names none.
- `the graph is incomplete: PACKAGE: REASON`: a package could not be looked
  up, or no version of it fits every requirement on it.

These warnings do not make a listing partial, and the command exits 0:

- `guget estimated this graph from ...`: the project has no lockfile, or is
  not restored, so Guget [resolved its
  graph](cli.md#where-a-package-graph-comes-from).
- `no lockfile has PACKAGE; vulnerabilities are those of the newest version
  the project allows`: restore the project to check what it installs. The
  warning names the `guget restore` command when there is one. A POM, or a
  Python project that uses no lockfile tool, has none.

A missing restored version remains unknown. Do not treat the requested version
expression as proof of the version resolved by restore. JSONL and text formats
do not include the full JSON warnings document.

## Restore failed after an edit

Inspect the package before repeating an add, update, or remove:

```bash
guget show Newtonsoft.Json --project ./src --format json
```

A restore failure does not undo a successful reference change. The `ERROR`
column and the JSON `error` field quote the tool's own error line, such as
`NU1101: Unable to find package Nope`. The tool's full output is above it on
stderr, and in the TUI log (`l`). Correct the source,
SDK, compatibility, or lock-file problem, then rerun restore. For a shared CPM
change, restore every affected project. An edit with `--restore` already
includes the projects that read the changed file and the projects that
reference them.

A project with a `packages.lock.json` in locked mode (`RestoreLockedMode`)
fails with NU1004 when its dependencies no longer match the lockfile. After a
Guget edit with `--restore`, Guget regenerates such lockfiles with
`dotnet restore --force-evaluate`. `guget restore` on its own never adds that
option. If a lockfile is out of date after an edit made outside Guget, run
`dotnet restore --force-evaluate` for that project, then commit the
regenerated lockfile. See
[restore after an edit](project-support.md#restore-after-an-edit).

For a write or rollback error, inspect the reported files and your version-control
diff before taking further action.

## A restore or lockfile update seems stuck

The footer names the command that runs, how long it has run, and, after 30
seconds, its time limit. When the command has written nothing for 30 seconds
the footer says so, and names any package source that did not answer Guget's
own lookups for the project, such as `registry.npmjs.org has not answered
guget either`: the command most likely waits for the same source, so check
the network, proxy, or registry configuration. Press `l` to see what Guget
started, and set `verbosity` to `debug` to see each line of the tool's output
as it arrives. A .NET project with a JavaScript front end, such
as an ASP.NET Core and React template, runs `npm install` inside `dotnet
restore`, which can take minutes with no output. Real-time virus scanning on a
locked-down Windows machine slows every tool down.

Press `Esc` to stop the commands. A command stops on its own after the
`tool-timeout` [setting](settings.md#keys), 10 minutes unless set, and the log
shows its last output. Raise the setting when a slow machine needs longer:

```bash
guget config set tool-timeout 30m
```

## A command stops with exit code 124

A time limit expired, and Guget printed `guget: timed out after` and the
duration. `search` stops after 30 seconds by default. `list` with
`--outdated`, `--vulnerable`, `--deprecated`, or `--metadata`, and `update`
or `add` without `--version`, stop fetching package metadata after 30 seconds. Pass a longer
`--timeout`, such as `--timeout 2m`, for a slow source. `--timeout` bounds the
whole command, including workspace scanning.

Exit code 124 differs from 130, which means the command was interrupted. After
either code, check the project files before retrying a mutation.

## A version says today or has no date

Version age uses the metadata source's publication timestamp. A mirror can report
when it received the package. When public metadata is available, an age labeled
`nuget.org:` identifies that source's publication date separately. Missing, sentinel,
or future timestamps produce no age. Compare the package's publishing page if
you need to confirm its release history.

## Mouse input interferes with text selection

Use your terminal's mouse-bypass modifier, often Shift, or start Guget with
mouse input disabled:

```bash
guget --project ./src --no-mouse
```

## An interrupted Guget update left files behind

On Windows, a previous executable can remain as `guget.exe.old`. A later update
normally removes it. If `guget.exe` is missing after interruption, restore
`guget.exe.old` to `guget.exe` before retrying.

If a `guget.exe.update-lock` directory remains beside the executable on Windows,
confirm that no self-update is running before removing it. On Linux or macOS,
the corresponding directory is `guget.update-lock`. The installation directory
must be writable. See [updating Guget](installation.md#update-guget).

## Capture diagnostics

Start the TUI with a log file:

```bash
guget --project ./src -v debug --log-file guget.log
```

Press `l` to view logs in the TUI, and `l` again to read them full screen. The
panel and the file keep the session's history at `info` level whatever `-v`
says; `-v debug` adds each line of a command's output and the steps of each
workspace scan. The panel retains recent entries; use the file for a longer
session. A command still running when you quit is written to the file as
running. Review logs for sensitive information before sharing them.
Include your Guget version, operating system, .NET SDK version, command, and the
error message when reporting a problem.
