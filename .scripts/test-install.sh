#!/usr/bin/env bash
# Exercise the download installer without network access or a global install.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/guget-install-test.XXXXXX")"
trap 'rm -rf "$TEST_ROOT"' EXIT
mkdir -p "$TEST_ROOT/tools" "$TEST_ROOT/release" "$TEST_ROOT/archive"

case "$(uname -s)" in
  Linux) OS=linux ;;
  Darwin) OS=darwin ;;
  *) echo "This test requires Linux or macOS" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) echo "Unsupported test architecture" >&2; exit 1 ;;
esac

# make_release VERSION builds a release archive whose guget prints VERSION.
make_release() {
  printf '#!/bin/sh\necho "guget %s"\n' "$1" > "$TEST_ROOT/archive/guget"
  chmod +x "$TEST_ROOT/archive/guget"
  tar -czf "$TEST_ROOT/release/guget_$1_${OS}_${ARCH}.tar.gz" -C "$TEST_ROOT/archive" guget
}
write_checksums() {
  if command -v sha256sum >/dev/null; then
    (cd "$TEST_ROOT/release" && sha256sum "$ARCHIVE" "$PRE_ARCHIVE") > "$TEST_ROOT/release/checksums.txt"
  else
    (cd "$TEST_ROOT/release" && shasum -a 256 "$ARCHIVE" "$PRE_ARCHIVE") > "$TEST_ROOT/release/checksums.txt"
  fi
}
make_release 1.0.1
make_release 1.1.0-rc.1
ARCHIVE="guget_1.0.1_${OS}_${ARCH}.tar.gz"
PRE_ARCHIVE="guget_1.1.0-rc.1_${OS}_${ARCH}.tar.gz"
write_checksums

# Fake GitHub: the release API, release assets, and the skill at each tag.
cat > "$TEST_ROOT/tools/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$2" == */releases/latest ]]; then
  printf '{"tag_name": "v1.0.1"}\n'
elif [[ "$2" == */releases\?per_page=* ]]; then
  # The release list, newest first, formatted as GitHub formats it: the
  # backport 1.0.1 came out after 1.1.0-rc.1, which is still the highest.
  printf '[\n  {\n    "tag_name": "v1.0.1",\n    "prerelease": false\n  },\n  {\n    "tag_name": "v1.1.0-rc.1",\n    "prerelease": true\n  },\n  {\n    "tag_name": "v1.0.0",\n    "prerelease": false\n  }\n]\n'
elif [[ "$2" == */skills/guget/* ]]; then
  tag=${2%%/skills/guget/*}
  tag=${tag##*/}
  cp "$GUGET_TEST_SKILLS/$tag/${2#*/skills/guget/}" "$4"
else
  cp "$GUGET_TEST_RELEASE/${2##*/}" "$4"
fi
EOF
chmod +x "$TEST_ROOT/tools/curl"

# The stable tag has a skill; the pre-release tag predates it.
mkdir -p "$TEST_ROOT/skills/v1.0.1/agents"
echo 'skill for v1.0.1' > "$TEST_ROOT/skills/v1.0.1/SKILL.md"
echo 'interface: {}' > "$TEST_ROOT/skills/v1.0.1/agents/openai.yaml"

# Every run gets its own HOME, so the test never touches real skills.
# The destination intentionally does not exist and contains a space.
INSTALL_PATH="$TEST_ROOT/new install/bin"
TEST_HOME="$TEST_ROOT/home"
mkdir -p "$TEST_HOME"
run_installer() {
  env HOME="$TEST_HOME" GUGET_TEST_RELEASE="$TEST_ROOT/release" GUGET_TEST_SKILLS="$TEST_ROOT/skills" \
    GUGET_INSTALL="$INSTALL_PATH" PATH="$INSTALL_PATH:$TEST_ROOT/tools:$PATH" "$@"
}
fail() { echo "$*" >&2; exit 1; }

# Without ~/.agents the installer neither asks nor adds a skill.
run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/plain.log"
test -x "$INSTALL_PATH/guget"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.0.1'
test ! -e "$TEST_HOME/.agents" || fail "Installer created ~/.agents unasked"
if grep -q 'agent skill' "$TEST_ROOT/plain.log"; then fail "Installer mentioned the skill without ~/.agents"; fi

# A checksum failure must preserve an already installed executable.
printf 'invalid  %s\n' "$ARCHIVE" > "$TEST_ROOT/release/checksums.txt"
if run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/rejected.log" 2>&1; then
  fail "Installer accepted an invalid checksum"
fi
grep -q 'checksum mismatch' "$TEST_ROOT/rejected.log"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.0.1'
write_checksums

# --prerelease and GUGET_PRERELEASE=1 install the highest release, not the
# newest created. A pre-release install then stays on pre-releases;
# --stable and GUGET_PRERELEASE=0 go back to the latest stable release.
run_installer bash "$REPO_ROOT/.scripts/install.sh" --prerelease
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.1.0-rc.1'
run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/track.log"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.1.0-rc.1' || fail "A pre-release install left pre-releases"
grep -q 'guget 1.1.0-rc.1 is a pre-release' "$TEST_ROOT/track.log" || fail "Installer did not say it follows pre-releases"
run_installer bash "$REPO_ROOT/.scripts/install.sh" --stable
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.0.1'
run_installer env GUGET_PRERELEASE=1 bash "$REPO_ROOT/.scripts/install.sh"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.1.0-rc.1'
run_installer env GUGET_PRERELEASE=0 bash "$REPO_ROOT/.scripts/install.sh"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.0.1'

# "Done!" names the version just installed. An older guget earlier on PATH
# would shadow it, so the installer warns and names that copy.
mkdir -p "$TEST_ROOT/stale"
printf '#!/bin/sh\necho "guget stale"\n' > "$TEST_ROOT/stale/guget"
chmod +x "$TEST_ROOT/stale/guget"
env HOME="$TEST_HOME" GUGET_TEST_RELEASE="$TEST_ROOT/release" GUGET_TEST_SKILLS="$TEST_ROOT/skills" \
  GUGET_INSTALL="$INSTALL_PATH" PATH="$TEST_ROOT/stale:$INSTALL_PATH:$TEST_ROOT/tools:$PATH" \
  bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/shadow.log" 2>&1
grep -qx 'Done! guget 1.0.1' "$TEST_ROOT/shadow.log" || fail "Done! did not name the installed version"
grep -qF "Warning: 'guget' on your PATH is $TEST_ROOT/stale/guget (guget stale)" "$TEST_ROOT/shadow.log" ||
  fail "Installer did not warn about the guget that shadows it"
run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/unshadowed.log" 2>&1
if grep -q "Warning: 'guget' on your PATH" "$TEST_ROOT/unshadowed.log"; then fail "Installer warned without a shadowing guget"; fi
if run_installer bash "$REPO_ROOT/.scripts/install.sh" --pre > "$TEST_ROOT/unknown.log" 2>&1; then
  fail "Installer accepted an unknown option"
fi
grep -q 'Unknown option: --pre' "$TEST_ROOT/unknown.log"

# --skill adds the skill of the installed tag, creating ~/.agents if needed.
run_installer bash "$REPO_ROOT/.scripts/install.sh" --skill
test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'skill for v1.0.1'
test -f "$TEST_HOME/.agents/skills/guget/agents/openai.yaml"

# Existing copies are updated without asking; a symlinked copy is left alone.
echo 'old' > "$TEST_HOME/.agents/skills/guget/SKILL.md"
mkdir -p "$TEST_ROOT/dev-skill" "$TEST_HOME/.claude/skills"
echo 'dev checkout' > "$TEST_ROOT/dev-skill/SKILL.md"
ln -s "$TEST_ROOT/dev-skill" "$TEST_HOME/.claude/skills/guget"
run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/update.log"
test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'skill for v1.0.1'
test "$(cat "$TEST_ROOT/dev-skill/SKILL.md")" = 'dev checkout'
grep -q "Updated the guget agent skill in $TEST_HOME/.agents/skills/guget" "$TEST_ROOT/update.log"

# A real copy under ~/.claude/skills is updated too.
rm "$TEST_HOME/.claude/skills/guget"
mkdir -p "$TEST_HOME/.claude/skills/guget"
echo 'old' > "$TEST_HOME/.claude/skills/guget/SKILL.md"
run_installer bash "$REPO_ROOT/.scripts/install.sh" > /dev/null
test "$(cat "$TEST_HOME/.claude/skills/guget/SKILL.md")" = 'skill for v1.0.1'

# When ~/.claude/skills links to ~/.agents/skills, the folder is updated once.
rm -rf "$TEST_HOME/.claude/skills"
ln -s ../.agents/skills "$TEST_HOME/.claude/skills"
echo 'old' > "$TEST_HOME/.agents/skills/guget/SKILL.md"
run_installer bash "$REPO_ROOT/.scripts/install.sh" > "$TEST_ROOT/linked.log"
test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'skill for v1.0.1'
test "$(grep -c 'Updated the guget agent skill' "$TEST_ROOT/linked.log")" = 1 || fail "Installer updated a linked folder twice"

# --no-skill and GUGET_SKILL=0 leave skills alone.
echo 'old' > "$TEST_HOME/.agents/skills/guget/SKILL.md"
run_installer bash "$REPO_ROOT/.scripts/install.sh" --no-skill > /dev/null
run_installer env GUGET_SKILL=0 bash "$REPO_ROOT/.scripts/install.sh" > /dev/null
test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'old'

# A release without a skill keeps the existing copy and still installs.
run_installer bash "$REPO_ROOT/.scripts/install.sh" --prerelease > "$TEST_ROOT/noskill.log"
test "$("$INSTALL_PATH/guget" --version)" = 'guget 1.1.0-rc.1'
test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'old'
grep -q 'has no agent skill' "$TEST_ROOT/noskill.log"
run_installer bash "$REPO_ROOT/.scripts/install.sh" --stable --no-skill > /dev/null

# With ~/.agents but no copy and no terminal to ask, the installer only says how.
if command -v setsid >/dev/null; then
  rm -rf "$TEST_HOME/.agents/skills/guget" "$TEST_HOME/.claude"
  run_installer setsid bash "$REPO_ROOT/.scripts/install.sh" < /dev/null > "$TEST_ROOT/notty.log" 2>&1
  test ! -e "$TEST_HOME/.agents/skills/guget" || fail "Installer added the skill without asking"
  grep -q 'run the installer again with --skill' "$TEST_ROOT/notty.log"
fi

# With a terminal, the installer asks; "n" declines and "y" adds the skill.
if script --version 2>/dev/null | grep -q util-linux; then
  rm -rf "$TEST_HOME/.agents/skills/guget" "$TEST_HOME/.claude"
  printf 'n\n' | run_installer script -qec "bash '$REPO_ROOT/.scripts/install.sh'" /dev/null > "$TEST_ROOT/ask-no.log"
  grep -q 'Add the guget agent skill to' "$TEST_ROOT/ask-no.log"
  test ! -e "$TEST_HOME/.agents/skills/guget" || fail "Installer added the skill after n"
  printf 'y\n' | run_installer script -qec "bash '$REPO_ROOT/.scripts/install.sh'" /dev/null > "$TEST_ROOT/ask-yes.log"
  test "$(cat "$TEST_HOME/.agents/skills/guget/SKILL.md")" = 'skill for v1.0.1'
fi

echo 'Installer destination, checksum, pre-release, and agent skill checks passed.'
