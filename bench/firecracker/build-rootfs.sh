#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
#
# Builds the Firecracker spike's guest root filesystem from the browser image:
# the image's files (Chromium, openbase-agent), plus fcinit as /sbin/fcinit,
# the test app and the warm agent's launch settings. Run as root.
#   bench/firecracker/build-rootfs.sh WORK IMAGE
# FCSPIKE_LAUNCH (JSON, optional) is the warm agent's launch settings. The
# default, a headless 1280x720 browser, is what the spike's measurements used;
# a snapshot the control plane can start sessions from needs the settings it
# would give a warm-pool browser (docs/runtimes/firecracker.md#setup).
set -euo pipefail
WORK=${1:?work dir}
IMAGE=${2:?browser image, e.g. openbase/browser:main}
REPO=$(cd "$(dirname "$0")/../.." && pwd)
export GOCACHE=$WORK/gocache GOMODCACHE=$WORK/gomod CGO_ENABLED=0 GOFLAGS=-trimpath
GO=${GO:-go}
mkdir -p "$WORK/bin" "$WORK/rootfs" "$WORK/tls"
cd "$REPO"
$GO build -o "$WORK/bin/fcinit" ./bench/firecracker/cmd/fcinit
$GO build -o "$WORK/bin/fcapp" ./bench/firecracker/cmd/fcapp
$GO build -o "$WORK/bin/fcspike" ./bench/firecracker/cmd/fcspike

# TLS test server certificate (host side) and the CA the warm agent trusts.
if [ ! -f "$WORK/tls/ca.pem" ]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
    -subj "/CN=fcspike test CA" -keyout "$WORK/tls/ca.key" -out "$WORK/tls/ca.pem" 2>/dev/null
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=10.210.0.1" \
    -keyout "$WORK/tls/server.key" -out "$WORK/tls/server.csr" 2>/dev/null
  printf 'subjectAltName=IP:10.210.0.1\n' > "$WORK/tls/ext.cnf"
  openssl x509 -req -in "$WORK/tls/server.csr" -CA "$WORK/tls/ca.pem" -CAkey "$WORK/tls/ca.key" \
    -CAcreateserial -days 30 -extfile "$WORK/tls/ext.cnf" -out "$WORK/tls/server.pem" 2>/dev/null
fi

DIR=$WORK/rootfs/dir
rm -rf "$DIR" && mkdir -p "$DIR"
cid=$(docker create --name "fcspike-export-$$" "$IMAGE")
trap 'docker rm -f "$cid" >/dev/null 2>&1 || true' EXIT
docker export "$cid" | tar -x -C "$DIR"
docker image inspect "$IMAGE" --format '{{.Id}}' > "$WORK/rootfs/IMAGE_ID"
install -m 0755 "$WORK/bin/fcinit" "$DIR/sbin/fcinit"
install -m 0755 "$WORK/bin/fcapp" "$DIR/usr/local/bin/fcapp"
mkdir -p "$DIR/etc/fcspike"
# A warm agent's launch settings must equal what claims send: a session with
# CA certificates needs a fresh browser (contract.WarmBypass), so none here.
python3 - > "$DIR/etc/fcspike/init.json" <<'PY'
import json, os
cfg = json.loads(os.environ.get("FCSPIKE_LAUNCH") or '{"viewport": {"width": 1280, "height": 720}, "headless": true}')
cfg["warm"] = True
# The start timeout only lengthens the boot-time Chromium probe on busy hosts.
cfg.setdefault("startTimeoutMs", 90000)
print(json.dumps({"agent": {"sessionId": "warm-fcbase", "token": "fcspike-pool-token",
                            "controlUrl": "http://10.210.0.1:18090", "config": cfg},
                  "app": {"addr": "127.0.0.1:8080"}}))
PY
size=$(( $(du -sm "$DIR" | cut -f1) + 256 ))
rm -f "$WORK/rootfs/rootfs.ext4"
mkfs.ext4 -q -F -L root -d "$DIR" "$WORK/rootfs/rootfs.ext4" "${size}M"
ls -la "$WORK/rootfs/rootfs.ext4"
