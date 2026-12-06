#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# ci-debug only: samples the host and dockerd once a second while tests run.
set -u
out=${1:?dir}
mkdir -p "$out"
docker events --format '{{json .}}' > "$out/events.jsonl" 2>&1 &
vmstat -t 1 > "$out/vmstat.log" 2>&1 &
while :; do
  t0=$(date +%s.%N)
  p=$(curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 20 --unix-socket /var/run/docker.sock http://d/_ping)
  l=$(curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 20 --unix-socket /var/run/docker.sock 'http://d/containers/json?all=1')
  n=$(curl -s --max-time 20 --unix-socket /var/run/docker.sock 'http://d/containers/json' | grep -o '"Id"' | wc -l)
  printf '%s load=%s ping=%s ps=%s running=%s psi_cpu=%s psi_io=%s psi_mem=%s avail=%s dockerd=%s containerd=%s\n' \
    "$(date -u +%T.%N | cut -c1-12)" "$(cut -d' ' -f1 /proc/loadavg)" "$p" "$l" "$n" \
    "$(awk '/some/{print $2}' /proc/pressure/cpu)" "$(awk '/full/{print $2}' /proc/pressure/io)" "$(awk '/full/{print $2}' /proc/pressure/memory)" \
    "$(awk '/MemAvailable/{print $2}' /proc/meminfo)" "$(ps -o pcpu= -C dockerd | head -1)" "$(ps -o pcpu= -C containerd | head -1)" >> "$out/monitor.log"
  sleep 1
done
