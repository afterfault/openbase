#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
echo "== /var/crash"; sudo ls -la /var/crash 2>&1 | head -20
echo "== apport.log"; sudo tail -60 /var/log/apport.log 2>&1
echo "== journal apport / coredump"; sudo journalctl --no-pager -n 60 -t apport -t systemd-coredump 2>&1 | tail -60
echo "== dmesg"; sudo dmesg | tail -40
