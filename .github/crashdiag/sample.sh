#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
# TEMPORARY diagnostics: every 0.5 s, the host's view of renderers and crash collectors.
out=$1
while true; do
  echo "--- $(date +%T.%N)"
  ps -eo pid,ppid,stat,wchan:32,etimes,rss,args --no-headers | grep -E 'type=renderer|apport|coredump|crashpad|core' | grep -v -E 'grep|sample.sh' | cut -c1-260
  for p in $(pgrep -f 'type=renderer'); do
    s=$(awk '{print $3}' /proc/$p/stat 2>/dev/null)
    if [ "$s" = D ] || [ "$s" = Z ] || [ "$s" = t ]; then echo "pid $p state $s stack:"; sudo cat /proc/$p/stack 2>/dev/null | head -12; fi
  done
  sleep 0.5
done > "$out" 2>&1
