#!/usr/bin/env bash
# Apply patches/oxicloud-lifecycle.patch onto the pinned OxiCloud tree.
# A second run does nothing when the lifecycle marker is already in the tree.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SRC="$ROOT/third_party/oxicloud"
PATCH="$ROOT/patches/oxicloud-lifecycle.patch"
EXPECTED="bf1b8081289c57c2b9f88eed7c309118efd6c2f5"
MARKER="BAIDUDISK_LIFECYCLE_PATCH"

if [[ ! -f "$PATCH" ]]; then
	printf '%s\n' "missing patch: $PATCH" >&2
	exit 1
fi
if [[ ! -d "$SRC/.git" && ! -f "$SRC/.git" ]]; then
	printf '%s\n' "OxiCloud checkout is missing at $SRC" >&2
	exit 1
fi

got="$(git -C "$SRC" rev-parse HEAD)"
if [[ "$got" != "$EXPECTED" ]]; then
	printf '%s\n' "OxiCloud commit is $got, expected $EXPECTED" >&2
	exit 1
fi

if grep -R -q -F "$MARKER" "$SRC/src" "$SRC/migrations" 2>/dev/null; then
	printf '%s\n' "lifecycle patch already applied"
	exit 0
fi

git -C "$SRC" apply --check "$PATCH"
git -C "$SRC" apply "$PATCH"
printf '%s\n' "lifecycle patch applied"
