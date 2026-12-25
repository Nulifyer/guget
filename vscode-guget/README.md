<div align="center">

<img src="https://raw.githubusercontent.com/nulifyer/guget/main/vscode-guget/icon.png" alt="guget logo" width="128" height="128">

# guget for VS Code

**Manage project dependencies in an interactive terminal UI inside your editor.**

[![CI](https://github.com/nulifyer/guget/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/nulifyer/guget/actions/workflows/ci.yml)
[![Visual Studio Marketplace](https://vsmarketplacebadges.dev/version-short/nulifyer.guget.svg)](https://marketplace.visualstudio.com/items?itemName=nulifyer.guget)
[![Installs](https://vsmarketplacebadges.dev/installs-short/nulifyer.guget.svg)](https://marketplace.visualstudio.com/items?itemName=nulifyer.guget)

</div>

![Guget listing a repository's NuGet, npm, Go, and Python packages, updating all of them after one question while pinned versions stay, and restoring each project with its own package manager](https://raw.githubusercontent.com/nulifyer/guget/main/docs/demo.gif)

Browse packages across C#, F#, and VB projects without leaving your editor.
Guget also lists the dependencies of npm, LibMan, Go, Cargo, Python, and
Maven/Gradle projects beside the .NET ones. See
[other ecosystems](https://github.com/nulifyer/guget/blob/main/docs/tui.md#other-ecosystems)
for the files it reads.

## Features

| | Feature | What you can do |
| :-: | --- | --- |
| 🧩 | Editor integration | Launch from project files, the command palette, or the status bar. |
| 🗂️ | Multi-project view | Browse your workspace and update a package across projects. |
| 📦 | Package management | Search, add, update, and remove packages in every supported ecosystem. |
| ⬆️ | Version picker | Compare available versions and framework compatibility hints before choosing a release. |
| 🛡️ | Vulnerability notices | See known vulnerabilities and deprecation notices when metadata is available. |
| 🌐 | Public and private sources | Use each ecosystem's configured sources, including NuGet Package Source Mapping. |
| 🔗 | Shared versions | Work with Central Package Management and supported imported props files. |
| 🌳 | Dependency graph | See what a package needs, and the whole package graph of a project or the workspace. |
| 📝 | Release notes | Browse GitHub releases and NuSpec notes. |
| 🔄 | Restore | Run restore for a selected project or the workspace. |
| 🖱️ | Keyboard and mouse | Navigate panels, select versions, open links, and use action buttons. |
| 🎨 | Themes and layout | Match your terminal theme, resize panels, and sort package lists. |

## Get started

1. For .NET projects, install the [.NET SDK](https://dotnet.microsoft.com/download).
2. Install this extension from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=nulifyer.guget).
3. Open a folder with projects, such as `.csproj`, `package.json`, `go.mod`,
   `Cargo.toml`, `pyproject.toml`, or `pom.xml` files.
4. If the Guget CLI is not installed, the extension offers to install it. Choose
   **Install guget**.
5. Open the command palette and run **Guget: Manage Packages**.

Guget works in trusted folders only. In Restricted Mode, run
**Workspaces: Manage Workspace Trust** first.

Guget opens in an editor terminal tab. Give the tab at least 70 columns and
12 rows. Press `?` for help or read the [TUI guide](https://github.com/nulifyer/guget/blob/main/docs/tui.md).

## Open a project directory

Right-click a project file in Explorer, or use its editor title button, and
choose **Guget: Manage Packages**. Guget opens at the root of the project's own
kind of workspace and selects the project:

| Project | Opens at |
| --- | --- |
| .NET, LibMan | The nearest folder with a `.sln` or `.slnx` file. |
| npm, pnpm, Yarn, Bun | The nearest npm or pnpm workspace. |
| Go | The nearest folder with `go.work`. |
| Cargo | The nearest `[workspace]`. |
| Python | The nearest uv workspace. |
| Maven | The highest `pom.xml` with `<modules>`. |
| Gradle | The nearest folder with a settings file. |

The search stops at the VS Code workspace folder, which is also where a project
without such a root opens. Guget skips some folders below the one it opens, such
as git-ignored ones. A project in one of them opens in its own folder instead.
Guget 1.x always opens the project's own folder.

A `.csproj`, `.fsproj`, or `.vbproj` opened without a folder has the editor
title button too.

The status-bar **guget** item opens the workspace flow. In a multi-root
workspace, choose the folder you want to manage.

Each tab is named after its folder or project. Opening a folder or project
that already has a tab shows that tab again.

Guget reads and edits the files on disk. When a project file has unsaved
changes, the extension offers to save it before it opens Guget.

## Install and update Guget

When no Guget executable is found and the workspace has a project Guget can
manage, the extension offers to install it. It asks at most once per VS Code
session. **Not Now** stops the offer for 7 days, and **Don't Ask Again** stops
it for good. It never installs anything until you click **Install guget**. The
offer does not appear when `guget.binaryPath` is set.

You can also run **Guget: Install/Update guget** from the command palette at any
time.

- With no Guget installed, it runs the official installer from
  [docs/installation.md](https://github.com/nulifyer/guget/blob/main/docs/installation.md):
  `install.sh` through curl or wget on Linux and macOS, or `install.ps1`
  through PowerShell on Windows. The installer never uses sudo.
- With Guget installed, it runs `guget self-update` and reports the new version.

The command and its output appear in the **guget** output channel. Close open
Guget sessions before updating; the extension offers to close them.

### Automatic updates

The extension and Guget are released together with the same version. When you
start an extension that is newer than your Guget, it runs `guget self-update`
for you and says so, for example "Updated guget 1.12.0 to 2.0.0." The output is
in the **guget** output channel.

- It tries once per extension version. If the update fails, you get one message.
- It never installs an older Guget.
- It waits until your Guget sessions in VS Code are closed, in every window.
- If `guget.binaryPath` names the executable, the extension asks before it
  updates it.

Once a day, the extension also runs `guget self-update --check` and offers to
update when a newer release exists. The check sends no workspace information.

Set `guget.checkForUpdates` to `false` to turn off both. Do this when a package
manager or a CI image provides your Guget. Guget's own `update-check` setting
and `GUGET_NO_UPDATE_CHECK=1` also turn off both.

## Choose the executable

Set `guget.binaryPath` to an absolute executable file path to use a particular
installed binary. VS Code reads it from your user or remote settings only, so a
folder you open cannot choose the program. A path in workspace settings has no
effect. An invalid configured path prevents launch until you correct or
clear the setting. With an empty setting, the extension checks standard
installation locations before searching PATH:

- Windows: `%LOCALAPPDATA%\Programs\guget\guget.exe`.
- Linux and macOS: `/usr/local/bin/guget`, then `~/.local/bin/guget`.

If VS Code launches a different version from your terminal, set the absolute
binary path explicitly. Restart VS Code after changing its inherited PATH.

## Settings

| Setting | Default | Purpose |
| --- | --- | --- |
| `guget.binaryPath` | `""` | Absolute executable path, in user or remote settings only; empty uses standard locations, then PATH. |
| `guget.verbosity` | `"warn"` | Logging level: `none`, `error`, `warn`, `info`, `debug`, or `trace`. |
| `guget.theme` | `"auto"` | TUI color theme, such as `dracula`, `nord`, or `gruvbox`. |
| `guget.sortField` | `"status"` | Initial sort: `status`, `name`, `source`, `requested`, or `available`. `current` still works as an older name for `requested`. |
| `guget.sortDirection` | `"asc"` | Initial direction: `asc` or `desc`. |
| `guget.additionalArgs` | `[]` | Extra TUI arguments, such as `["--no-mouse"]`. |
| `guget.ecosystems` | `[]` | Ecosystems to manage, such as `["nuget"]` for .NET only: `nuget`, `npm`, `libman`, `go`, `cargo`, `pypi`, `maven`. Empty uses Guget's own `ecosystems` setting, which enables all. |
| `guget.checkForUpdates` | `true` | Update a Guget older than the extension, and check for a newer release once a day. |

The extension passes verbosity, theme, and sort to Guget only when you set them
in VS Code. A non-empty `guget.ecosystems` is passed as `GUGET_ECOSYSTEMS` to
every Guget process the extension starts; commands, menus, and the status bar
then appear only for the enabled ecosystems. Leave them unset to use the
[Guget settings file](https://github.com/nulifyer/guget/blob/main/docs/settings.md).

## Common actions

| Key | Action |
| --- | --- |
| `Tab` / `Shift+Tab` | Move between panels. |
| `u` / `a` | Update the package to its update target or its latest stable version. |
| `U` / `A` | The same in every project that uses the package. |
| `Ctrl+U` | Update every outdated package shown. |
| `v` | Choose a specific package version. |
| `/` | Search for a package to add. |
| `d` | Confirm removal of the selected package. |
| `r` / `R` | Restore the selected project or all projects. |
| `n` | Browse release notes. |
| `t` / `T` | Browse the package's dependencies, or open the package graph. |
| `e` / `E` | Show only the next or previous ecosystem. |
| `?` | Show keyboard help. |
| `q` | Quit, or go back from an open view. |
| `Ctrl+C` | Quit from any screen. |

See the [TUI guide](https://github.com/nulifyer/guget/blob/main/docs/tui.md) for
project scope, mouse controls, and themes.
