# Settings

Save your TUI preferences in a settings file so you do not have to pass the
same flags every time. You can also set them with environment variables, and a
command-line flag still overrides both for one run.

## Where the file lives

Guget reads the first location that applies:

1. The path in `GUGET_CONFIG`.
2. On Windows, `%APPDATA%\guget\config.toml`.
3. On Linux, macOS, and other Unix systems, `$XDG_CONFIG_HOME/guget/config.toml`
   when `XDG_CONFIG_HOME` is an absolute path, otherwise
   `~/.config/guget/config.toml`.

Print the location Guget uses:

```bash
guget config path
```

The file is optional. `guget config set` creates it with owner-only
permissions, along with its directory.

## File format

Each line sets one key. Quote text values and write `true` or `false` without
quotes. Lines starting with `#` and text after a value's `#` are comments.

```toml
# ~/.config/guget/config.toml
theme = "catppuccin-mocha"
sort = "available:desc"   # newest updates first
mouse = false
update-check = false
```

The file is valid TOML. Text values use TOML string syntax, so write `\"` for a
quote and `\\` for a backslash inside double quotes. Single-quoted strings take
their text literally. Guget does not support tables such as `[tui]`. It ignores
a table and every key after it.

A mistake in the file never stops Guget from starting. An unknown key, a value
that is not allowed, a repeated key, or a file that cannot be read produces a
warning in the TUI log panel and in `guget config show`, and Guget uses the
next source instead. When a key appears twice, the later line wins.

## Keys

| Key | Default | Values | Flag |
| --- | --- | --- | --- |
| `theme` | `"auto"` | `auto`, `auto-light`, `auto-dark`, `dracula`, `catppuccin-mocha`, `catppuccin-macchiato`, `catppuccin-frappe`, `catppuccin-latte`, `nord`, `tokyo-night`, `everforest`, `gruvbox`, `karchy` | `--theme` |
| `sort` | `"status:asc"` | `status`, `name`, `source`, `requested`, or `available`, optionally followed by `:asc` or `:desc`. `current` is accepted as an older name for `requested` | `--sort-by` |
| `mouse` | `true` | `true` or `false` | `--no-mouse` sets `false` |
| `update-check` | `true` | `true` or `false` | `--no-update-check` sets `false` |
| `verbosity` | `"warn"` | `none`, `error`, `warn`, `info`, `debug`, `trace` | `--verbose` |
| `color` | `true` | `true` or `false` | `--no-color` sets `false` |
| `update-target` | `"compatible-stable"` | `compatible-stable`, `compatible` (alias `prerelease`), `stable` (alias `latest`) | `--update-target` on `list`, `add`, and `update` |
| `ecosystems` | `"all"` | `all`, or a list of `nuget`, `npm`, `libman`, `go`, `cargo`, `pypi`, and `maven` separated by commas | |
| `tool-timeout` | `"10m"` | A duration of at least `1s`, such as `90s`, `10m`, or `1h30m`, or `0` for no limit | |

`theme`, `sort`, `mouse`, `update-check`, `verbosity`, and `color` apply to the
TUI. The CLI commands such as `list` and `update` ignore them, except that
command help uses `theme` and `color` on a terminal, and with `color` set to
`false` the tools a restore runs are asked for plain output too. `update-target`
and `ecosystems` apply to both; see [update target](#update-target) and
[ecosystems](#ecosystems).

`verbosity` adds `debug` and `trace` entries to the TUI's log panel and to
`--log-file`. Both always keep the `info`, `warn` and `error` entries, whatever
the setting, because they are the history of what you did and what Guget ran;
see [logs](tui.md#logs). Before the TUI starts, Guget prints only warnings and
errors to the terminal, or less when the setting asks for less, so nothing else
is left there after you quit.

`tool-timeout` limits each command Guget runs for you: `dotnet restore`, the
package managers that restore projects or update lockfiles, such as
`npm install` or `uv sync`, and `libman restore`, in the TUI and the CLI.
A command that passes the limit is
stopped together with the processes it started (on Linux and macOS, those
still in its process group), and the restore or update
reports that it timed out. Raise it when restores on a slow machine, such as
one with real-time virus scanning, need longer.

## Update target

`update-target` decides which version Guget offers as a package's update, in
every ecosystem: the TUI's Available column, status marker, `u` and `U` keys,
and version-picker default, and the CLI's `updateTarget` field,
`list --outdated`, and the version `update` and `add` write without
`--version`.

| Value | Alias | Meaning |
| --- | --- | --- |
| `compatible-stable` | | The newest stable version the project can use. The default. |
| `compatible` | `prerelease` | The newest version the project can use, prereleases included. |
| `stable` | `latest` | The newest stable version, whether or not the project can use it. |

An alias works wherever the value does, in any case. Guget shows and saves the
value, and leaves an alias you wrote in the settings file as it is.
`--latest` on `add` and `update` is not the alias `latest`: it
[writes the update target](cli.md#let-guget-choose-the-version), whichever
value is set.

For .NET, a project can use a version that every target framework of the
affected projects can use and that
[did not drop its .NET build](#versions-without-a-build-for-your-net). `stable`
is what `dotnet package update` writes.

A reference on a prerelease is one whose requested version, or the lower bound
of its range, is a prerelease. A floating range such as `1.0.0-*` or `*-*`
counts too. Under `compatible-stable` and `stable`, such a reference is offered
newer prereleases until a stable version newer than it is listed, and from
then on the newest stable. Under `compatible`, it is offered the newest
version, prereleases included. No value offers a version older than the one in
use.

For example, with `10.6.0`, `10.7.0`, `11.0.0-preview.6`, and
`11.0.0-preview.7` on the source:

| Requested | `compatible-stable` | `compatible` | `stable` |
| --- | --- | --- | --- |
| `11.0.0-preview.6` | `11.0.0-preview.7` | `11.0.0-preview.7` | `11.0.0-preview.7` |
| `10.6.0` | `10.7.0` | `11.0.0-preview.7` | `10.7.0` |

Once `11.0.0` and `12.0.0-preview.1` are listed too, `11.0.0-preview.6` is
offered `11.0.0` under `compatible-stable` and `stable`, and
`12.0.0-preview.1` under `compatible`. `dotnet package update` would offer
`12.0.0-preview.1`, because it counts every prerelease for a reference on a
prerelease.

A version counts as compatible when restore can use it for each framework,
directly or through AssetTargetFallback, which restores with warning NU1701.
Guget judges this from the frameworks the source lists for each version; restore
remains the final check. Target frameworks Guget cannot evaluate, such as
`$(MyFrameworks)`, are skipped. "Affected projects" are all the projects whose
version one edit changes, for example every project using a shared
`Directory.Packages.props` entry.

Every value uses only listed versions. For each project, Guget merges the
versions from every source that the project's NuGet configuration and package
source mapping allow. See
[package sources](sources.md#how-guget-finds-configuration). An update never
lowers a version: when nothing newer qualifies, the package is up to date. Under `compatible-stable` and
`compatible`, a newer version that some framework cannot use is not an update.

#### Versions without a build for your .NET

Some packages stop building for a .NET version while restore still accepts
them, because they also have a .NET Standard build. Microsoft.Data.SqlClient
8.0.0 has builds for .NET 10 and .NET Standard 2.0, and 7.1.2 was the last
stable version with one for .NET 8. Restore gives a `net8.0` project the .NET
Standard build of 8.0.0, which the package may not support or test there.

Under `compatible-stable` and `compatible`, Guget passes over such a version.
A version counts as one when, for a .NET or .NET Core target framework:

- it has no .NET build the framework can use, but has one for a newer .NET, and
- the last stable version before that change did have one.

| Target frameworks | Microsoft.Data.SqlClient offered |
| --- | --- |
| `net10.0;net48` | 8.0.0 |
| `net8.0` | 7.1.2 |
| `net8.0;net10.0` | 7.1.2 |
| `net6.0` | 5.2.3 |

A package that never had a build for your .NET is not held back: its .NET
Standard build is the one it has always given you.

The version picker, `update --version`, and the `stable` target still take the
version, and restore accepts it. A project already on such a version is not
moved back, and it keeps getting updates: from Microsoft.Extensions.Logging
11.0.0, a `net8.0` project is offered 11.0.1. Those updates stop at a version
that also lacks a build for a framework the installed one has. A `net6.0` and a
`net8.0` project that share Microsoft.Extensions.Logging.Abstractions 9.0.0,
which has no `net6.0` build, are offered 10.0.16, not 11.0.1, which has no
`net8.0` build. Advice on fixing a vulnerability can name such a version too.

When a package stays back this way, the packages that need its newer version
stay back with it, since restore would otherwise fail with NU1605. On `net8.0`,
Microsoft.Extensions.Http.Polly stops at 10.0.16 because 11.0.1 needs
Microsoft.Extensions.Http 11.0.1, which Guget keeps at 10.0.16.

This need can be several packages deep. The CLI reads those packages' metadata
for `list --metadata`, `list --outdated`, an update and an add, dry runs
included. The TUI reads it [in the background](tui.md#update-a-package) once
the packages have loaded. Until then its Available column can show a newer
version than the one `u` writes. The update then names the package that held it
back.

Guget checks only the frameworks of the projects that reference the package:

- A `netstandard2.0` library is offered the newest version, even when a
  `net8.0` project uses the library.
- Packages that come in only through other packages are not checked.


Set it for good, or for one command:

```bash
guget config set update-target compatible
guget list --project ./src --outdated --update-target stable
```

### Other ecosystems

For npm, Go, Cargo, Python, Maven/Gradle, and LibMan packages, each
ecosystem's own check of what the project can run plays the part of
framework compatibility. The declared range does not limit the update: an
update past it rewrites the range in its own style, so `^4.18.0` becomes
`^5.3.0`. Under `compatible-stable` and `compatible`, a
[pinned range](cli.md#pinned-ranges), such as `~1.2.3` or `~=1.4`, is the
exception: the update stays inside it.

Under `compatible-stable` and `compatible`:

- The ecosystem's check leaves out versions the project cannot use. Go
  checks the version's `go` line against the project's `go` line. Cargo
  checks `rust-version` under every resolver, as `cargo add` does, unless
  `resolver.incompatible-rust-versions = "allow"`, and falls back to the
  newest allowed version when none fits, as Cargo's resolver 3 does.
  Python checks `Requires-Python` against the project's oldest Python. npm checks a
  version's `engines.node` against the oldest Node.js the project's
  `engines.node` allows. Maven/Gradle checks the Java version a library
  version's Gradle Module Metadata names against the Java release the
  project builds for; a version that publishes none is not checked. See
  [the Java release](ecosystems/maven.md#the-java-release). LibMan has no
  such check.
- A Go module stays on its major version: a newer major is another module
  path, and moving to it changes imports.
- A pip constraints file (`-c`) still limits the update, because pip
  refuses any version it rules out.
- npm stops at the `latest` dist-tag. A newer version counts
  only when the range does not allow the tagged one, or the project cannot
  use it, as `npm update` chooses. Deprecated versions are passed over
  while another one fits.
- The range still decides the prerelease rule under `compatible-stable`: a
  range written at a prerelease follows newer prereleases until a newer
  stable version is published.
- Python follows pip: a requirement that no stable version satisfies takes
  prereleases.

A Python package that has published only prereleases is offered its newest
prerelease under every value, `stable` included, because pip installs it.

Each ecosystem decides which versions count as prereleases and when it offers
one; see [Other ecosystems](tui.md#update-a-package-in-another-ecosystem).

## Ecosystems

`ecosystems` chooses which package ecosystems Guget reads. The default, `all`,
reads every ecosystem Guget supports. To keep Guget to NuGet, as it was before
it read other ecosystems:

```bash
guget config set ecosystems nuget
```

List several with commas, such as `nuget,npm`. Guget then ignores the other
ecosystems' manifests: the TUI does not list their projects, and no command
reports, searches, or changes them. The VS
Code extension follows `detect`, so its commands follow the setting too.

When `nuget` is not in the list, the TUI still opens a workspace for the
ecosystems that are, and every command works on them. A command that would
work on NuGet, such as `add` to a .NET project, stops with an error that
names where the setting comes from. See
[other ecosystems](cli.md#other-ecosystems).

## Environment variables

Every key has a variable named `GUGET_` followed by the key in upper case, with
`-` replaced by `_`:

```bash
GUGET_THEME=nord GUGET_MOUSE=false guget --project ./src
```

| Key | Variable | Older variable that still works |
| --- | --- | --- |
| `theme` | `GUGET_THEME` | |
| `sort` | `GUGET_SORT` | |
| `mouse` | `GUGET_MOUSE` | |
| `update-check` | `GUGET_UPDATE_CHECK` | `GUGET_NO_UPDATE_CHECK=1` sets `false` |
| `verbosity` | `GUGET_VERBOSITY` | `LOG_LEVEL` |
| `color` | `GUGET_COLOR` | `NO_COLOR` set to any non-empty value sets `false` |
| `update-target` | `GUGET_UPDATE_TARGET` | |
| `ecosystems` | `GUGET_ECOSYSTEMS` | |
| `tool-timeout` | `GUGET_TOOL_TIMEOUT` | |

True or false variables also accept `1`, `0`, `yes`, `no`, `on`, and `off`. An
empty variable counts as unset. When both a `GUGET_` variable and its older
variable are set, the `GUGET_` variable wins.

## Precedence

From highest to lowest:

1. A command-line flag.
2. An environment variable.
3. The settings file.
4. The default.

For example, with `theme = "nord"` in the file and `GUGET_THEME=dracula` in the
environment, `guget` uses `dracula` and `guget --theme gruvbox` uses `gruvbox`.

The `--no-mouse`, `--no-update-check`, and `--no-color` flags can only turn a
feature off. To turn one back on for a single run, set its variable, such as
`GUGET_MOUSE=true`.

## Manage settings from the command line

```bash
guget config show                 # every key with its value and source
guget config get theme            # the effective value
guget config set theme nord       # validate and save
guget config unset theme          # remove the key from the file
```

`guget config show` reports the source of each value as `env`, `file`, or
`default`. It accepts the same `--format`, `--output`, and `--no-headers` as
the other CLI commands, including Go templates such as
`--format '{{.key}}={{.value}}'`; see [output formats](cli.md#choose-an-output-format).
`--output` refuses to replace the settings file itself. Problems with the file
print to standard error in every format, and JSON also lists them in a
`warnings` array.

```json
{
  "schemaVersion": 1,
  "command": "config",
  "status": "ok",
  "error": null,
  "path": "/home/me/.config/guget/config.toml",
  "settings": [
    {
      "key": "theme",
      "value": "nord",
      "source": "file",
      "default": "auto",
      "description": "TUI color theme (--theme)"
    }
  ],
  "warnings": []
}
```

The real output lists every key; this example shows one. For `mouse`,
`update-check`, and `color`, `value` and `default` are JSON `true` or `false`
rather than strings.

`guget config set` checks the value before it writes and exits with status 1
for an unknown key or a value that is not allowed. It exits with status 5 when
the file cannot be written. It changes only the line for that key, so your
comments and the rest of the file stay as they are. If an environment
variable overrides the key you just set, the command prints a
warning. `guget config unset` removes the key's lines and leaves the rest of
the file alone.

## VS Code extension

The extension passes `--verbose`, `--theme`, and `--sort-by` only for the
`guget.verbosity`, `guget.theme`, `guget.sortField`, and `guget.sortDirection`
settings you set in VS Code. Leave them unset to use your Guget settings file.
