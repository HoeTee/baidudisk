#!/usr/bin/env bash
# Re-run the logged-in share checks. Passwords stay in .foundation/local.env.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
exec python3 "$ROOT/scripts/share_check.py"
