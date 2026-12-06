#!/usr/bin/env bash
# Sign a Windows build of guget with Authenticode through Azure Trusted
# Signing, before GoReleaser archives it. GoReleaser runs it after each
# build (a post hook in .goreleaser.yaml) with the binary's path and its
# GOOS. It signs only a Windows binary, and only when the release workflow
# configured signing; otherwise it does nothing, so a release without
# signing, a snapshot build, and a local build are unchanged.
#
# Usage: .scripts/sign-windows.sh BINARY GOOS
#
# Signing needs, in the environment (the release workflow sets them; see
# the comment at the top of .github/workflows/release.yml):
#   GUGET_SIGNING_ENDPOINT  the account's endpoint host, such as
#                           eus.codesigning.azure.net
#   GUGET_SIGNING_ACCOUNT   the Trusted Signing account name
#   GUGET_SIGNING_PROFILE   its certificate profile name
#   GUGET_SIGNING_JSIGN     the path of the jsign jar
# and an Azure sign-in (az) whose identity has the Trusted Signing
# Certificate Profile Signer role on the profile.
set -euo pipefail

binary="${1:?usage: sign-windows.sh BINARY GOOS}"
goos="${2:?usage: sign-windows.sh BINARY GOOS}"

if [[ "$goos" != windows ]]; then
  exit 0
fi
if [[ -z "${GUGET_SIGNING_ENDPOINT:-}" ]]; then
  echo "sign-windows: signing is not configured; $binary is not signed"
  exit 0
fi
: "${GUGET_SIGNING_ACCOUNT:?GUGET_SIGNING_ENDPOINT is set but GUGET_SIGNING_ACCOUNT is not}"
: "${GUGET_SIGNING_PROFILE:?GUGET_SIGNING_ENDPOINT is set but GUGET_SIGNING_PROFILE is not}"
: "${GUGET_SIGNING_JSIGN:?GUGET_SIGNING_ENDPOINT is set but GUGET_SIGNING_JSIGN is not}"

# A token for the signing service, valid about an hour: long enough for
# one release, and fetched per binary so a slow build cannot outlive it.
# jsign reads it from the environment (env:), so it is on no command line,
# and nothing prints it.
GUGET_SIGNING_TOKEN="$(az account get-access-token --resource https://codesigning.azure.net --query accessToken --output tsv)"
export GUGET_SIGNING_TOKEN

java -jar "$GUGET_SIGNING_JSIGN" \
  --storetype TRUSTEDSIGNING \
  --keystore "$GUGET_SIGNING_ENDPOINT" \
  --storepass env:GUGET_SIGNING_TOKEN \
  --alias "$GUGET_SIGNING_ACCOUNT/$GUGET_SIGNING_PROFILE" \
  --tsaurl http://timestamp.acs.microsoft.com \
  --tsmode RFC3161 \
  "$binary"
echo "sign-windows: signed $binary"
