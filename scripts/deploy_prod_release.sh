#!/usr/bin/env bash
# Deploy a published OpsKeeper release to the production compose host.
#
# This script runs ON the production host. The Release workflow streams it over
# SSH once a GitHub Release has been published for a stable tag:
#
#   ssh prod 'bash -s -- v2026.12.24' < scripts/deploy_prod_release.sh
#
# It downloads the amd64 release tarball from the GitHub Release, verifies the
# sidecar sha256, loads the two application images it ships, points
# opskeeper / web-public in the compose file at them, recreates the two
# containers and gates on health. If health does not come up, the compose
# backup is restored and the previous images are brought back.
#
# Environment overrides:
#   OPSKEEPER_COMPOSE_DIR   compose project dir (default /opt/opskeeper)
#   OPSKEEPER_RELEASE_BASE  release download base URL
#
# The repo's release.yml calls this; a human can run it with the same tag to
# replay a release by hand.
set -euo pipefail

TAG="${1:?usage: deploy_prod_release.sh <tag> (e.g. v2026.12.24)}"
if [[ ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "[deploy] refusing non-stable tag: $TAG" >&2
  exit 2
fi

COMPOSE_DIR="${OPSKEEPER_COMPOSE_DIR:-/opt/opskeeper}"
COMPOSE_FILE="$COMPOSE_DIR/docker-compose.json"
IMAGES_DIR="$COMPOSE_DIR/images"
RELEASE_BASE="${OPSKEEPER_RELEASE_BASE:-https://github.com/vincent-wuhan/opskeeper/releases/download}"
ARCH="linux-amd64"
PKG="opskeeper-${TAG}-${ARCH}"
TARBALL="${PKG}.tar.xz"
SHAFILE="${TARBALL}.sha256"
OPS_IMAGE="opskeeper:${TAG}"
WEB_IMAGE="opskeeper-web:${TAG}"

log() { printf '[deploy] %s\n' "$*"; }
die() { printf '[deploy] ERROR: %s\n' "$*" >&2; exit 1; }

[ -f "$COMPOSE_FILE" ] || die "compose file not found: $COMPOSE_FILE"
command -v docker >/dev/null || die "docker is not installed"
command -v curl >/dev/null || die "curl is not installed"
command -v python3 >/dev/null || die "python3 is not installed"
command -v xz >/dev/null || die "xz is not installed"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/opskeeper-deploy.XXXXXX")"
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT

# --- 1. fetch the release tarball and verify it -----------------------------
mkdir -p "$IMAGES_DIR"
log "downloading ${RELEASE_BASE}/${TAG}/${TARBALL}"
curl -fsSL --retry 5 --retry-delay 3 --connect-timeout 20 \
  -o "$WORK/$TARBALL" "${RELEASE_BASE}/${TAG}/${TARBALL}"
curl -fsSL --retry 5 --retry-delay 3 --connect-timeout 20 \
  -o "$WORK/$SHAFILE" "${RELEASE_BASE}/${TAG}/${SHAFILE}"
( cd "$WORK" && sha256sum -c "$SHAFILE" )
# Keep the tarball beside the older release tarballs for offline rollback.
cp -f "$WORK/$TARBALL" "$IMAGES_DIR/$TARBALL"
cp -f "$WORK/$SHAFILE" "$IMAGES_DIR/$SHAFILE"

# --- 2. extract and load the two application images ------------------------
log "extracting images from $TARBALL"
tar -xJf "$WORK/$TARBALL" -C "$WORK" \
  "${PKG}/images/opskeeper.tar.gz" \
  "${PKG}/images/opskeeper-web.tar.gz"
log "docker load $OPS_IMAGE"
docker load -i "$WORK/${PKG}/images/opskeeper.tar.gz" >/dev/null
log "docker load $WEB_IMAGE"
docker load -i "$WORK/${PKG}/images/opskeeper-web.tar.gz" >/dev/null
docker image inspect "$OPS_IMAGE" >/dev/null || die "loaded image missing: $OPS_IMAGE"
docker image inspect "$WEB_IMAGE" >/dev/null || die "loaded image missing: $WEB_IMAGE"

# --- 3. switch the compose file (with a backup) -----------------------------
TS="$(date +%Y%m%d-%H%M%S)"
BACKUP="${COMPOSE_FILE}.bak-${TS}"
cp -p "$COMPOSE_FILE" "$BACKUP"
log "compose backup: $BACKUP"

python3 - "$COMPOSE_FILE" "$OPS_IMAGE" "$WEB_IMAGE" <<'PY'
import json, sys
path, ops, web = sys.argv[1:4]
doc = json.load(open(path, encoding="utf-8"))
old_ops = doc["services"]["opskeeper"]["image"]
old_web = doc["services"]["web-public"]["image"]

# Edit the image strings in place so the rest of the operator-maintained file
# keeps its exact formatting. Fall back to a JSON rewrite if that layout ever
# changes.
raw = open(path, encoding="utf-8").read()
try:
    for old, new in ((old_ops, ops), (old_web, web)):
        needle = f'"image": "{old}"'
        if raw.count(needle) != 1:
            raise ValueError(needle)
        raw = raw.replace(needle, f'"image": "{new}"')
    json.loads(raw)
except Exception:
    doc["services"]["opskeeper"]["image"] = ops
    doc["services"]["web-public"]["image"] = web
    raw = json.dumps(doc, ensure_ascii=False, indent=2) + "\n"
open(path, "w", encoding="utf-8").write(raw)
print(f"[deploy] compose: opskeeper {old_ops} -> {ops}; web-public {old_web} -> {web}")
PY
[ -s "$COMPOSE_FILE" ] || die "compose update produced an empty file"
python3 - "$COMPOSE_FILE" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
print("[deploy] compose now: opskeeper", doc["services"]["opskeeper"]["image"],
      "| web-public", doc["services"]["web-public"]["image"])
PY

# --- 4. recreate the two containers -----------------------------------------
recreate() {
  ( cd "$COMPOSE_DIR" && docker compose -f "$COMPOSE_FILE" up -d opskeeper web-public )
}

health_ok() {
  local i code web
  for i in $(seq 1 45); do
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:28080/healthz || true)"
    web="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:13001/login || true)"
    if [ "$code" = "200" ] && [ "$web" = "200" ]; then
      log "health ok (opskeeper healthz=200, web login=200)"
      return 0
    fi
    sleep 2
  done
  log "health check failed (opskeeper healthz=${code:-none}, web login=${web:-none})"
  return 1
}

log "recreating opskeeper and web-public on ${TAG}"
recreate

if ! health_ok; then
  log "rolling back to the previous compose file"
  cp -p "$BACKUP" "$COMPOSE_FILE"
  recreate || true
  docker logs --tail 60 opskeeper 2>&1 | tail -40 >&2 || true
  die "deploy of ${TAG} failed health check; restored ${BACKUP}"
fi

# --- 5. sanity: running images are the ones we just loaded ------------------
running_ops="$(docker inspect -f '{{.Config.Image}}' opskeeper 2>/dev/null || true)"
running_web="$(docker inspect -f '{{.Config.Image}}' opskeeper-web-public 2>/dev/null || true)"
log "running: opskeeper=${running_ops} web-public=${running_web}"
[ "$running_ops" = "$OPS_IMAGE" ] || die "opskeeper container is running ${running_ops}, wanted ${OPS_IMAGE}"
[ "$running_web" = "$WEB_IMAGE" ] || die "web-public container is running ${running_web}, wanted ${WEB_IMAGE}"

log "deploy ${TAG} complete"
