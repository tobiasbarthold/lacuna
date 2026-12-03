#!/bin/bash
# Starts the daily snapshot workflow unless data-latest already has a snapshot built today (UTC).
# Fallback for when GitHub does not fire the workflow's `schedule` events (seen for this repository since
# 2026-12-03). Needs an authenticated `gh` (repo scope). Run it from launchd/cron on any machine that is on daily;
# see docs/snapshot.md for a launchd example.
set -euo pipefail
REPO="${LACUNA_REPO:-tobiasbarthold/lacuna}"
built=$(gh release download data-latest --repo "$REPO" -p manifest.json -O - 2>/dev/null | jq -r '.built_at // empty' || true)
today=$(date -u +%Y-%m-%d)
if [[ "${built:0:10}" == "$today" ]]; then
  echo "$(date -u +%FT%TZ) snapshot $built already built today – nothing to do"
  exit 0
fi
# any run that is not completed (queued, pending, waiting, in_progress …) counts
if [[ -n "$(gh run list --repo "$REPO" --workflow snapshot.yml --limit 10 --json databaseId,status \
            -q '.[] | select(.status != "completed") | .databaseId')" ]]; then
  echo "$(date -u +%FT%TZ) a snapshot run is already queued or running – nothing to do"
  exit 0
fi
gh workflow run snapshot.yml --repo "$REPO"
echo "$(date -u +%FT%TZ) started snapshot.yml (last snapshot: ${built:-none})"
