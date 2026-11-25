# term-win: Windows 11 test VM

`windows.sh` builds and drives a Windows 11 Enterprise **evaluation** VM ("term-win") under KVM/qemu
for the term track. It uses Microsoft's free evaluation ISO (no activation changes, no third-party
images) and Fedora's virtio-win drivers. TPM 2.0 comes from swtpm and Secure Boot from OVMF, so no
hardware-check bypass is used.

Paths below use the default data volume; set `TERM_VM_VOLUME` to use another one.

## Requirements (host)
qemu-system-x86 (8.x), OVMF (`OVMF_CODE_4M.ms.fd`), swtpm + swtpm-tools, genisoimage, p7zip (7z),
imagemagick (fallback for PPM screenshots), python3, openssh-client, curl, flock, /dev/kvm.
Media: `/mnt/volume_blr1_1795277818626/vms/win11-eval.iso` (go.microsoft.com/fwlink/?linkid=2289031)
and `/mnt/volume_blr1_1795277818626/vms/virtio-win.iso`.

## Commands
```
scripts/vm/windows.sh install             # once, fully unattended (30-90 min; ~3 h on a loaded host); idempotent
scripts/vm/windows.sh install --finish    # only the post-Setup check, if Setup outlived the install timeout
scripts/vm/windows.sh up                  # boot headless, wait for ssh, print "ready"
scripts/vm/windows.sh ssh '$PSVersionTable.PSVersion'     # the ssh shell is already PowerShell 7
scripts/vm/windows.sh scp-to ./x.exe 'C:/Users/obterm/x.exe'
scripts/vm/windows.sh desktop 'wt.exe -w new pwsh -NoExit -Command Get-Date'   # shows on the visible desktop
scripts/vm/windows.sh screenshot /path/out.png
scripts/vm/windows.sh click 800 450 [left|right|middle]   # absolute screen pixels
scripts/vm/windows.sh type 'echo hello'
scripts/vm/windows.sh key ret            # qemu key names joined by "-": ctrl-l, alt-f4, win-r, ctrl-shift-t
scripts/vm/windows.sh status
scripts/vm/windows.sh down                # graceful shutdown, releases the lock
```
The ssh command line is run by PowerShell 7, so `$` expressions are expanded there first: a nested
`pwsh -c $X` receives X's value, not the expression. Single-quote nested commands:
`windows.sh ssh "pwsh -c '\$PSVersionTable.PSVersion'"`.

Setup also runs Microsoft's own online activation of the evaluation (`slmgr /ato`), which starts the
90-day evaluation period; nothing else touches licensing. After 90 days, reinstall.

The guest user is `obterm` (local admin, autologon). ssh uses key auth only; the default ssh shell is
PowerShell 7. Windows Terminal (latest stable from github.com/microsoft/terminal) is the default terminal
app with PowerShell 7 as its default profile. The display is 1600x900; sleep, lock and screensaver are off.

## Where files live
- VM: `/mnt/volume_blr1_1795277818626/vms/term-win/`: `disk.qcow2` (64 GB qcow2), `OVMF_VARS.fd`,
  `id_ed25519` (+`.pub`, the dedicated ssh key), `password` (mode 600, never
  printed), `known_hosts`, `qmp.sock`, `cache/` (downloaded installers), `installed` (marker).
- swtpm state, socket and log: `/var/lib/swtpm/term-win/` (a few KB; Ubuntu's AppArmor profile for swtpm
  only allows paths like that).
- Logs: `/mnt/volume_blr1_1795277818626/ob-logs-term/`: `term-win-qemu.log`, `term-win-install.log`,
  `term-win-guest-setup.log` (copy of `C:\ProgramData\term-win\setup.log`), `term-win-install-latest.png`.
- Templates: `windows-autounattend.xml.tmpl` (answer file), `windows-setup.ps1` (first-logon setup),
  `windows-qmp.py` (QMP client for screenshots and input).

## Limits and networking
- 4 GB RAM, 4 vCPU, `-enable-kvm -cpu host`, virtio disk/net/gpu, usb-tablet.
- qemu user-mode networking: ssh on `127.0.0.1:18422`, VNC on `127.0.0.1:18410`. The guest reaches
  the host as `10.0.2.2` (e.g. an OpenBase server on the host's 18400-18499 ports).
- One term VM at a time. qemu runs under `flock /mnt/volume_blr1_1795277818626/openbase-docker.lock`
  (shared with other integration tests), so `up` may wait for the lock; `down` releases it.
  Leave the VM down when you are not using it.
