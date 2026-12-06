#!/usr/bin/env bash
# Generate the Windows resources (icon, version information, manifest) that
# `go build` embeds in guget.exe. Writes guget/rsrc_windows_{amd64,arm64}.syso,
# which are build outputs and ignored by git.
#
# Usage: .scripts/winres.sh VERSION   (for example 1.11.0 or 1.11.0-rc.1)
set -euo pipefail

version="${1:?usage: winres.sh VERSION}"
# Windows file versions are four numbers; drop any prerelease or build suffix.
numeric="${version%%[-+]*}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Explorer shows it under Properties > Details. go-winres's simple mode
# sets no company name; a signed build names its publisher in the
# signature.
copyright="Copyright (c) nulifyer. Licensed under GPL-3.0."

cd "$root/guget"
# go-winres runs on this machine, also when GOOS names the release's target
# (GOOS=windows goreleaser build --single-target).
GOOS="$(go env GOHOSTOS)" GOARCH="$(go env GOHOSTARCH)" \
  go run github.com/tc-hib/go-winres@v0.3.3 simply \
  --arch amd64,arm64 \
  --manifest cli \
  --icon "$root/vscode-guget/icon.png" \
  --product-name guget \
  --file-description "guget package manager" \
  --copyright "$copyright" \
  --product-version "$version" \
  --file-version "$numeric.0" \
  --original-filename guget.exe \
  --out rsrc
