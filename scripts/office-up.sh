#!/usr/bin/env bash
# Start Collabora CODE for a local WOPI test and restart OxiCloud so it reads it.
# CODE is not a production editor. A green run is not approval to deploy or to buy a paid edition.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RUNTIME="$ROOT/.foundation"
CODE_IMAGE="${CODE_IMAGE:-collabora/code:26.04.6.2.1}"
CONTAINER="baidudisk-code"
ANCESTOR_A="http://127.0.0.1:8086"
ANCESTOR_B="http://localhost:8086"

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
OXICLOUD_WOPI_ENABLED=true
OXICLOUD_WOPI_DISCOVERY_URL=http://127.0.0.1:9980/hosting/discovery
OXICLOUD_WOPI_BASE_URL=http://host.docker.internal:8086
OXICLOUD_WOPI_PUBLIC_BASE_URL=${ANCESTOR_A}
EOF
chmod 600 "$RUNTIME/office.env"

bash "$ROOT/scripts/foundation-up.sh" restart-oxicloud

# Drop and recreate only the named test container. It has no volume.
if docker container inspect "$CONTAINER" >/dev/null 2>&1; then
	docker rm -f "$CONTAINER" >/dev/null
fi

# extra_params names both browser origins. The 26.04 entrypoint splits that
# variable on spaces, so the same pair is repeated as one argument.
docker run -d \
	--name "$CONTAINER" \
	--add-host=host.docker.internal:host-gateway \
	--cap-add MKNOD \
	-p 127.0.0.1:9980:9980 \
	-e "aliasgroup1=http://host.docker.internal:8086" \
	-e "extra_params=--o:ssl.enable=false --o:net.frame_ancestors=${ANCESTOR_A} --o:net.frame_ancestors=${ANCESTOR_B}" \
	"$CODE_IMAGE" \
	--o:ssl.enable=false \
	--o:net.frame_ancestors="${ANCESTOR_A} ${ANCESTOR_B}" \
	>/dev/null

log "collabora listening on 127.0.0.1:9980"
