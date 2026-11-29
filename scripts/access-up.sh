#!/usr/bin/env bash
# Start the foundation stack, then replace the stock OxiCloud process with
# the patched debug binary. The submodule stays on v0.10.1; the patch is
# applied in the working tree before this script builds or launches it.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="$ROOT/third_party/oxicloud/target/debug/oxicloud"
RUNTIME="$ROOT/.foundation"

if [[ ! -x "$BIN" ]]; then
	echo "missing $BIN"
	echo "apply patches/member-access-v0.10.1.patch inside third_party/oxicloud, then cargo build --bin oxicloud"
	exit 1
fi

bash "$ROOT/scripts/foundation-up.sh" start
bash "$ROOT/scripts/foundation-up.sh" reset-db

if [[ -f /exec-daemon/tmux.portal.conf ]]; then
	TMUX=(tmux -f /exec-daemon/tmux.portal.conf)
else
	TMUX=(tmux)
fi

"${TMUX[@]}" new-session -d -s foundation-oxicloud -c "$RUNTIME" -- \
	bash -lc "echo \$\$ > '$RUNTIME/oxicloud.pid'; exec '$BIN' --config '$RUNTIME/oxicloud.env' > '$RUNTIME/oxicloud.log' 2>&1"

for _ in $(seq 1 60); do
	code="$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8086/ready || true)"
	if [[ "$code" == "200" ]]; then
		echo "patched oxicloud ready"
		exit 0
	fi
	sleep 1
done

echo "patched oxicloud did not become ready"
if [[ -f "$RUNTIME/oxicloud.log" ]]; then
	sed -E 's#postgres://[^@[:space:]]+@#postgres://REDACTED@#g' "$RUNTIME/oxicloud.log" | tail -40
fi
exit 1
