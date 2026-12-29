#!/usr/bin/env bash
# Rebuilds the workspaces and runs every scenario on both guget binaries.
#   run.sh OLD_BINARY NEW_BINARY OUT_DIR [SCENARIO_PREFIX ...]
# OUT_DIR must be new or empty, and outside the repository. dotnet and both
# binaries run only in containers of the cached SDK image. The host needs
# podman and python3. Binaries must be static (CGO_ENABLED=0).
set -euo pipefail
[ $# -ge 3 ] || { sed -n '2,6p' "$0"; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
old=$(realpath "$1"); new=$(realpath "$2"); out=$(realpath -m "$3"); shift 3
repo=$(git -C "$here" rev-parse --show-toplevel)
case "$out/" in "$repo"/*) echo "OUT_DIR must be outside $repo" >&2; exit 1;; esac
[ -z "$(ls -A "$out" 2>/dev/null)" ] || { echo "$out is not empty" >&2; exit 1; }
image=mcr.microsoft.com/dotnet/sdk:10.0
podman image exists "$image" || { echo "$image is not cached" >&2; exit 1; }
mkdir -p "$out/bin/old" "$out/bin/new" "$out/w"
install -m755 "$old" "$out/bin/old/guget"
install -m755 "$new" "$out/bin/new/guget"
cp "$here/feed.pl" "$out/bin/feed.pl"
PYTHONDONTWRITEBYTECODE=1 python3 "$here/feed.py" "$out/w/feeds"
name=guget-cmp-$$
trap 'podman rm -f -t 1 "$name-net" "$name-off" >/dev/null 2>&1 || true' EXIT
start() { # start NAME [podman flags]: "net" reaches nuget.org, "off" only its own loopback feed
  local n=$1; shift
  podman run -d --rm --pull=never --name "$name-$n" --userns=keep-id "$@" \
    -v "$out/w:/w:z" -v "$out/bin:/b:ro,z" \
    -e HOME=/tmp/h -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
    -e MSBUILDDISABLENODEREUSE=1 -e NUGET_PACKAGES=/w/packages \
    "$image" sh -c 'mkdir -p /tmp/h; perl /b/feed.pl /w/feeds 8099 & exec sleep infinity' >/dev/null
}
start net; start off --network=none
start_s=$SECONDS
PYTHONDONTWRITEBYTECODE=1 python3 "$here/compare.py" "$out" "$name" "$@"
echo "took $((SECONDS - start_s)) s; results in $out/results.json and $out/tables.md"
