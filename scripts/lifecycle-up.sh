#!/usr/bin/env bash
# Build the patched OxiCloud binary and start the local stack with it.
# Trash retention is 90 days unless the caller already set the variable.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SRC="$ROOT/third_party/oxicloud"

rustc_version="$(rustc --version | awk '{print $2}')"
rustc_major="${rustc_version%%.*}"
rustc_rest="${rustc_version#*.}"
rustc_minor="${rustc_rest%%.*}"
if [[ "$rustc_major" -lt 1 || ( "$rustc_major" -eq 1 && "$rustc_minor" -lt 85 ) ]]; then
	printf '%s\n' "rustc $rustc_version is older than 1.85. Run: rustup default stable" >&2
	exit 1
fi

"$ROOT/scripts/apply-lifecycle.sh"

if [[ -z "${OXICLOUD_TRASH_RETENTION_DAYS:-}" ]]; then
	export OXICLOUD_TRASH_RETENTION_DAYS=90
fi

export CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-2}"
cargo build --manifest-path "$SRC/Cargo.toml" --bin oxicloud --release

export OXICLOUD_BIN="$SRC/target/release/oxicloud"
# An unset port stays 8086. A stack that controls already moved to 18086 keeps that port.
if [[ -z "${BAIDUDISK_OXICLOUD_PORT:-}" && -f "$ROOT/.foundation/oxicloud.env" ]]; then
	existing_port="$(sed -n 's/^OXICLOUD_SERVER_PORT=//p' "$ROOT/.foundation/oxicloud.env" | head -n 1)"
	if [[ "$existing_port" =~ ^[0-9]+$ ]]; then
		export BAIDUDISK_OXICLOUD_PORT="$existing_port"
	fi
fi
exec "$ROOT/scripts/foundation-up.sh" start
