#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
# TEMPORARY diagnostics for renderer crashes on hosted runners.
set -u
img=$1; label=$2; shift 2
name=crashdiag-$label
docker rm -f "$name" >/dev/null 2>&1 || true
docker run -d --name "$name" --label crashdiag=1 --network host --cap-drop ALL \
  --security-opt no-new-privileges --security-opt seccomp=images/browser/seccomp-chromium.json \
  --read-only --tmpfs /tmp:rw,nosuid,nodev,mode=1777 --shm-size 1g --memory 2g "$@" \
  --entrypoint /usr/bin/tini "$img" -- /usr/lib/chromium/chromium --headless=new \
  --remote-debugging-address=127.0.0.1 --remote-debugging-port=9222 --user-data-dir=/tmp/p \
  --no-first-run --disable-background-networking about:blank >/dev/null
docker exec "$name" sh -c 'echo "in container: ulimit -c=$(ulimit -c) core_pattern=$(cat /proc/sys/kernel/core_pattern)"; cat /proc/self/limits | grep -i core'
bash .github/crashdiag/sample.sh "/tmp/sample-$label.txt" &
sp=$!
start=$(date +%s.%N)
timeout 150 node .github/crashdiag/cdp-crash.mjs http://127.0.0.1:9222 120000
end=$(date +%s.%N)
echo "client took $(echo "$end - $start" | bc) s"
sleep 2
kill $sp
echo "== container processes after"
docker exec "$name" ps -eo pid,ppid,stat,etimes,args 2>/dev/null | cut -c1-200 || docker top "$name" | cut -c1-200
echo "== container log tail"
docker logs --tail 30 "$name" 2>&1 | cut -c1-300
echo "== sampler (renderer and collector lines, first 80 of interest)"
grep -v '^---' "/tmp/sample-$label.txt" | sort | uniq -c | sort -rn | head -40
echo "== sampler timeline head"
head -60 "/tmp/sample-$label.txt"
t0=$(date +%s.%N)
docker rm -f "$name" >/dev/null
echo "docker rm -f took $(echo "$(date +%s.%N) - $t0" | bc) s"
