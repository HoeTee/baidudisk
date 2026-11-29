#!/usr/bin/env bash
# Bring up the patched OxiCloud binary when needed, then record lifecycle evidence.
# Re-running the script is safe. It does not print passwords or tokens.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="$ROOT/third_party/oxicloud/target/release/oxicloud"
ENV_FILE="$ROOT/.foundation/oxicloud.env"
UP_LOG="/tmp/lifecycle-up.log"

oxicloud_port() {
	if [[ "${BAIDUDISK_OXICLOUD_PORT:-}" =~ ^[0-9]+$ ]]; then
		printf '%s\n' "$BAIDUDISK_OXICLOUD_PORT"
		return
	fi
	if [[ -f "$ENV_FILE" ]]; then
		local port
		port="$(sed -n 's/^OXICLOUD_SERVER_PORT=//p' "$ENV_FILE" | head -n 1)"
		if [[ "$port" =~ ^[0-9]+$ ]]; then
			printf '%s\n' "$port"
			return
		fi
	fi
	printf '%s\n' 8086
}

keep_existing_port() {
	if [[ -z "${BAIDUDISK_OXICLOUD_PORT:-}" ]]; then
		export BAIDUDISK_OXICLOUD_PORT="$(oxicloud_port)"
	fi
}

serving_patched() {
	[[ -x "$BIN" && -f "$ROOT/.foundation/oxicloud.pid" ]] || return 1
	local pid exe
	pid="$(cat "$ROOT/.foundation/oxicloud.pid")"
	[[ -d "/proc/$pid" ]] || return 1
	exe="$(readlink -f "/proc/$pid/exe" 2>/dev/null || true)"
	[[ "$exe" == "$(readlink -f "$BIN")" ]] || return 1
	[[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$(oxicloud_port)/ready" || true)" == "200" ]]
}

retention_is_90() {
	[[ -f "$ENV_FILE" ]] || return 1
	grep -q '^OXICLOUD_TRASH_RETENTION_DAYS=90$' "$ENV_FILE"
}

sources_newer() {
	[[ -x "$BIN" ]] || return 0
	local newer
	newer="$(find "$ROOT/third_party/oxicloud/src" "$ROOT/third_party/oxicloud/migrations" "$ROOT/patches/oxicloud-lifecycle.patch" -type f -newer "$BIN" -print -quit 2>/dev/null || true)"
	[[ -n "$newer" ]]
}

export OXICLOUD_TRASH_RETENTION_DAYS="${OXICLOUD_TRASH_RETENTION_DAYS:-90}"
export OXICLOUD_BIN="$BIN"
keep_existing_port
if [[ ! -x "$BIN" ]] || sources_newer; then
	if ! "$ROOT/scripts/lifecycle-up.sh" >"$UP_LOG" 2>&1; then
		LIFECYCLE_BUILD_LOG="$UP_LOG" python3 "$ROOT/scripts/lifecycle_check.py"
		exit $?
	fi
elif ! serving_patched || ! retention_is_90; then
	if ! "$ROOT/scripts/foundation-up.sh" start >"$UP_LOG" 2>&1; then
		LIFECYCLE_BUILD_LOG="$UP_LOG" python3 "$ROOT/scripts/lifecycle_check.py"
		exit $?
	fi
fi

python3 "$ROOT/scripts/lifecycle_check.py"
