#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
#
# Host networking for the Firecracker spike: bridge fcbr0 (10.210.0.1/16),
# the base VM's tap fcb0 and clone taps fct0..fct(N-1) plus the fork and
# hibernate taps. Taps join the bridge only after the clone took its own
# MAC and address, so two clones never answer for the same one.
#   bench/firecracker/net.sh up N | down N
set -euo pipefail
cmd=${1:?up or down}
n=${2:-100}
taps="fcb0 $(seq -f 'fct%g' 0 $((n - 1)) | tr '\n' ' ') fct200 $(seq -f 'fct%g' 300 319 | tr '\n' ' ') fct400"
if [ "$cmd" = up ]; then
  ip link show fcbr0 >/dev/null 2>&1 || ip link add fcbr0 type bridge
  ip addr replace 10.210.0.1/16 dev fcbr0
  ip link set fcbr0 up
  for t in $taps; do
    ip link show "$t" >/dev/null 2>&1 || ip tuntap add dev "$t" mode tap
    ip link set "$t" up
  done
else
  for t in $taps; do ip link del "$t" 2>/dev/null || true; done
  ip link del fcbr0 2>/dev/null || true
fi
