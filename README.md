<div align="center">

# guget

<img src="vscode-guget/icon.svg" alt="guget logo" width="128" height="128">

**Manage NuGet packages across your .NET projects, right from the terminal.**

[![CI](https://github.com/nulifyer/guget/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/nulifyer/guget/actions/workflows/ci.yml)
[![CLI release](https://img.shields.io/github/v/release/nulifyer/guget?label=CLI&logo=github&cacheSeconds=300)](https://github.com/nulifyer/guget/releases/latest)
[![VS Code extension](https://vsmarketplacebadges.dev/version-short/nulifyer.guget.svg)](https://marketplace.visualstudio.com/items?itemName=nulifyer.guget)
[![Go version](https://img.shields.io/github/go-mod/go-version/nulifyer/guget?filename=guget%2Fgo.mod&logo=go&cacheSeconds=300)](https://github.com/nulifyer/guget/blob/main/guget/go.mod)
![Linux, macOS, Windows](https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-orange)

</div>

![Guget updating vulnerable packages in a .NET and React app, a Python service, and a Bun API](docs/demo.gif)

Browse your solution, compare package versions, and update dependencies without
opening each project file. Use the interactive terminal UI for day-to-day work
or the headless CLI for scripts and agents.

## Features

| | Feature | What you can do |
| :-: | --- | --- |
| 📦 | Package management | Search, add, update, and remove NuGet references. |
| 🗂️ | Multi-project view | Browse C#, F#, and VB projects together and update a package across projects. |
| ⬆️ | Version picker | Compare available versions, see framework compatibility hints, and choose a release. |
| 🛡️ | Vulnerability notices | See known vulnerabilities and deprecation notices when metadata is available. |
| 🌐 | Public and private sources | Use configured NuGet sources and Package Source Mapping. |
| 🔗 | Shared versions | Work with Central Package Management and supported imported props files. |
| 🌳 | Dependency trees | Inspect package dependencies and a project's full transitive graph. |
| 📝 | Release notes | Browse GitHub releases and NuSpec notes alongside your packages. |
| 🔄 | Restore | Run restore for a selected project or the workspace. |
| 🧭 | Other ecosystems | See npm, LibMan, Go, Cargo, Python, and Maven/Gradle dependencies beside your .NET projects, update their versions, and update their lockfiles. |
| 🖱️ | Keyboard and mouse | Navigate panels, select versions, open links, and use visible action buttons. |
| 🎨 | Themes and layout | Choose light or dark themes, resize panels, and sort package lists. |
| ⌨️ | CLI for scripts and agents | List outdated, vulnerable, or deprecated packages as JSON, preview scoped changes, and apply them without the TUI. |
| 🧩 | VS Code integration | Open Guget in an editor tab from project files, the command palette, or the status bar. |

<a id="installation"></a>

## Install

Install Guget. For .NET projects, Guget needs the [.NET SDK](https://dotnet.microsoft.com/download) only to restore: it reads and edits project files itself.

Linux and macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash
```

Windows PowerShell:

```powershell
irm https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.ps1 | iex
```

You can also [download a release](https://github.com/nulifyer/guget/releases).
See [installation and updates](docs/installation.md) for custom locations,
source builds, and upgrading Guget.

## Try it

Open a directory containing your .NET projects:

```bash
guget --project ./src
```

Select a project, press `Tab` to focus its packages, and press `v` to choose a
version. Press `?` for keyboard help. The TUI needs a terminal of at least
70 columns by 12 rows and supports both keyboard and mouse navigation.

For scripts and agents, inspect packages or preview an update without opening
the TUI:

```bash
guget list --project ./src --format json
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --dry-run --format json
```

The example assumes `src/App/App.csproj` exists. Replace the package, version,
and paths with your own.

## Guides

- [Install and update Guget](docs/installation.md): installers, pre-releases, the agent skill, source builds, and `self-update`.
- [Use the TUI](docs/tui.md): navigate, add, update, remove, restore, and browse package details.
- [Use the CLI](docs/cli.md): search, add, update, and remove packages in every ecosystem, with JSON output and scripting examples.
- [Configure package sources](docs/sources.md): public and private sources, source mapping, local sources, and other ecosystems' registries.
- Ecosystem guides: [npm, pnpm, yarn, and bun](docs/ecosystems/npm.md), [LibMan](docs/ecosystems/libman.md), [Go](docs/ecosystems/go.md), [Cargo](docs/ecosystems/cargo.md), [Python](docs/ecosystems/python.md), and [Maven/Gradle](docs/ecosystems/maven.md): what Guget reads, writes, and searches in each.
- [Save your settings](docs/settings.md): theme, sort, mouse, and other defaults in a settings file or environment variables.
- [Work with supported projects](docs/project-support.md): CPM, shared props, version expressions, and editing limits.
- [Troubleshoot problems](docs/troubleshooting.md): PATH, authentication, restore, and incomplete results.

Want to contribute? See [CONTRIBUTING.md](CONTRIBUTING.md).
