#!/usr/bin/env bash
# Build step 11 acceptance (docs/ui.md, "Build and acceptance"): build the
# UI and gauntlet, run the fake Season 0 (or reuse a run), and replay it in
# headless Chrome. Needs Docker, Node 20.19+ and Google Chrome.
#
# Usage: scripts/ui-acceptance.sh [DATA_DIR RUN_ID]
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$root/web"
npm ci --no-audit --no-fund
npm test
npm run build
cd "$root"
go build -o "$work/gauntlet" ./cmd/gauntlet
global="$root/config/gauntlet.example.yaml"
if [[ $# -ge 2 ]]; then
  data="$1" run="$2"
else
  data="$work/data"
  run="$("$work/gauntlet" season run seasons/season0 --config season0.fake.yaml --global "$global" --data-dir "$data" | tail -1 | cut -d: -f1)"
fi
cd "$root/web"
node e2e/replay.mjs --bin "$work/gauntlet" --data-dir "$data" --run "$run" --global "$global"
