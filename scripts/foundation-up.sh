#!/usr/bin/env bash
# Start the chapter 4 test stack: PostgreSQL, pinned MinIO, OxiCloud v0.10.1.
# Local passwords stay in .foundation/local.env. That directory is gitignored.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RUNTIME="$ROOT/.foundation"
OXICLOUD_TAG="v0.10.1"
OXICLOUD_COMMIT="bf1b8081289c57c2b9f88eed7c309118efd6c2f5"
OXICLOUD_TARBALL="oxicloud-0.10.1-x86_64-unknown-linux-musl.tar.gz"
OXICLOUD_SHA256="d1f53e1fb2afd00606fc3940fe82eee04886bfbf87d0d4bc820d955fc55a49cc"
MINIO_URL="https://github.com/minio/minio/releases/download/RELEASE.2025-09-07T16-13-09Z/minio.linux-amd64.RELEASE.2025-09-07T16-13-09Z"
MINIO_SHA256="7c5bd8512c6e966455b1d198209358b2d191c77a83ab377c4073281065fb855f"
MC_URL="https://github.com/minio/mc/releases/download/RELEASE.2025-08-13T08-35-41Z/mc.linux-amd64.RELEASE.2025-08-13T08-35-41Z"
MC_SHA256="01f866e9c5f9b87c2b09116fa5d7c06695b106242d829a8bb32990c00312e891"
# OxiCloud's own bind port. Alone, the default 8086 is also the browser port.
# scripts/controls-up.sh sets this to 18086. Then 8086 is controls, not OxiCloud.
OXICLOUD_PORT="${BAIDUDISK_OXICLOUD_PORT:-8086}"

if [[ -f /exec-daemon/tmux.portal.conf ]]; then
	TMUX=(tmux -f /exec-daemon/tmux.portal.conf)
else
	TMUX=(tmux)
fi

log() { printf '%s\n' "$*"; }

if [[ ! "$OXICLOUD_PORT" =~ ^[0-9]+$ ]]; then
	log "BAIDUDISK_OXICLOUD_PORT must be a port number"
	exit 1
fi

need() {
	if ! command -v "$1" >/dev/null 2>&1; then
		log "missing command: $1"
		exit 1
	fi
}

download_checked() {
	local url="$1" dest="$2" sha="$3"
	if [[ -f "$dest" ]]; then
		local got
		got="$(sha256sum "$dest" | awk '{print $1}')"
		if [[ "$got" == "$sha" ]]; then
			return 0
		fi
		rm -f "$dest"
	fi
	curl -fL --retry 3 -o "$dest.partial" "$url"
	local got
	got="$(sha256sum "$dest.partial" | awk '{print $1}')"
	if [[ "$got" != "$sha" ]]; then
		log "checksum mismatch for $dest"
		exit 1
	fi
	mv "$dest.partial" "$dest"
}

ensure_layout() {
	install -d -m 700 "$RUNTIME" "$RUNTIME/bin" "$RUNTIME/minio-data" "$RUNTIME/storage" "$RUNTIME/mc"
}

ensure_secrets() {
	python3 - "$RUNTIME/local.env" <<'PY'
import pathlib, secrets, sys
path = pathlib.Path(sys.argv[1])
vals = {}
if path.exists():
    for line in path.read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            vals[k] = v
def add(key, factory):
    if key not in vals or not vals[key]:
        vals[key] = factory()
add("PGPASSWORD", lambda: secrets.token_urlsafe(18))
add("MINIO_ACCESS_KEY", lambda: "local" + secrets.token_hex(6))
add("MINIO_SECRET_KEY", lambda: secrets.token_hex(20))
add("ADMIN_PASSWORD", lambda: secrets.token_urlsafe(12))
add("USER_A_PASSWORD", lambda: secrets.token_urlsafe(12))
add("USER_B_PASSWORD", lambda: secrets.token_urlsafe(12))
add("SHARE_READER_PASSWORD", lambda: secrets.token_urlsafe(18))
text = "".join(f"{k}={vals[k]}\n" for k in (
    "PGPASSWORD", "MINIO_ACCESS_KEY", "MINIO_SECRET_KEY",
    "ADMIN_PASSWORD", "USER_A_PASSWORD", "USER_B_PASSWORD",
    "SHARE_READER_PASSWORD",
))
path.write_text(text)
path.chmod(0o600)
print("local secrets file ready")
PY
}

load_secrets() {
	set -a
	# shellcheck disable=SC1091
	source "$RUNTIME/local.env"
	set +a
}

ensure_source() {
	if [[ ! -f "$ROOT/third_party/oxicloud/Cargo.toml" ]]; then
		rm -rf "$ROOT/third_party/oxicloud"
		git clone --depth 1 --branch "$OXICLOUD_TAG" https://github.com/AtalayaLabs/OxiCloud.git "$ROOT/third_party/oxicloud"
	fi
	local got
	got="$(git -C "$ROOT/third_party/oxicloud" rev-parse HEAD)"
	if [[ "$got" != "$OXICLOUD_COMMIT" ]]; then
		log "OxiCloud commit is $got, expected $OXICLOUD_COMMIT"
		exit 1
	fi
}

ensure_binaries() {
	download_checked \
		"https://github.com/AtalayaLabs/OxiCloud/releases/download/${OXICLOUD_TAG}/${OXICLOUD_TARBALL}" \
		"$RUNTIME/bin/$OXICLOUD_TARBALL" \
		"$OXICLOUD_SHA256"
	if [[ ! -x "$RUNTIME/bin/oxicloud" ]]; then
		tar -xzf "$RUNTIME/bin/$OXICLOUD_TARBALL" -C "$RUNTIME/bin"
		local found
		found="$(find "$RUNTIME/bin" -type f -name oxicloud -perm -111 | head -n 1)"
		if [[ -z "$found" ]]; then
			log "oxicloud binary not found in the release archive"
			exit 1
		fi
		cp "$found" "$RUNTIME/bin/oxicloud"
		chmod 755 "$RUNTIME/bin/oxicloud"
	fi
	download_checked "$MINIO_URL" "$RUNTIME/bin/minio" "$MINIO_SHA256"
	chmod 755 "$RUNTIME/bin/minio"
	download_checked "$MC_URL" "$RUNTIME/bin/mc" "$MC_SHA256"
	chmod 755 "$RUNTIME/bin/mc"
}

ensure_postgres() {
	need psql
	if command -v pg_lsclusters >/dev/null 2>&1; then
		if pg_lsclusters --no-header | awk '{print $4}' | grep -qx down; then
			local ver name
			ver="$(pg_lsclusters --no-header | awk '$4=="down"{print $1; exit}')"
			name="$(pg_lsclusters --no-header | awk '$4=="down"{print $2; exit}')"
			sudo pg_ctlcluster "$ver" "$name" start
		fi
	fi
	if ! pg_isready -h 127.0.0.1 -p 5432 >/dev/null 2>&1; then
		if command -v pg_isready >/dev/null 2>&1 && pg_isready -q; then
			:
		else
			log "PostgreSQL is not accepting connections on 127.0.0.1:5432"
			log "Ubuntu example: sudo apt-get install -y postgresql postgresql-contrib && sudo pg_ctlcluster 16 main start"
			exit 1
		fi
	fi
	python3 - "$RUNTIME/local.env" <<'PY'
import os, pathlib, subprocess, sys
vals = {}
for line in pathlib.Path(sys.argv[1]).read_text().splitlines():
    if "=" in line and not line.startswith("#"):
        k, v = line.split("=", 1)
        vals[k] = v
pw = vals["PGPASSWORD"]
sql = f"""
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'baidudisk') THEN
    CREATE ROLE baidudisk LOGIN PASSWORD '{pw.replace("'", "''")}';
  ELSE
    ALTER ROLE baidudisk WITH LOGIN PASSWORD '{pw.replace("'", "''")}';
  END IF;
END
$$;
"""
subprocess.run(["sudo", "-u", "postgres", "psql", "-v", "ON_ERROR_STOP=1", "-q"], input=sql, text=True, check=True)
exists = subprocess.run(
    ["sudo", "-u", "postgres", "psql", "-tAc", "SELECT 1 FROM pg_database WHERE datname='baidudisk'"],
    text=True, capture_output=True, check=True,
).stdout.strip()
if exists != "1":
    subprocess.run(["sudo", "-u", "postgres", "createdb", "-O", "baidudisk", "baidudisk"], check=True)
print("postgres role ready")
PY
}

reset_database() {
	"$0" stop-oxicloud || true
	sudo -u postgres dropdb --if-exists --force baidudisk
	sudo -u postgres createdb -O baidudisk baidudisk
	log "database baidudisk recreated"
}

write_oxicloud_env() {
	python3 - "$ROOT" "$RUNTIME/local.env" "$RUNTIME/oxicloud.env" "$OXICLOUD_PORT" <<'PY'
import os, pathlib, sys
root, src, dest = map(pathlib.Path, sys.argv[1:4])
port = sys.argv[4]
vals = {}
for line in src.read_text().splitlines():
    if "=" in line and not line.startswith("#"):
        k, v = line.split("=", 1)
        vals[k] = v
text = f"""OXICLOUD_SERVER_HOST=127.0.0.1
OXICLOUD_SERVER_PORT={port}
OXICLOUD_BASE_URL=http://127.0.0.1:{port}
OXICLOUD_COOKIE_SECURE=false
OXICLOUD_DISABLE_REGISTRATION=true
OXICLOUD_ENABLE_VIDEO_THUMBNAILS=false
OXICLOUD_DEFAULT_USER_QUOTA_BYTES=1073741824
OXICLOUD_DB_CONNECTION_STRING=postgres://baidudisk:{vals['PGPASSWORD']}@127.0.0.1:5432/baidudisk
OXICLOUD_STORAGE_PATH={root}/.foundation/storage
OXICLOUD_STATIC_PATH={root}/web/dist
OXICLOUD_STORAGE_ENTRIES=s3_test
OXICLOUD_STORAGE_s3_test_BACKEND=s3
OXICLOUD_STORAGE_s3_test_S3_BUCKET=baidudisk-test
OXICLOUD_STORAGE_s3_test_S3_REGION=us-east-1
OXICLOUD_STORAGE_s3_test_S3_ENDPOINT_URL=http://127.0.0.1:9000
OXICLOUD_STORAGE_s3_test_S3_ACCESS_KEY={vals['MINIO_ACCESS_KEY']}
OXICLOUD_STORAGE_s3_test_S3_SECRET_KEY={vals['MINIO_SECRET_KEY']}
OXICLOUD_STORAGE_s3_test_S3_FORCE_PATH_STYLE=true
"""
office = root / ".foundation" / "office.env"
if office.is_file():
    override = {}
    for line in office.read_text().splitlines():
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        if key and key.replace("_", "").isalnum():
            override[key] = value
    if override:
        merged = []
        for line in text.splitlines():
            if "=" in line and not line.startswith("#"):
                key, _value = line.split("=", 1)
                if key in override:
                    merged.append(f"{key}={override.pop(key)}")
                    continue
            merged.append(line)
        for key, value in override.items():
            merged.append(f"{key}={value}")
        text = "\n".join(merged) + "\n"
retention = os.environ.get("OXICLOUD_TRASH_RETENTION_DAYS", "").strip()
if retention:
    if not text.endswith("\n"):
        text += "\n"
    text += f"OXICLOUD_TRASH_RETENTION_DAYS={retention}\n"
dest.write_text(text)
dest.chmod(0o600)
print("oxicloud env written")
PY
}

build_web() {
	need npm
	if [[ ! -f "$ROOT/web/package.json" ]]; then
		log "web/package.json is missing. Build the Astryx app first."
		exit 1
	fi
	if [[ -f "$ROOT/web/package-lock.json" ]]; then
		(cd "$ROOT/web" && npm ci)
	else
		(cd "$ROOT/web" && npm install)
	fi
	(cd "$ROOT/web" && npm run build)
	if ! grep -q 'base href' "$ROOT/web/dist/index.html"; then
		log "web/dist/index.html has no <base href> tag. OxiCloud will refuse to boot."
		exit 1
	fi
	if ! grep -q 'data-baidudisk-ui="astryx"' "$ROOT/web/dist/index.html"; then
		log "web/dist/index.html is missing data-baidudisk-ui=\"astryx\"."
		exit 1
	fi
	rm -rf "$ROOT/web/dist/locales"
	cp -a "$ROOT/third_party/oxicloud/frontend/static/locales" "$ROOT/web/dist/locales"
}

ensure_mc_alias() {
	load_secrets
	"$RUNTIME/bin/mc" --config-dir "$RUNTIME/mc" alias set foundation http://127.0.0.1:9000 "$MINIO_ACCESS_KEY" "$MINIO_SECRET_KEY" >/dev/null
	"$RUNTIME/bin/mc" --config-dir "$RUNTIME/mc" mb --ignore-existing foundation/baidudisk-test >/dev/null
}

start_minio() {
	load_secrets
	if curl -sf -o /dev/null http://127.0.0.1:9000/minio/health/live; then
		log "minio already listening"
	else
		if command -v tmux >/dev/null 2>&1; then
			"${TMUX[@]}" has-session -t "=foundation-minio" 2>/dev/null && "${TMUX[@]}" kill-session -t "=foundation-minio" || true
			"${TMUX[@]}" new-session -d -s foundation-minio -c "$RUNTIME" -- \
				env MINIO_ROOT_USER="$MINIO_ACCESS_KEY" MINIO_ROOT_PASSWORD="$MINIO_SECRET_KEY" \
				"$RUNTIME/bin/minio" server --address 127.0.0.1:9000 "$RUNTIME/minio-data"
		else
			env MINIO_ROOT_USER="$MINIO_ACCESS_KEY" MINIO_ROOT_PASSWORD="$MINIO_SECRET_KEY" \
				nohup "$RUNTIME/bin/minio" server --address 127.0.0.1:9000 "$RUNTIME/minio-data" \
				>"$RUNTIME/minio.log" 2>&1 &
		fi
	fi
	local i
	for i in $(seq 1 30); do
		if curl -sf -o /dev/null http://127.0.0.1:9000/minio/health/live; then
			break
		fi
		sleep 0.5
	done
	curl -sf -o /dev/null http://127.0.0.1:9000/minio/health/live
	ensure_mc_alias
	log "minio ready"
}

stop_oxicloud() {
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" has-session -t "=foundation-oxicloud" 2>/dev/null && "${TMUX[@]}" kill-session -t "=foundation-oxicloud" || true
	fi
	if [[ -f "$RUNTIME/oxicloud.pid" ]]; then
		local pid
		pid="$(cat "$RUNTIME/oxicloud.pid")"
		if kill -0 "$pid" 2>/dev/null; then
			kill "$pid" || true
			local i
			for i in $(seq 1 20); do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.25
			done
		fi
		rm -f "$RUNTIME/oxicloud.pid"
	fi
	local i
	for i in $(seq 1 20); do
		if ! curl -sf -o /dev/null "http://127.0.0.1:${OXICLOUD_PORT}/ready"; then
			return 0
		fi
		sleep 0.25
	done
}

start_oxicloud() {
	if [[ ! -d "$ROOT/web/dist/locales" ]]; then
		log "web/dist/locales is missing. Run: scripts/foundation-up.sh build"
		exit 1
	fi
	local bin="${OXICLOUD_BIN:-$RUNTIME/bin/oxicloud}"
	if [[ ! -x "$bin" ]]; then
		log "oxicloud binary is missing or not executable: $bin"
		exit 1
	fi
	stop_oxicloud
	write_oxicloud_env
	if command -v tmux >/dev/null 2>&1; then
		"${TMUX[@]}" new-session -d -s foundation-oxicloud -c "$RUNTIME" -- \
			bash -lc "echo \$\$ > '$RUNTIME/oxicloud.pid'; exec '$bin' --config '$RUNTIME/oxicloud.env' > '$RUNTIME/oxicloud.log' 2>&1"
	else
		bash -lc "echo \$\$ > '$RUNTIME/oxicloud.pid'; exec '$bin' --config '$RUNTIME/oxicloud.env'" \
			>"$RUNTIME/oxicloud.log" 2>&1 &
	fi
	local i code
	for i in $(seq 1 40); do
		code="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${OXICLOUD_PORT}/ready" || true)"
		if [[ "$code" == "200" ]]; then
			log "oxicloud ready"
			return 0
		fi
		sleep 1
	done
	log "oxicloud did not become ready. Last log lines follow."
	sed -E 's#postgres://[^@[:space:]]+@#postgres://REDACTED@#g' "$RUNTIME/oxicloud.log" | tail -30
	exit 1
}

cmd="${1:-start}"
case "$cmd" in
	start)
		need curl
		need python3
		need git
		need sha256sum
		ensure_layout
		ensure_secrets
		ensure_source
		ensure_binaries
		ensure_postgres
		build_web
		start_minio
		start_oxicloud
		;;
	build)
		ensure_source
		build_web
		;;
	restart-oxicloud)
		ensure_layout
		start_oxicloud
		;;
	stop-oxicloud)
		stop_oxicloud
		;;
	stop)
		stop_oxicloud
		if command -v tmux >/dev/null 2>&1; then
			"${TMUX[@]}" has-session -t "=foundation-minio" 2>/dev/null && "${TMUX[@]}" kill-session -t "=foundation-minio" || true
		fi
		;;
	reset-db)
		ensure_postgres
		reset_database
		;;
	mc-ready)
		ensure_mc_alias
		;;
	*)
		log "usage: $0 {start|build|restart-oxicloud|stop-oxicloud|stop|reset-db|mc-ready}"
		exit 2
		;;
esac
