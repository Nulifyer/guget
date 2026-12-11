# Install and update Guget

Guget runs on Linux, macOS, and Windows, on amd64 and arm64. Guget reads and
edits .NET project files itself; install the
[.NET SDK](https://dotnet.microsoft.com/download) to restore .NET projects,
the only thing Guget runs `dotnet` for. Guget reads the
other ecosystems' manifests and lockfiles itself. It runs their package
managers to restore projects, update lockfiles, and read a dependency
graph that no file holds, so install the tools your projects use. The TUI needs
a terminal of at least 70 columns by 12 rows.

## Install on Linux or macOS

```bash
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash
```

With wget:

```bash
wget -qO- https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash
```

The installer uses `/usr/local/bin` when writable, otherwise `~/.local/bin`.
Open a new terminal if the command is not available in your current session.

To choose the destination, create the directory and set `GUGET_INSTALL`:

```bash
mkdir -p "$HOME/.local/bin"
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | GUGET_INSTALL="$HOME/.local/bin" bash
```

## Install on Windows

Run in PowerShell:

```powershell
irm https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.ps1 | iex
```

The installer uses `%LOCALAPPDATA%\Programs\guget` and adds that directory to
your user PATH. Restart VS Code or other already-running applications if they
cannot find the new command.

To choose the destination:

```powershell
$env:GUGET_INSTALL = "$env:LOCALAPPDATA\Programs\guget"
irm https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.ps1 | iex
```

## Install a pre-release

The installers pick the latest stable release. To install the highest release,
pre-releases included, pass `--prerelease`:

```bash
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash -s -- --prerelease
```

In PowerShell, set `GUGET_PRERELEASE`:

```powershell
$env:GUGET_PRERELEASE = "1"
irm https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.ps1 | iex
```

When no pre-release is newer than the latest stable release, both install that
stable release. "Highest" means the highest version, so a fix to an older
release published after a pre-release does not replace it.

A pre-release stays on pre-releases. `guget self-update`, the TUI's release
notice, and the installers run over a pre-release installation all move to the
next pre-release without being asked, until a stable release is the highest.
From then on they follow stable releases again. To go back to the latest stable
release earlier, run the installer with `--stable` (in PowerShell,
`$env:GUGET_PRERELEASE = "0"`).

## Add the agent skill

Guget comes with an [agent skill](https://agentskills.io) that teaches coding
agents to inspect and upgrade dependencies through the Guget CLI. Codex, GitHub
Copilot, and OpenCode read skills from `~/.agents/skills`; Claude Code reads
them from `~/.claude/skills`.

The installers take the skill from the repository at the release they install,
so it matches that release:

- A copy in `~/.agents/skills/guget` or `~/.claude/skills/guget` is updated
  without asking.
- When `~/.agents` exists and neither folder has a copy, the installer asks
  before adding one to `~/.agents/skills/guget`. Without a terminal to ask in,
  it prints how to add it instead.
- A copy that is a symbolic link or junction is left alone, for example one
  that points into a Guget checkout.
- A release from before the skill existed leaves any copy as it is.

To add the skill without being asked, or to leave skills alone:

```bash
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash -s -- --skill
curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash -s -- --no-skill
```

In PowerShell, set `GUGET_SKILL` to `1` or `0` before running the installer.
`GUGET_SKILL` works with `install.sh` too.

To use the skill with Claude Code as well, link `~/.claude/skills/guget` to
`~/.agents/skills/guget`. The link is left alone, and the copy it points to is
kept up to date.

## Install manually

Download the archive for your operating system and architecture from
[GitHub Releases](https://github.com/nulifyer/guget/releases). Extract `guget`
or `guget.exe` into a directory on PATH. Release installers verify the archive
against the published SHA-256 checksums.

Check the installed command:

```bash
guget version
dotnet --version
```

Then open your workspace:

```bash
guget --project ./src
```

## Install from source

Install Go 1.26 or newer, then clone the repository:

```bash
git clone https://github.com/nulifyer/guget
cd guget
```

On Linux or macOS:

```bash
./.scripts/build-install.sh
```

On Windows PowerShell:

```powershell
.\.scripts\build-install.ps1
```

These scripts build and install the checkout. `GUGET_INSTALL` also selects their
destination. They also update existing copies of the
[agent skill](#add-the-agent-skill) from the checkout, but never add one. Contributor checks are in [CONTRIBUTING.md](../CONTRIBUTING.md).

## Update Guget

Check for a newer release:

```bash
guget self-update --check
```

A stable release checks for newer stable releases, and a pre-release for
newer pre-releases too (see [Install a pre-release](#install-a-pre-release)).
Add `--prerelease` to move a stable release to the next pre-release.

Quit running TUI sessions, then install the update:

```bash
guget self-update
guget version
```

`self-update` also updates existing copies of the
[agent skill](#add-the-agent-skill) to the new release. It never adds one, and
if that update fails, the new executable stays installed and Guget prints a
warning.

The installation directory must be writable. Development builds must install a
release first. If a package manager owns your installation, update through that
manager instead. `guget update PACKAGE` updates a NuGet reference, while
`guget self-update` updates the Guget executable.

The TUI shows a release notice when an update is available. Press `Ctrl+X` to
dismiss that release's notice. Automatic checks are cached for 24 hours; an
explicit `self-update --check` checks directly.

To turn off automatic TUI update checks:

```bash
guget --project ./src --no-update-check
```

To turn them off for every run, use `guget config set update-check false` or
set `GUGET_NO_UPDATE_CHECK=1` in the environment. See [settings](settings.md).

For PATH problems or interrupted updates, see [troubleshooting](troubleshooting.md).
