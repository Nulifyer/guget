#!/usr/bin/env bash
# ──────────────────────────────────────────────────────────────────────────────
# require-green-ci.sh — succeed only when CI passed on main for exactly COMMIT
#   Usage: ./.scripts/require-green-ci.sh COMMIT
#
# The release workflow relies on that run instead of repeating its checks.
# Anything else fails: no run, a run still going, a failed one, a pull
# request's run, or an API that does not answer. Needs gh, and
# GITHUB_REPOSITORY (owner/name).
# ──────────────────────────────────────────────────────────────────────────────
set -euo pipefail

COMMIT="${1:-}"
if ! [[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]]; then
    echo "::error::'$COMMIT' is not a full commit hash" >&2
    exit 1
fi

QUERY="repos/${GITHUB_REPOSITORY:?}/actions/workflows/ci.yml/runs?head_sha=$COMMIT&branch=main&event=push&per_page=100"
if ! RUNS=$(gh api "$QUERY" --jq \
    '.workflow_runs | sort_by(.run_number) | .[] | [.head_sha, .status, (.conclusion // "none"), .run_attempt, .html_url] | @tsv'); then
    echo "::error::Could not read the CI runs of $COMMIT" >&2
    exit 1
fi

# The newest run decides.
IFS=$'\t' read -r SHA STATUS CONCLUSION ATTEMPT URL <<< "$(tail -n 1 <<< "$RUNS")"
if [[ -z "${SHA:-}" || "$SHA" != "$COMMIT" ]]; then
    echo "::error::CI has not run on main for $COMMIT. Push main, wait until CI passes, then rerun this job." >&2
    exit 1
fi
if [[ "$STATUS" != completed ]]; then
    echo "::error::CI is still running for $COMMIT ($URL). Rerun this job when it has passed." >&2
    exit 1
fi
if [[ "$CONCLUSION" != success ]]; then
    echo "::error::CI ended with $CONCLUSION for $COMMIT: $URL" >&2
    exit 1
fi
if [[ "$ATTEMPT" != 1 ]]; then
    echo "::warning::CI passed for this commit only on attempt $ATTEMPT: $URL"
fi
echo "CI passed on main for $COMMIT: $URL"
