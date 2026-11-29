#!/usr/bin/env bash
# CODE is not a production editor. A green run is not approval to deploy or to buy a paid edition.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RUNTIME="$ROOT/.foundation"
CODE_IMAGE="${CODE_IMAGE:-collabora/code:26.04.6.2.1}"
CONTAINER="baidudisk-code"
# The browser stays on loopback. The container reaches OxiCloud through the
# docker bridge, so the test bind is 0.0.0.0 and the WOPI callback host is
# host.docker.internal. Chapter 4 leaves the bind at 127.0.0.1.
PUBLIC_URL="http://127.0.0.1:8086"
CALLBACK_URL="http://host.docker.internal:8086"
LOCALHOST_URL="http://localhost:8086"

log() { printf '%s\n' "$*"; }

if ! command -v docker >/dev/null 2>&1; then
	log "docker is not installed"
	exit 1
fi

tag="${CODE_IMAGE##*:}"
if [[ "$CODE_IMAGE" != *:* || "$tag" == "latest" ]]; then
	log "CODE_IMAGE must name a pinned tag"
	exit 1
fi

install -d -m 700 "$RUNTIME"
umask 077
cat > "$RUNTIME/office.env" <<EOF
OXICLOUD_SERVER_HOST=0.0.0.0
OXICLOUD_WOPI_ENABLED=true
OXICLOUD_WOPI_DISCOVERY_URL=http://127.0.0.1:9980/hosting/discovery
OXICLOUD_WOPI_BASE_URL=${CALLBACK_URL}
OXICLOUD_WOPI_PUBLIC_BASE_URL=${PUBLIC_URL}
EOF
chmod 600 "$RUNTIME/office.env"

bash "$ROOT/scripts/foundation-up.sh" restart-oxicloud

if docker container inspect "$CONTAINER" >/dev/null 2>&1; then
	docker rm -f "$CONTAINER" >/dev/null
fi

# The image entrypoint is coolwsd. aliasgroup1 is the WOPISrc origin.
# SYS_ADMIN and an open seccomp profile are what this CODE image needs to
# build its document jail. They are for this local test container only.
docker run -d \
	--name "$CONTAINER" \
	--add-host=host.docker.internal:host-gateway \
	--cap-add MKNOD \
	--cap-add SYS_ADMIN \
	--cap-add SYS_CHROOT \
	--security-opt seccomp=unconfined \
	-p 127.0.0.1:9980:9980 \
	-e "aliasgroup1=${CALLBACK_URL}" \
	-e "extra_params=--o:ssl.enable=false --o:ssl.termination=false" \
	"$CODE_IMAGE" \
	--o:ssl.enable=false \
	--o:ssl.termination=false \
	--o:net.content_security_policy="frame-ancestors ${PUBLIC_URL} ${LOCALHOST_URL};" \
	>/dev/null

log "collabora listening on 127.0.0.1:9980"
