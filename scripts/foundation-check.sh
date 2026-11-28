#!/usr/bin/env bash
# Re-run the local chapter 4 checks. Item 3 stays insufficient until someone
# repeats the small-file test from another device on a deployment domain.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "${1:-}" == "--reset" ]]; then
	"$ROOT/scripts/foundation-up.sh" reset-db
	"$ROOT/scripts/foundation-up.sh" start
fi
set +e
python3 "$ROOT/scripts/foundation_check.py"
set -e
"$ROOT/scripts/foundation-up.sh" restart-oxicloud
python3 "$ROOT/scripts/foundation_check_after_restart.py"
