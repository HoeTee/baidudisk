#!/usr/bin/env bash
# Start OxiCloud on 127.0.0.1:18086, controls on 8086 and 8443, unzip on 8090, and share on 8091.
# Local passwords stay in .foundation/. Anything this script prints has those values removed.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RUNTIME="$ROOT/.foundation"
UPSTREAM_PORT="18086"
ARCHIVE_PORT="8090"
PUBLIC_PORT="8086"
SHARE_PORT="8091"

if [[ -f /exec-daemon/tmux.portal.conf ]]; then
	TMUX=(tmux -f /exec-daemon/tmux.portal.conf)
else
	TMUX=(tmux)
fi

log() { printf '%s\n' "$*"; }

redact() {
	python3 -c "$(cat <<'PY'
import pathlib, re, sys
env_path = pathlib.Path(sys.argv[1])

def values():
    found = []
    if env_path.exists():
        for line in env_path.read_text().splitlines():
            if line and not line.startswith("#") and "=" in line:
                value = line.split("=", 1)[1]
                if value:
                    found.append(value)
    found.sort(key=len, reverse=True)
    return found

for line in sys.stdin:
    for value in values():
        line = line.replace(value, "REDACTED")
    line = re.sub(r"postgres://[^@\s]+@", "postgres://REDACTED@", line)
    line = re.sub(r"https?://(?!127\.0\.0\.1|localhost)\S+", "https://REDACTED", line)
    sys.stdout.write(line)
    sys.stdout.flush()
PY
)" "$RUNTIME/local.env"
}

run_redacted() {
	set +e
	"$@" 2>&1 | redact
	local status=${PIPESTATUS[0]}
	set -e
	return "$status"
}

stop_unzip() {
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" has-session -t "=foundation-unzip" 2>/dev/null && "${TMUX[@]}" kill-session -t "=foundation-unzip" || true
	fi
	if [[ -f "$RUNTIME/unzip.pid" ]]; then
		local pid
		pid="$(cat "$RUNTIME/unzip.pid")"
		if kill -0 "$pid" 2>/dev/null; then
			kill "$pid" || true
			local i
			for i in $(seq 1 20); do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.25
			done
		fi
		rm -f "$RUNTIME/unzip.pid"
	fi
}

stop_controls() {
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" has-session -t "=foundation-controls" 2>/dev/null && "${TMUX[@]}" kill-session -t "=foundation-controls" || true
	fi
	if [[ -f "$RUNTIME/controls.pid" ]]; then
		local pid
		pid="$(cat "$RUNTIME/controls.pid")"
		if kill -0 "$pid" 2>/dev/null; then
			kill "$pid" || true
			local i
			for i in $(seq 1 20); do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.25
			done
		fi
		rm -f "$RUNTIME/controls.pid"
	fi
}

wait_postgres() {
	local i
	for i in $(seq 1 60); do
		if pg_isready -h 127.0.0.1 -p 5432 >/dev/null 2>&1; then
			return 0
		fi
		sleep 1
	done
	log "PostgreSQL is not accepting connections on 127.0.0.1:5432"
	exit 1
}

ensure_cert() {
	install -d -m 700 "$RUNTIME/tls"
	if [[ -f "$RUNTIME/tls/dev.crt" && -f "$RUNTIME/tls/dev.key" ]]; then
		log "dev certificate already present"
		return 0
	fi
	openssl req -x509 -newkey rsa:2048 -sha256 -days 365 -nodes \
		-keyout "$RUNTIME/tls/dev.key" \
		-out "$RUNTIME/tls/dev.crt" \
		-subj "/CN=localhost" \
		-addext "subjectAltName=DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1
	chmod 600 "$RUNTIME/tls/dev.key"
	chmod 644 "$RUNTIME/tls/dev.crt"
	log "dev certificate written under .foundation/tls"
}

write_controls_env() {
	python3 - "$RUNTIME/local.env" "$RUNTIME/controls.env" "$RUNTIME/tls/dev.crt" "$RUNTIME/tls/dev.key" <<'PY'
import pathlib, sys
src, dest, cert, key = sys.argv[1:]
vals = {}
for line in pathlib.Path(src).read_text().splitlines():
    if line and not line.startswith("#") and "=" in line:
        name, value = line.split("=", 1)
        vals[name] = value
text = "\n".join([
    "CONTROLS_HTTP_ADDR=127.0.0.1:8086",
    "CONTROLS_HTTPS_ADDR=127.0.0.1:8443",
    f"CONTROLS_TLS_CERT={cert}",
    f"CONTROLS_TLS_KEY={key}",
    "CONTROLS_UPSTREAM=http://127.0.0.1:18086",
    "CONTROLS_ARCHIVE_UPSTREAM=http://127.0.0.1:8090",
    "CONTROLS_SHARE_UPSTREAM=http://127.0.0.1:8091",
    f"CONTROLS_DATABASE_URL=postgres://baidudisk:{vals['PGPASSWORD']}@127.0.0.1:5432/baidudisk",
    "",
])
path = pathlib.Path(dest)
path.write_text(text)
path.chmod(0o600)
PY
	log "controls env written"
}

start_controls() {
	stop_controls
	local i
	for i in $(seq 1 40); do
		if ! curl -sf -o /dev/null --max-time 1 http://127.0.0.1:8086/ready; then
			break
		fi
		sleep 0.25
	done
	if curl -sf -o /dev/null --max-time 1 http://127.0.0.1:8086/ready; then
		log "127.0.0.1:8086 is still answering /ready"
		exit 1
	fi
	local bin="$ROOT/controls/target/debug/controls"
	if [[ ! -x "$bin" ]]; then
		log "controls binary is missing"
		exit 1
	fi
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" new-session -d -s foundation-controls -c "$ROOT" -- \
			bash -lc "set -a; source '$RUNTIME/controls.env'; set +a; echo \$\$ > '$RUNTIME/controls.pid'; exec '$bin' > '$RUNTIME/controls.log' 2>&1"
	else
		bash -lc "set -a; source '$RUNTIME/controls.env'; set +a; echo \$\$ > '$RUNTIME/controls.pid'; exec '$bin'" \
			>"$RUNTIME/controls.log" 2>&1 &
	fi
	local code
	for i in $(seq 1 40); do
		code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:8086/api/config || true)"
		if [[ "$code" == "200" ]]; then
			log "controls ready on 127.0.0.1:8086 and 127.0.0.1:8443"
			return 0
		fi
		sleep 0.5
	done
	log "controls did not become ready"
	if [[ -f "$RUNTIME/controls.log" ]]; then
		tail -30 "$RUNTIME/controls.log" | redact
	fi
	exit 1
}

stop_share() {
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" has-session -t "=baidudisk-share" 2>/dev/null && "${TMUX[@]}" kill-session -t "=baidudisk-share" || true
	fi
	if [[ -f "$RUNTIME/share.pid" ]]; then
		local pid
		pid="$(cat "$RUNTIME/share.pid")"
		if kill -0 "$pid" 2>/dev/null; then
			kill "$pid" || true
			local i
			for i in $(seq 1 20); do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.25
			done
		fi
		rm -f "$RUNTIME/share.pid"
	fi
}

start_share() {
	stop_share
	local bin="$ROOT/share/target/debug/baidudisk-share"
	if [[ ! -x "$bin" ]]; then
		log "share binary is missing"
		exit 1
	fi
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" new-session -d -s baidudisk-share -c "$ROOT" -- \
			bash -lc "export BAIDUDISK_OXICLOUD_UPSTREAM=http://127.0.0.1:${UPSTREAM_PORT}; export BAIDUDISK_LISTEN=127.0.0.1:${SHARE_PORT}; export BAIDUDISK_ENV='$RUNTIME/local.env'; echo \$\$ > '$RUNTIME/share.pid'; exec '$bin' > '$RUNTIME/share.log' 2>&1"
	else
		bash -lc "export BAIDUDISK_OXICLOUD_UPSTREAM=http://127.0.0.1:${UPSTREAM_PORT}; export BAIDUDISK_LISTEN=127.0.0.1:${SHARE_PORT}; export BAIDUDISK_ENV='$RUNTIME/local.env'; echo \$\$ > '$RUNTIME/share.pid'; exec '$bin'" \
			>"$RUNTIME/share.log" 2>&1 &
	fi
	local i code
	for i in $(seq 1 40); do
		code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:${SHARE_PORT}/ready || true)"
		if [[ "$code" == "200" ]]; then
			log "share ready on 127.0.0.1:${SHARE_PORT}"
			return 0
		fi
		sleep 0.25
	done
	log "share did not become ready"
	if [[ -f "$RUNTIME/share.log" ]]; then
		tail -30 "$RUNTIME/share.log" | redact
	fi
	exit 1
}

start_unzip() {
	stop_unzip
	local bin="$ROOT/services/unzip/target/debug/baidudisk-unzip"
	if [[ ! -x "$bin" ]]; then
		log "unzip binary is missing"
		exit 1
	fi
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" new-session -d -s foundation-unzip -c "$ROOT" -- \
			bash -lc "export UNZIP_LISTEN=127.0.0.1:${ARCHIVE_PORT}; export UNZIP_FILE_UPSTREAM=http://127.0.0.1:${UPSTREAM_PORT}; export UNZIP_PROXY_UPSTREAM=http://127.0.0.1:${PUBLIC_PORT}; echo \$\$ > '$RUNTIME/unzip.pid'; exec '$bin' > '$RUNTIME/unzip.log' 2>&1"
	else
		bash -lc "export UNZIP_LISTEN=127.0.0.1:${ARCHIVE_PORT}; export UNZIP_FILE_UPSTREAM=http://127.0.0.1:${UPSTREAM_PORT}; export UNZIP_PROXY_UPSTREAM=http://127.0.0.1:${PUBLIC_PORT}; echo \$\$ > '$RUNTIME/unzip.pid'; exec '$bin'" \
			>"$RUNTIME/unzip.log" 2>&1 &
	fi
	local i code
	for i in $(seq 1 40); do
		code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:${ARCHIVE_PORT}/api/archives/health || true)"
		if [[ "$code" == "200" ]]; then
			log "unzip ready on 127.0.0.1:${ARCHIVE_PORT}"
			return 0
		fi
		sleep 0.25
	done
	log "unzip did not become ready"
	if [[ -f "$RUNTIME/unzip.log" ]]; then
		tail -30 "$RUNTIME/unzip.log" | redact
	fi
	exit 1
}

cmd="${1:-start}"
case "$cmd" in
	start)
		wait_postgres
		stop_share
		stop_controls
		run_redacted "$ROOT/scripts/foundation-up.sh" start
		run_redacted env BAIDUDISK_OXICLOUD_PORT="$UPSTREAM_PORT" "$ROOT/scripts/foundation-up.sh" restart-oxicloud
		export CARGO_BUILD_JOBS=2
		run_redacted cargo build --manifest-path "$ROOT/controls/Cargo.toml"
		run_redacted cargo build --manifest-path "$ROOT/services/unzip/Cargo.toml"
		run_redacted cargo build --manifest-path "$ROOT/share/Cargo.toml"
		ensure_cert
		write_controls_env
		start_share
		start_controls
		start_unzip
		log "browser http 127.0.0.1:${PUBLIC_PORT}"
		log "browser https 127.0.0.1:8443"
		log "unzip 127.0.0.1:${ARCHIVE_PORT}"
		log "share 127.0.0.1:${SHARE_PORT}"
		log "oxicloud 127.0.0.1:${UPSTREAM_PORT}"
		;;
	stop)
		stop_unzip
		stop_share
		stop_controls
		run_redacted env BAIDUDISK_OXICLOUD_PORT="$UPSTREAM_PORT" "$ROOT/scripts/foundation-up.sh" stop
		;;
	*)
		log "usage: $0 {start|stop}"
		exit 2
		;;
esac
