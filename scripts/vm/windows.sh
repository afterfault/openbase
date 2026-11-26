#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# windows.sh - scripted Windows 11 Enterprise evaluation VM ("term-win") for testing openbase term on Windows.
# See scripts/vm/README.md. All subcommands are idempotent.
set -euo pipefail

# Every path can be set from the environment; the defaults keep everything under one data directory.
VOL="${TERM_VM_VOLUME:-${XDG_DATA_HOME:-$HOME/.local/share}/openbase-term-vm}" # VM, media, logs and the lock
VMROOT="${TERM_WIN_VMROOT:-$VOL/vms}"
D="${TERM_WIN_DIR:-$VMROOT/term-win}"
LOGS="${TERM_WIN_LOGS:-$VOL/logs}"
LOCK="${TERM_WIN_LOCK:-$VOL/vm.lock}" # held while the VM runs; point it at a lock other heavy jobs share
WIN_ISO="${TERM_WIN_ISO:-$VMROOT/win11-eval.iso}"
VIRTIO_ISO="${TERM_WIN_VIRTIO_ISO:-$VMROOT/virtio-win.iso}"
OVMF_CODE=/usr/share/OVMF/OVMF_CODE_4M.ms.fd
OVMF_VARS_TEMPLATE=/usr/share/OVMF/OVMF_VARS_4M.ms.fd
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SELF="$HERE/$(basename "${BASH_SOURCE[0]}")"
QMP_PY="$HERE/windows-qmp.py"

NAME=term-win
GUEST_USER=obterm
SSH_PORT=18422            # 127.0.0.1:18422 -> guest:22
MEM_MB=4096               # hard limit: <= 4 GB
CPUS=4                    # hard limit: <= 4 vCPU
RES_W=1600; RES_H=900
SSH_TIMEOUT="${TERM_WIN_SSH_TIMEOUT:-900}"          # seconds for "up" to get ssh
LOCK_TIMEOUT="${TERM_WIN_LOCK_TIMEOUT:-3600}"       # seconds to wait for the shared lock
INSTALL_TIMEOUT="${TERM_WIN_INSTALL_TIMEOUT:-14400}" # seconds for unattended setup

KEY="$D/id_ed25519"; PWFILE="$D/password"; DISK="$D/disk.qcow2"; VARS="$D/OVMF_VARS.fd"
# swtpm runs under Ubuntu's AppArmor "swtpm" profile, which only allows a few paths (e.g. /var/lib/swtpm/**),
# so its few KB of state, socket, pid and log live there instead of the VM dir.
SWTPM_DIR="${TERM_WIN_SWTPM_DIR:-/var/lib/swtpm/term-win}"
TPMDIR="$SWTPM_DIR/state"; TPMSOCK="$SWTPM_DIR/swtpm.sock"; SWTPM_PID="$SWTPM_DIR/swtpm.pid"
QMP="$D/qmp.sock"; VNC="$D/vnc.sock"; PIDFILE="$D/qemu.pid"
KNOWN="$D/known_hosts"; MEDIA_ISO="$D/autounattend.iso"; CACHE="$D/cache"
QEMU_LOG="$LOGS/term-win-qemu.log"

die() { echo "windows.sh: error: $*" >&2; exit 1; }
log() { echo "[$(date '+%F %T')] $*"; }

qemu_pid() {
  [ -f "$PIDFILE" ] || return 1
  local p; p="$(cat "$PIDFILE" 2>/dev/null)" || return 1
  [ -n "$p" ] && [ -r "/proc/$p/cmdline" ] && tr '\0' ' ' < "/proc/$p/cmdline" | grep -q -- "-name $NAME" && { echo "$p"; return 0; }
  return 1
}
vm_running() { qemu_pid >/dev/null; }
# a launcher that is still queued on the shared lock
launcher_pending() { pgrep -f "windows.sh _run" >/dev/null 2>&1; }
any_term_vm() { vm_running || pgrep -f "qemu-system-x86_64 -name $NAME" >/dev/null 2>&1 || launcher_pending; }

ssh_opts() {
  echo -i "$KEY" -p "$SSH_PORT" -o StrictHostKeyChecking=no -o "UserKnownHostsFile=$KNOWN" \
    -o HostKeyAlias=$NAME -o LogLevel=ERROR -o BatchMode=yes -o ConnectTimeout=8 \
    -o ServerAliveInterval=15 -o IdentitiesOnly=yes
}
gssh() { # shellcheck disable=SC2046
  ssh $(ssh_opts) "$GUEST_USER@127.0.0.1" "$@"; }
# run a PowerShell script in the guest without any quoting trouble (-EncodedCommand)
gps() {
  local enc; enc="$(printf '%s' "$1" | iconv -f utf-8 -t utf-16le | base64 -w0)"
  gssh "powershell.exe -NoProfile -NonInteractive -EncodedCommand $enc"
}
qmp() { [ -S "$QMP" ] || die "QMP socket missing ($QMP): is the VM up?"; python3 "$QMP_PY" "$QMP" "$@"; }

# ---------------------------------------------------------------- launch
qemu_cmd() { # $1 = normal|install
  local mode="$1"
  QEMU=(qemu-system-x86_64 -name "$NAME" -nodefaults
    -machine q35,smm=on,accel=kvm -enable-kvm
    -cpu host,hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time
    -smp "$CPUS",sockets=1,cores="$CPUS",threads=1 -m "$MEM_MB"
    -global driver=cfi.pflash01,property=secure,value=on
    -drive if=pflash,format=raw,unit=0,file="$OVMF_CODE",readonly=on
    -drive if=pflash,format=raw,unit=1,file="$VARS"
    -chardev socket,id=chrtpm,path="$TPMSOCK" -tpmdev emulator,id=tpm0,chardev=chrtpm -device tpm-crb,tpmdev=tpm0
    -drive file="$DISK",if=none,id=disk0,format=qcow2,cache=writeback,discard=unmap,detect-zeroes=unmap
    -device virtio-blk-pci,drive=disk0,bootindex=1
    -netdev user,id=net0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22 -device virtio-net-pci,netdev=net0
    -device virtio-vga,xres=$RES_W,yres=$RES_H
    -device qemu-xhci,id=xhci -device usb-tablet,bus=xhci.0
    -display none -vnc unix:"$VNC"
    -qmp unix:"$QMP",server=on,wait=off -pidfile "$PIDFILE" -rtc base=utc)
  if [ "$mode" = install ]; then
    QEMU+=(-drive file="$WIN_ISO",media=cdrom,if=none,id=cd0,readonly=on -device ide-cd,drive=cd0,bus=ide.0,bootindex=2
           -drive file="$VIRTIO_ISO",media=cdrom,if=none,id=cd1,readonly=on -device ide-cd,drive=cd1,bus=ide.1
           -drive file="$MEDIA_ISO",media=cdrom,if=none,id=cd2,readonly=on -device ide-cd,drive=cd2,bus=ide.2)
  fi
}

# Internal: runs under "flock $LOCK", so the lock is held exactly as long as qemu lives.
cmd__run() {
  local mode="${1:-normal}"
  echo "=== $(date '+%F %T') lock acquired, starting $NAME ($mode)"
  rm -f "$QMP" "$VNC" "$TPMSOCK" "$PIDFILE"
  chmod 700 "$D" # the VNC and QMP sockets give the desktop to whoever can open them
  mkdir -p "$TPMDIR"; chmod 700 "$SWTPM_DIR"
  swtpm socket --tpm2 --tpmstate dir="$TPMDIR" --ctrl type=unixio,path="$TPMSOCK" \
    --terminate --daemon --pid file="$SWTPM_PID" --log file="$SWTPM_DIR/swtpm.log",level=1
  for _ in $(seq 50); do [ -S "$TPMSOCK" ] && break; sleep 0.1; done
  [ -S "$TPMSOCK" ] || die "swtpm did not start (see $SWTPM_DIR/swtpm.log; AppArmor denials in dmesg)"
  qemu_cmd "$mode"
  exec "${QEMU[@]}"
}

launch() { # $1 = normal|install ; returns once qemu is running
  any_term_vm && die "a $NAME VM (or its launcher) is already running; use 'down' first"
  [ -f "$DISK" ] || die "no disk at $DISK; run 'install' first"
  mkdir -p "$LOGS"
  rm -f "$PIDFILE"
  if ! flock -n "$LOCK" true; then log "shared lock $LOCK is busy; waiting for it (up to $LOCK_TIMEOUT s)"; fi
  setsid nohup flock "$LOCK" bash "$SELF" _run "$1" >>"$QEMU_LOG" 2>&1 </dev/null &
  local t=0
  until vm_running; do
    sleep 2; t=$((t+2))
    if ! launcher_pending; then tail -5 "$QEMU_LOG" >&2; die "qemu failed to start; see $QEMU_LOG"; fi
    if [ $t -ge "$LOCK_TIMEOUT" ]; then pkill -f "windows.sh _run" || true; die "timed out waiting for the shared lock"; fi
  done
  for _ in $(seq 50); do [ -S "$QMP" ] && break; sleep 0.2; done
  log "qemu running (pid $(qemu_pid)); VNC unix:$VNC, ssh 127.0.0.1:$SSH_PORT"
}

wait_ssh() { # $1 timeout
  local t=0 out
  while :; do
    out="$(gssh 'echo term-win-ok' 2>/dev/null | tr -d '\r' || true)"
    [ "$out" = term-win-ok ] && return 0
    vm_running || die "VM stopped while waiting for ssh"
    sleep 10; t=$((t+10)); [ $t -ge "$1" ] && return 1
  done
}

# ---------------------------------------------------------------- commands
cmd_up() {
  [ -f "$D/installed" ] || die "VM not installed; run 'install' first"
  if vm_running; then log "already running"; else launch normal; fi
  log "waiting for ssh (up to $SSH_TIMEOUT s)"
  wait_ssh "$SSH_TIMEOUT" || die "ssh did not answer within $SSH_TIMEOUT s (VM left running; try 'screenshot' or 'down')"
  echo ready
}

cmd_down() {
  if ! vm_running; then
    if launcher_pending; then pkill -f "windows.sh _run" || true; log "cancelled a pending launch"; fi
    log "not running"; return 0
  fi
  local pid; pid="$(qemu_pid)"
  log "shutting down (pid $pid)"
  gssh 'shutdown /s /t 0 /f' >/dev/null 2>&1 || qmp powerdown >/dev/null 2>&1 || true
  local t=0
  while kill -0 "$pid" 2>/dev/null; do
    sleep 3; t=$((t+3))
    [ $t -eq 60 ] && { qmp powerdown >/dev/null 2>&1 || true; }
    if [ $t -ge 240 ]; then log "graceful shutdown timed out; killing qemu $pid"; kill "$pid" 2>/dev/null || true; sleep 5; kill -9 "$pid" 2>/dev/null || true; break; fi
  done
  if [ -f "$SWTPM_PID" ]; then local sp; sp="$(cat "$SWTPM_PID")"; if [ -r "/proc/$sp/cmdline" ] && tr '\0' ' ' <"/proc/$sp/cmdline" | grep -q "$TPMDIR"; then kill "$sp" 2>/dev/null || true; fi; fi
  rm -f "$PIDFILE" "$QMP" "$VNC" "$TPMSOCK"
  log "down (lock released)"
}

cmd_status() {
  echo "dir:        $D"
  echo "installed:  $([ -f "$D/installed" ] && cat "$D/installed" || echo no)"
  if vm_running; then
    echo "state:      running (qemu pid $(qemu_pid))"
    echo "ssh:        127.0.0.1:$SSH_PORT  $(gssh 'echo ok' 2>/dev/null | tr -d '\r' || echo '(not answering)')"
    echo "vnc:        unix:$VNC (owner only)"
  elif launcher_pending; then echo "state:      waiting for shared lock $LOCK"
  else echo "state:      stopped"; fi
}

cmd_ssh() { vm_running || die "VM not running; run 'up'"; gssh "$@"; }
cmd_scp_to() {
  [ $# -eq 2 ] || die "usage: scp-to <local> <remote>"
  vm_running || die "VM not running"; [ -e "$1" ] || die "no such local file: $1"
  # shellcheck disable=SC2046
  scp $(ssh_opts | sed 's/-p /-P /') "$1" "$GUEST_USER@127.0.0.1:$2"
}

cmd_desktop() {
  [ $# -ge 1 ] || die "usage: desktop <command line>"
  vm_running || die "VM not running"
  local b64; b64="$(printf '%s' "$*" | base64 -w0)"
  gps "
\$ErrorActionPreference='Stop'
\$c=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('$b64'))
\$d='C:\\ProgramData\\term-win\\desktop'; New-Item -ItemType Directory -Force -Path \$d | Out-Null
\$v=Join-Path \$d ('run-'+[guid]::NewGuid().ToString('N')+'.vbs')
[IO.File]::WriteAllText(\$v, 'CreateObject(\"WScript.Shell\").Run \"' + \$c.Replace('\"','\"\"') + '\", 1, False')
\$a=New-ScheduledTaskAction -Execute 'wscript.exe' -Argument ('//B //Nologo \"'+\$v+'\"')
\$p=New-ScheduledTaskPrincipal -UserId '$GUEST_USER' -LogonType Interactive -RunLevel Highest
Register-ScheduledTask -TaskName 'term-win-desktop' -Action \$a -Principal \$p -Force | Out-Null
Start-ScheduledTask -TaskName 'term-win-desktop'
Get-ChildItem \$d -Filter *.vbs | Where-Object { \$_.LastWriteTime -lt (Get-Date).AddHours(-1) } | Remove-Item -Force -ErrorAction SilentlyContinue
'started on desktop: ' + \$c
"
}

cmd_screenshot() {
  [ $# -eq 1 ] || die "usage: screenshot <out.png>"
  vm_running || die "VM not running"
  local out; out="$(realpath -m "$1")"; mkdir -p "$(dirname "$out")"
  qmp screendump "$out"
  echo "$out"
}
cmd_click() { [ $# -ge 2 ] || die "usage: click <x> <y> [left|right|middle]"; vm_running || die "VM not running"; qmp click "$@"; }
cmd_type()  { [ $# -ge 1 ] || die "usage: type <text>"; vm_running || die "VM not running"; qmp type "$*"; }
cmd_key()   { [ $# -ge 1 ] || die "usage: key <combo> [combo...]  e.g. ctrl-l ret"; vm_running || die "VM not running"; qmp key "$@"; }

# ---------------------------------------------------------------- install
gh_asset_url() { # repo regex [any]: newest stable release that has a matching asset ("any" allows prereleases)
  curl -fsSL --retry 3 "https://api.github.com/repos/$1/releases?per_page=40" | python3 -c '
import json, re, sys
pat = re.compile(sys.argv[1]); allow_pre = sys.argv[2] == "any"
for rel in json.load(sys.stdin):
    if rel.get("draft") or (rel.get("prerelease") and not allow_pre):
        continue
    for a in rel.get("assets", []):
        if pat.search(a["name"]):
            print(a["browser_download_url"]); sys.exit(0)
sys.exit("no release asset matching %s" % sys.argv[1])' "$2" "${3:-stable}"
}
fetch() { # url dest
  [ -s "$2" ] && return 0
  log "downloading $1"
  curl -fL --retry 3 -sS -o "$2.part" "$1" && mv "$2.part" "$2"
}
fetch_payload() {
  mkdir -p "$CACHE"
  local u
  if [ ! -s "$CACHE/pwsh.msi" ]; then u="$(gh_asset_url PowerShell/PowerShell '^PowerShell-[0-9.]+-win-x64\.msi$')"; fetch "$u" "$CACHE/pwsh.msi"; echo "pwsh $u" >>"$CACHE/sources.txt"; fi
  if [ ! -s "$CACHE/openssh.msi" ]; then u="$(gh_asset_url PowerShell/Win32-OpenSSH '^OpenSSH-Win64-v.*\.msi$' any)"; fetch "$u" "$CACHE/openssh.msi"; echo "openssh $u" >>"$CACHE/sources.txt"; fi
  if [ ! -s "$CACHE/wt.msixbundle" ]; then u="$(gh_asset_url microsoft/terminal '^Microsoft\.WindowsTerminal_[0-9.]+_8wekyb3d8bbwe\.msixbundle$')"; fetch "$u" "$CACHE/wt.msixbundle"; echo "wt $u" >>"$CACHE/sources.txt"; fi
  if [ ! -s "$CACHE/wt-preinstallkit.zip" ]; then u="$(gh_asset_url microsoft/terminal 'PreinstallKit\.zip$')"; fetch "$u" "$CACHE/wt-preinstallkit.zip"; echo "wtkit $u" >>"$CACHE/sources.txt"; fi
}

build_media() {
  local B="$D/media-build"
  rm -rf "$B"; mkdir -p "$B/payload/wt" "$B/secrets" "$B/\$WinPEDriver\$"
  # boot-critical virtio drivers (storage + net) from the virtio-win ISO; Setup loads $WinPEDriver$ automatically
  7z x -y -bd -o"$B/\$WinPEDriver\$" "$VIRTIO_ISO" 'viostor/w11/amd64/*' 'vioscsi/w11/amd64/*' 'NetKVM/w11/amd64/*' >/dev/null
  [ -n "$(ls "$B/\$WinPEDriver\$/viostor/w11/amd64/"*.inf 2>/dev/null)" ] || die "virtio viostor driver not found in $VIRTIO_ISO"
  cp "$CACHE/pwsh.msi" "$CACHE/openssh.msi" "$B/payload/"
  cp "$CACHE/wt.msixbundle" "$B/payload/wt/wt.msixbundle"
  local K="$D/media-build-kit"; rm -rf "$K"; mkdir -p "$K"
  7z x -y -bd -o"$K" "$CACHE/wt-preinstallkit.zip" >/dev/null
  local n=0 f
  while IFS= read -r f; do n=$((n+1)); cp "$f" "$B/payload/wt/dep$n.appx"; done < <(find "$K" -iname '*x64*.appx')
  f="$(find "$K" -iname '*.xml' | head -1)"; [ -n "$f" ] || die "no licence xml in the Windows Terminal PreinstallKit"
  cp "$f" "$B/payload/wt/license.xml"; rm -rf "$K"
  [ $n -ge 1 ] || die "no x64 dependency packages in the Windows Terminal PreinstallKit"
  local pw; pw="$(cat "$PWFILE")"
  sed -e "s|@PASSWORD@|$pw|g" -e "s|@USER@|$GUEST_USER|g" "$HERE/windows-autounattend.xml.tmpl" >"$B/autounattend.xml"
  cp "$HERE/windows-setup.ps1" "$B/term-win-setup.ps1"
  cp "$KEY.pub" "$B/secrets/authorized_key.pub"
  printf '%s' "$pw" >"$B/secrets/pw.txt"
  printf 'RES_W=%s\nRES_H=%s\n' "$RES_W" "$RES_H" >"$B/secrets/display.txt"
  (umask 077; genisoimage -quiet -udf -J -joliet-long -r -V TERMWIN -o "$MEDIA_ISO" "$B")
  chmod 600 "$MEDIA_ISO"
  rm -rf "$B"
}

cmd_install() {
  if [ "${1:-}" = --finish ]; then [ -f "$D/installed" ] && { log "already installed"; return 0; }; install_finish; return; fi
  if [ -f "$D/installed" ]; then log "already installed ($(cat "$D/installed")); nothing to do"; return 0; fi
  any_term_vm && die "a $NAME VM is running; run 'down' first"
  [ -f "$WIN_ISO" ] || die "Windows ISO not found at $WIN_ISO"
  [ -f "$VIRTIO_ISO" ] || die "virtio ISO not found at $VIRTIO_ISO"
  for b in qemu-system-x86_64 swtpm genisoimage 7z flock python3 ssh-keygen iconv curl; do command -v "$b" >/dev/null || die "missing $b"; done
  [ -e /dev/kvm ] || die "/dev/kvm missing"
  [ -f "$OVMF_CODE" ] && [ -f "$OVMF_VARS_TEMPLATE" ] || die "OVMF Secure Boot firmware missing"
  mkdir -p "$D" "$LOGS"; chmod 700 "$D"
  if [ ! -s "$PWFILE" ]; then
    (umask 077; python3 -c 'import secrets,string; a=string.ascii_letters+string.digits; print("Tw"+"".join(secrets.choice(a) for _ in range(18))+"7x", end="")' >"$PWFILE")
  fi
  chmod 600 "$PWFILE"
  [ -f "$KEY" ] || ssh-keygen -q -t ed25519 -N '' -C "term-win" -f "$KEY"
  chmod 600 "$KEY"
  log "fetching installers into $CACHE"
  fetch_payload
  log "building answer-file media"
  build_media
  log "creating fresh disk, OVMF vars and TPM state"
  rm -rf "$TPMDIR" "$KNOWN"; rm -f "$DISK" "$VARS" "$TPMSOCK"
  qemu-img create -q -f qcow2 "$DISK" 64G
  cp "$OVMF_VARS_TEMPLATE" "$VARS"
  mkdir -p "$TPMDIR"
  launch install
  # the Windows ISO waits for "Press any key to boot from CD"; keep pressing Enter for the first 45 s
  for _ in $(seq 45); do qmp key ret >/dev/null 2>&1 || true; sleep 1; done
  log "Windows Setup running unattended (up to $INSTALL_TIMEOUT s); progress shots: $LOGS/term-win-install-latest.png"
  local t=0
  while vm_running; do
    sleep 30; t=$((t+30))
    if [ $((t % 120)) -eq 0 ]; then qmp screendump "$LOGS/term-win-install-latest.png" >/dev/null 2>&1 || true; log "setup still running ($((t/60)) min)"; fi
    if [ $t -ge "$INSTALL_TIMEOUT" ]; then die "Setup did not finish in time; VM left running for inspection (screenshot/down)"; fi
  done
  log "guest powered off after setup"
  install_finish
}

# verify a finished Setup: boot, check ssh + PowerShell 7 + Windows Terminal, copy the guest log, shut down
install_finish() {
  [ -f "$DISK" ] || die "no disk; run 'install'"
  if vm_running; then die "VM still running (Setup not finished?); wait for it to power off, or 'down' it first"; fi
  log "booting to verify"
  sleep 5
  launch normal
  wait_ssh "$SSH_TIMEOUT" || die "installed VM did not answer ssh; VM left running for inspection"
  gssh 'type C:\ProgramData\term-win\setup.log' >"$LOGS/term-win-guest-setup.log" 2>&1 || true
  # the ssh default shell is pwsh 7 when it is installed (else Windows PowerShell 5.1, which fails the check)
  local v; v="$(gssh '$PSVersionTable.PSVersion.ToString()' 2>/dev/null | tr -d '\r' || true)"
  # start the evaluation period with Microsoft's online activation if Setup could not (best effort)
  gssh 'cscript //nologo C:\Windows\System32\slmgr.vbs /ato' >>"$LOGS/term-win-guest-setup.log" 2>&1 || true
  local w; w="$(gps '(Get-AppxPackage Microsoft.WindowsTerminal).Version' 2>/dev/null | tr -d '\r' || true)"
  log "PowerShell: ${v:-?}  Windows Terminal: ${w:-?}"
  case "$v" in 7.*) ;; *) die "PowerShell 7 not found in guest (see $LOGS/term-win-guest-setup.log); VM left running";; esac
  [ -n "$w" ] || die "Windows Terminal not found in guest; VM left running"
  echo "installed $(date '+%F %T') pwsh=$v wt=$w" >"$D/installed"
  rm -f "$MEDIA_ISO"
  cmd_down
  log "install complete"
}

usage() {
  cat <<EOF
usage: windows.sh <command>
  install [--finish]      unattended install of the term-win VM (once; idempotent);
                          --finish only re-runs the post-Setup verification
  up | down | status      boot headless (waits for ssh, prints "ready") / shut down / show state
  ssh [cmd...]            ssh into the guest as $GUEST_USER (default shell: PowerShell 7)
  scp-to <local> <remote> copy a file into the guest
  desktop <command line>  run a command on the interactive desktop (e.g. 'wt.exe')
  screenshot <out.png>    capture the screen via QMP
  click <x> <y> [button]  mouse click at absolute screen pixels
  type <text>             type text;  key <combo>...  e.g. key ctrl-l ret
EOF
}

cmd="${1:-}"; [ $# -gt 0 ] && shift
case "$cmd" in
  install) cmd_install "$@" ;;
  up) cmd_up ;;
  down) cmd_down ;;
  status) cmd_status ;;
  ssh) cmd_ssh "$@" ;;
  scp-to) cmd_scp_to "$@" ;;
  desktop) cmd_desktop "$@" ;;
  screenshot) cmd_screenshot "$@" ;;
  click) cmd_click "$@" ;;
  type) cmd_type "$@" ;;
  key) cmd_key "$@" ;;
  _run) cmd__run "$@" ;;
  ""|-h|--help|help) usage ;;
  *) usage >&2; exit 2 ;;
esac
