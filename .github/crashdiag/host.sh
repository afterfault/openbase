#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
# TEMPORARY diagnostics: the host settings that decide what a crashing process does.
for k in kernel.core_pattern kernel.core_pipe_limit fs.suid_dumpable kernel.yama.ptrace_scope kernel.apparmor_restrict_unprivileged_userns kernel.unprivileged_userns_clone kernel.core_uses_pid; do echo "$k = $(sysctl -n $k 2>&1)"; done
uname -a; nproc; free -m | head -2; ulimit -c
docker version --format 'docker {{.Server.Version}}'; docker info --format '{{.SecurityOptions}} cgroup{{.CgroupVersion}} {{.CgroupDriver}} {{.DefaultRuntime}}'
systemctl show docker -p LimitCORE -p LimitNOFILE
systemctl show containerd -p LimitCORE 2>/dev/null
systemctl is-active apport 2>&1; systemctl is-enabled apport 2>&1; systemctl is-active systemd-coredump.socket 2>&1
dpkg -l apport systemd-coredump 2>/dev/null | grep -E '^(ii|un|rc)'
cat /etc/default/apport 2>/dev/null
ls -la /var/crash 2>&1 | head
cat /etc/os-release | head -4
