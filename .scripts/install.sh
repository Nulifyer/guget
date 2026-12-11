#!/usr/bin/env bash
# Installs the latest stable guget release.
#
#   curl -fsSL https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.sh | bash
#   curl -fsSL .../install.sh | bash -s -- --prerelease
#
# --prerelease (or GUGET_PRERELEASE=1) installs the highest release version,
# pre-releases included. When the guget it replaces is a pre-release, the
# installer follows pre-releases without being asked, until a stable release
# is the highest; --stable (or GUGET_PRERELEASE=0) installs the latest stable
# release instead. GUGET_INSTALL picks the installation directory.
#
# The guget agent skill (skills/guget in the repository, at the installed
# release's tag) is updated wherever a copy already exists in
# ~/.agents/skills or ~/.claude/skills. When ~/.agents exists without one, the
# installer asks before adding it. --skill adds it without asking; --no-skill
# (or GUGET_SKILL=0) leaves skills alone.
set -e

REPO="nulifyer/guget"
INSTALL_DIR="${GUGET_INSTALL:-}"
PRERELEASE="${GUGET_PRERELEASE:-}"
SKILL="${GUGET_SKILL:-}"

for arg in "$@"; do
  case "$arg" in
    --prerelease) PRERELEASE=1 ;;
    --stable) PRERELEASE=0 ;;
    --skill) SKILL=1 ;;
    --no-skill) SKILL=0 ;;
    -h|--help)
      echo "Usage: install.sh [--prerelease | --stable] [--skill | --no-skill]"
      echo "  --prerelease  install the highest release, pre-releases included"
      echo "                (the default when the guget being replaced is a pre-release)"
      echo "  --stable      install the latest stable release"
      echo "  --skill       add the guget agent skill to ~/.agents/skills without asking"
      echo "  --no-skill    do not add or update the guget agent skill"
      echo "  GUGET_INSTALL picks the installation directory."
      exit 0 ;;
    *) echo "Unknown option: $arg (expected --prerelease, --stable, --skill, or --no-skill)"; exit 1 ;;
  esac
done
case "$PRERELEASE" in
  "") PRERELEASE=auto ;;
  0|false|no) PRERELEASE="" ;;
  *) PRERELEASE=1 ;;
esac
case "$SKILL" in
  "") SKILL=ask ;;
  0|false|no) SKILL=no ;;
  *) SKILL=yes ;;
esac

# ── OS detection ──────────────────────────────────────────────────────────────
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  linux)  OS="linux"  ;;
  darwin) OS="darwin" ;;
  *) echo "Unsupported OS: $OS"; exit 1 ;;
esac

# ── Arch detection ────────────────────────────────────────────────────────────
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)        ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH"; exit 1 ;;
esac

# ── Installation directory ────────────────────────────────────────────────────
if [ -z "$INSTALL_DIR" ]; then
  if [ -w "/usr/local/bin" ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="$HOME/.local/bin"
  fi
fi

# ── Release track ─────────────────────────────────────────────────────────────
# A pre-release guget (2.0.0-rc.1) in the installation directory stays on
# pre-releases until it reaches a stable release, as guget self-update does.
if [ "$PRERELEASE" = auto ]; then
  PRERELEASE=""
  EXISTING="$INSTALL_DIR/guget"
  if [ -x "$EXISTING" ]; then
    CURRENT=$("$EXISTING" --version 2>/dev/null | awk '{print $2}' || true)
    if printf '%s\n' "$CURRENT" | grep -Eq '^v?[0-9]+\.[0-9]+\.[0-9]+-'; then
      PRERELEASE=1
      echo "guget $CURRENT is a pre-release, so this installs the highest release, pre-releases included (--stable for the latest stable release)."
    fi
  fi
fi

# ── Fetch the release tag ─────────────────────────────────────────────────────
# releases/latest is the latest stable release. With pre-releases, the
# highest version among the newest releases wins, so a backport published
# after a pre-release does not replace it.
fetch() {
  if command -v curl &>/dev/null; then
    curl -fsSL "$1"
  elif command -v wget &>/dev/null; then
    wget -qO- "$1"
  else
    echo "Error: curl or wget is required" >&2; return 1
  fi
}

# highest_tag reads tags, one per line, and prints the highest by semantic
# version precedence. Each tag becomes a sort key: the numbers padded, a
# stable release above its pre-releases, and pre-release identifiers padded
# when numeric and placed above numbers when not.
highest_tag() {
  awk '
    /^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/ {
      tag = $0; v = tag; sub(/^v/, "", v); sub(/\+.*/, "", v)
      pre = ""; i = index(v, "-")
      if (i) { pre = substr(v, i + 1); v = substr(v, 1, i - 1) }
      split(v, n, ".")
      key = sprintf("%012d.%012d.%012d.", n[1], n[2], n[3])
      if (pre == "") key = key "1"
      else {
        key = key "0"
        m = split(pre, ids, ".")
        for (j = 1; j <= m; j++)
          key = key "." (ids[j] ~ /^[0-9]+$/ ? sprintf("0%012d", ids[j]) : "1" ids[j])
      }
      print key " " tag
    }' | LC_ALL=C sort | tail -n 1 | awk '{print $2}'
}

if [ -n "$PRERELEASE" ]; then
  RELEASES=$(fetch "https://api.github.com/repos/$REPO/releases?per_page=30") || RELEASES=""
  VERSION=$(printf '%s\n' "$RELEASES" | grep '"tag_name"' | sed 's/.*"tag_name": *"\([^"]*\)".*/\1/' | highest_tag)
else
  RELEASE=$(fetch "https://api.github.com/repos/$REPO/releases/latest") || RELEASE=""
  VERSION=$(printf '%s\n' "$RELEASE" | grep '"tag_name"' | head -n 1 | sed 's/.*"tag_name": *"\([^"]*\)".*/\1/')
fi

if [ -z "$VERSION" ]; then
  echo "Error: could not determine the release to install. GitHub's API allows 60 requests an hour without a token; try again later, or download a release from https://github.com/$REPO/releases"; exit 1
fi

TAG="$VERSION"           # e.g. "v0.1.0"  (used in the URL)
VERSION="${TAG#v}"       # e.g.  "0.1.0"  (used in the filename)

echo "Installing guget $TAG ($OS/$ARCH)..."

# ── Download and extract ──────────────────────────────────────────────────────
FILENAME="guget_${VERSION}_${OS}_${ARCH}.tar.gz"
URL="https://github.com/$REPO/releases/download/$TAG/$FILENAME"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

CHECKSUM_URL="https://github.com/$REPO/releases/download/$TAG/checksums.txt"

if command -v curl &>/dev/null; then
  curl -fsSL "$URL" -o "$TMP/$FILENAME"
  curl -fsSL "$CHECKSUM_URL" -o "$TMP/checksums.txt"
else
  wget -qO "$TMP/$FILENAME" "$URL"
  wget -qO "$TMP/checksums.txt" "$CHECKSUM_URL"
fi

# ── Verify checksum ──────────────────────────────────────────────────────────
EXPECTED=$(grep "$FILENAME" "$TMP/checksums.txt" | awk '{print $1}')
if [ -z "$EXPECTED" ]; then
  echo "Error: checksum not found for $FILENAME"; exit 1
fi

if command -v sha256sum &>/dev/null; then
  ACTUAL=$(sha256sum "$TMP/$FILENAME" | awk '{print $1}')
elif command -v shasum &>/dev/null; then
  ACTUAL=$(shasum -a 256 "$TMP/$FILENAME" | awk '{print $1}')
else
  echo "Error: sha256sum or shasum is required for checksum verification"
  exit 1
fi

if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: checksum mismatch"
  echo "  expected: $EXPECTED"
  echo "  actual:   $ACTUAL"
  exit 1
fi
echo "Checksum verified."

tar -xzf "$TMP/$FILENAME" -C "$TMP"

# ── Install binary ────────────────────────────────────────────────────────────
mkdir -p "$INSTALL_DIR"
install -m 755 "$TMP/guget" "$INSTALL_DIR/guget"

echo "Installed to $INSTALL_DIR/guget"

# The guget a new terminal runs, from PATH as it is before this script adds to
# it. Another copy earlier on PATH would shadow the one just installed.
PATH_GUGET=$(command -v guget 2>/dev/null || true)

# ── Add to PATH if needed ─────────────────────────────────────────────────────
case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;  # already in PATH, nothing to do
  *)
    # Detect shell profile
    case "${SHELL##*/}" in
      zsh)  PROFILE="$HOME/.zshrc" ;;
      fish) PROFILE="$HOME/.config/fish/config.fish" ;;
      *)    PROFILE="$HOME/.bashrc" ;;
    esac

    LINE="export PATH=\"$INSTALL_DIR:\$PATH\""
    if [ "${SHELL##*/}" = "fish" ]; then
      LINE="fish_add_path $INSTALL_DIR"
    fi

    if ! grep -qF "$INSTALL_DIR" "$PROFILE" 2>/dev/null; then
      printf '\n# Added by guget installer\n%s\n' "$LINE" >> "$PROFILE"
      echo "Added $INSTALL_DIR to PATH in $PROFILE"
    fi
    ;;
esac

# Export into the current shell session.
# When sourced (. <(curl -fsSL ...)) this takes effect immediately.
# When run as a subshell (curl ... | bash) it has no effect on the parent,
# but the profile update above ensures guget is available in new terminals.
export PATH="$INSTALL_DIR:$PATH"

# ── Agent skill ───────────────────────────────────────────────────────────────
# The skill comes from the repository at the installed tag, so it matches this
# binary. Copies that are symlinks belong to someone else (a checkout, a system
# package) and are left alone. Releases older than the skill have none.
SKILL_FILES="SKILL.md agents/openai.yaml"
SKILL_URL="https://raw.githubusercontent.com/$REPO/$TAG/skills/guget"

download_skill() {
  mkdir -p "$TMP/skill/agents"
  for f in $SKILL_FILES; do
    if command -v curl &>/dev/null; then
      curl -fsSL "$SKILL_URL/$f" -o "$TMP/skill/$f" 2>/dev/null || return 1
    else
      wget -qO "$TMP/skill/$f" "$SKILL_URL/$f" 2>/dev/null || return 1
    fi
  done
}

copy_skill() {
  mkdir -p "$1/agents"
  for f in $SKILL_FILES; do
    cp "$TMP/skill/$f" "$1/$f"
  done
}

ask_skill() {
  # The script itself may be stdin (curl | bash), so ask the terminal.
  if { exec 3</dev/tty; } 2>/dev/null; then
    printf 'Add the guget agent skill to %s? [Y/n] ' "$1" >/dev/tty
    read -r answer <&3 || answer=n
    exec 3<&-
    case "$answer" in [nN]*) return 1 ;; esac
    return 0
  fi
  echo "To add the guget agent skill to $1, run the installer again with --skill."
  return 1
}

if [ "$SKILL" != no ]; then
  SKILL_UPDATED=()
  SKILL_EXISTING=""
  for root in "$HOME/.agents/skills" "$HOME/.claude/skills"; do
    dir="$root/guget"
    if [ -f "$dir/SKILL.md" ] || [ -L "$dir" ]; then
      SKILL_EXISTING=1
      # Skip a link, and a folder reached twice (~/.claude/skills is often a
      # link to ~/.agents/skills).
      if [ ! -L "$dir" ] && ! { [ "${#SKILL_UPDATED[@]}" -gt 0 ] && [ "$dir" -ef "${SKILL_UPDATED[0]}" ]; }; then
        SKILL_UPDATED+=("$dir")
      fi
    fi
  done
  SKILL_NEW=""
  if [ -z "$SKILL_EXISTING" ]; then
    if [ "$SKILL" = yes ] || { [ -d "$HOME/.agents" ] && ask_skill "$HOME/.agents/skills/guget"; }; then
      SKILL_NEW="$HOME/.agents/skills/guget"
    fi
  fi
  if [ "${#SKILL_UPDATED[@]}" -gt 0 ] || [ -n "$SKILL_NEW" ]; then
    if download_skill; then
      for dir in "${SKILL_UPDATED[@]}"; do
        copy_skill "$dir"
        echo "Updated the guget agent skill in $dir"
      done
      if [ -n "$SKILL_NEW" ]; then
        copy_skill "$SKILL_NEW"
        echo "Added the guget agent skill to $SKILL_NEW"
      fi
    else
      echo "guget $TAG has no agent skill to install; skipped it."
    fi
  fi
fi

echo "Done! $("$INSTALL_DIR/guget" --version)"
if [ -n "$PATH_GUGET" ] && [ ! "$PATH_GUGET" -ef "$INSTALL_DIR/guget" ]; then
  echo "Warning: 'guget' on your PATH is $PATH_GUGET ($("$PATH_GUGET" --version 2>/dev/null || echo "unknown version")), not the one just installed. Remove it, or put $INSTALL_DIR before $(dirname "$PATH_GUGET") on PATH." >&2
fi
