<div align="center">

# guget

<img src="vscode-guget/icon.svg" alt="guget logo" width="128" height="128">

**Update every dependency in your repository from one terminal: .NET, JavaScript, Go, Rust, Python, and Java.**

[![CI](https://github.com/nulifyer/guget/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/nulifyer/guget/actions/workflows/ci.yml)
[![CLI release](https://img.shields.io/github/v/release/nulifyer/guget?label=CLI&logo=github&cacheSeconds=300)](https://github.com/nulifyer/guget/releases/latest)
[![VS Code extension](https://vsmarketplacebadges.dev/version-short/nulifyer.guget.svg)](https://marketplace.visualstudio.com/items?itemName=nulifyer.guget)
[![Go version](https://img.shields.io/github/go-mod/go-version/nulifyer/guget?filename=guget%2Fgo.mod&logo=go&cacheSeconds=300)](https://github.com/nulifyer/guget/blob/main/guget/go.mod)
![Linux, macOS, Windows](https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-orange)

</div>

![Guget listing a repository's NuGet, npm, Go, and Python packages, updating all of them after one question while pinned versions stay, and restoring each project with its own package manager](docs/demo.gif)

Guget reads NuGet, npm, pnpm, Yarn, Bun, LibMan, Go, Cargo, Python, and
Maven/Gradle projects and shows their packages in one list, with known
vulnerabilities and deprecations. Update one package or everything shown,
keep the versions you pinned on purpose, and restore each project with its own
package manager. Use the terminal UI day to day, or the CLI for scripts and
agents.

## Features

| | Feature | What you can do |
| :-: | --- | --- |
| 🧭 | Every ecosystem in one list | See the packages of NuGet, npm, pnpm, Yarn, Bun, LibMan, Go, Cargo, Python, and Maven/Gradle projects together, worst first. |
| 🗂️ | Whole-repository updates | Update a package in every project that declares it, or update everything shown after one question. |
| 🎯 | Versions your projects can use | Each update stops at the newest version the project's target frameworks, `engines.node`, `rust-version`, `requires-python`, go line, or Java release allow. |
| 📌 | Pins stay pinned | A pinned version, such as NuGet's `[6.5.0]` or npm's `~5.3.3`, stays where it is; moving past one asks first. |
| 🛡️ | Vulnerability notices | See known vulnerabilities and deprecations for each installed version. |
| 🔄 | Restore and lockfiles | Edits write the existing lockfile as its tool would, without running it. Restore each project with its own package manager, such as `dotnet restore`, `bun install`, `uv sync`, or `go mod tidy`. |
| 📦 | Package management | Search each ecosystem's registries, and add, update, and remove packages. |
| ⬆️ | Version picker | Compare available versions, see which ones a project can use, and choose a release. |
| 🌐 | Public and private sources | Use each ecosystem's configured sources and credentials, including NuGet Package Source Mapping. |
| 🔗 | Shared versions | Update a version where it is defined: Central Package Management, imported props files, version catalogs, workspace dependencies, and properties. |
| 🌳 | Dependency trees | Inspect what an installed version declares and a project's resolved dependency graph. |
| 📝 | Release notes | Browse GitHub releases and NuGet release notes alongside your packages. |
| 🖱️ | Keyboard and mouse | Navigate panels, select versions, open links, and use visible action buttons. |
| 🎨 | Themes and layout | Choose light or dark themes, resize panels, and sort package lists. |
| ⌨️ | CLI for scripts and agents | List outdated, vulnerable, or deprecated packages as JSON, preview scoped changes, and apply them without the TUI. |
| 🧩 | VS Code integration | Open Guget in an editor tab from project files, the command palette, or the status bar. |

<a id="installation"></a>

## Install

Install Guget. It reads and edits project files itself, and needs an ecosystem's tools, such as the [.NET SDK](https://dotnet.microsoft.com/download), npm, or Go, only to restore.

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

Open your repository:

```bash
guget --project .
```

All Projects lists every package in the repository. Press `Tab` to focus the
packages, `u` to update the selected one, or `Ctrl+U` to update everything
shown. Press `?` for keyboard help. The TUI needs a terminal of at least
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
- [Upgrade from 1.12](docs/upgrading.md): what 2.0 does differently, mostly for scripts.
- [Use the TUI](docs/tui.md): navigate, add, update, remove, restore, and browse package details.
- [Use the CLI](docs/cli.md): search, add, update, and remove packages in every ecosystem, with JSON output and scripting examples.
- [Configure package sources](docs/sources.md): public and private sources, source mapping, local sources, and other ecosystems' registries.
- Ecosystem guides: [npm, pnpm, yarn, and bun](docs/ecosystems/npm.md), [LibMan](docs/ecosystems/libman.md), [Go](docs/ecosystems/go.md), [Cargo](docs/ecosystems/cargo.md), [Python](docs/ecosystems/python.md), and [Maven/Gradle](docs/ecosystems/maven.md): what Guget reads, writes, and searches in each.
- [Save your settings](docs/settings.md): theme, sort, mouse, and other defaults in a settings file or environment variables.
- [Work with supported projects](docs/project-support.md): CPM, shared props, version expressions, and editing limits.
- [Troubleshoot problems](docs/troubleshooting.md): PATH, authentication, restore, and incomplete results.

Want to contribute? See [CONTRIBUTING.md](CONTRIBUTING.md).
