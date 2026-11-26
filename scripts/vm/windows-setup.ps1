# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# term-win guest setup: runs once from FirstLogonCommands as the autologged-on admin (obterm).
# Installs virtio drivers, OpenSSH Server (key auth), PowerShell 7, Windows Terminal, sets
# defaults, disables sleep/lock, sets the display mode, then powers the VM off.
param([Parameter(Mandatory = $true)][string]$Media)
$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
$Media = $Media.TrimEnd('\')
$base = 'C:\ProgramData\term-win'
New-Item -ItemType Directory -Force -Path $base | Out-Null
Start-Transcript -Path "$base\setup.log" -Append | Out-Null
function Step($m) { Write-Host ("[{0}] {1}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $m) }
function Set-Reg($path, $name, $value, $type = 'DWord') {
  if (-not (Test-Path $path)) { New-Item -Path $path -Force | Out-Null }
  New-ItemProperty -Path $path -Name $name -Value $value -PropertyType $type -Force | Out-Null
}

try {
  Step "media at $Media"

  # 1. virtio drivers (net/storage already injected by Setup; this adds display, balloon, serial)
  $virtio = Get-PSDrive -PSProvider FileSystem | Where-Object { Test-Path (Join-Path $_.Root 'NetKVM\w11\amd64') } | Select-Object -First 1
  if ($virtio) {
    foreach ($d in 'NetKVM', 'viostor', 'viogpudo', 'Balloon', 'vioserial') {
      $p = Join-Path $virtio.Root "$d\w11\amd64"
      if (Test-Path $p) { Step "driver $d"; pnputil.exe /add-driver "$p\*.inf" /install | Out-Host }
    }
  } else { Step 'WARN: virtio-win media not found' }

  # 2. never sleep, lock or start a screensaver
  Step 'power and lock settings'
  foreach ($s in 'monitor-timeout-ac', 'monitor-timeout-dc', 'standby-timeout-ac', 'standby-timeout-dc', 'hibernate-timeout-ac', 'disk-timeout-ac') { powercfg.exe /change $s 0 }
  powercfg.exe /hibernate off
  powercfg.exe /setacvalueindex SCHEME_CURRENT SUB_NONE CONSOLELOCK 0
  powercfg.exe /setactive SCHEME_CURRENT
  Set-Reg 'HKCU:\Control Panel\Desktop' 'ScreenSaveActive' '0' 'String'
  Set-Reg 'HKCU:\Control Panel\Desktop' 'ScreenSaverIsSecure' '0' 'String'
  Set-Reg 'HKCU:\Control Panel\Desktop' 'ScreenSaveTimeOut' '0' 'String'
  Set-Reg 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\Control Panel\Desktop' 'ScreenSaveActive' '0' 'String'
  Set-Reg 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\Personalization' 'NoLockScreen' 1
  Set-Reg 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System' 'InactivityTimeoutSecs' 0
  Set-Reg 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU' 'NoAutoRebootWithLoggedOnUsers' 1
  Set-Reg 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\CloudContent' 'DisableWindowsConsumerFeatures' 1

  # 3. permanent autologon for obterm
  Step 'autologon'
  $pw = (Get-Content -Raw "$Media\secrets\pw.txt").Trim()
  Set-LocalUser -Name 'obterm' -PasswordNeverExpires $true
  $wl = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
  Set-Reg $wl 'AutoAdminLogon' '1' 'String'
  Set-Reg $wl 'DefaultUserName' 'obterm' 'String'
  Set-Reg $wl 'DefaultDomainName' $env:COMPUTERNAME 'String'
  Set-Reg $wl 'DefaultPassword' $pw 'String'
  Remove-ItemProperty -Path $wl -Name 'AutoLogonCount' -ErrorAction SilentlyContinue
  Set-Reg 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\PasswordLess\Device' 'DevicePasswordLessBuildVersion' 0
  Remove-Variable pw

  # 4. PowerShell 7
  Step 'PowerShell 7 MSI'
  $p = Start-Process msiexec.exe -Wait -PassThru -ArgumentList @('/i', "`"$Media\payload\pwsh.msi`"", '/qn', '/norestart',
      'ADD_PATH=1', 'REGISTER_MANIFEST=1', 'USE_MU=0', 'ENABLE_MU=0', 'ENABLE_PSREMOTING=0',
      'ADD_EXPLORER_CONTEXT_MENU_OPENPOWERSHELL=0', 'ADD_FILE_CONTEXT_MENU_RUNPOWERSHELL=0')
  Step "pwsh msiexec exit $($p.ExitCode)"
  $pwsh = 'C:\Program Files\PowerShell\7\pwsh.exe'

  # 5. OpenSSH Server: Windows capability first, the Win32-OpenSSH MSI if that cannot download
  Step 'OpenSSH capability'
  $capName = 'OpenSSH.Server~~~~0.0.1.0'
  $job = Start-Job -ScriptBlock { param($n) Add-WindowsCapability -Online -Name $n } -ArgumentList $capName
  if (Wait-Job $job -Timeout 1200) { Receive-Job $job -ErrorAction Continue | Out-Host } else { Step 'capability timed out'; Stop-Job $job }
  $state = (Get-WindowsCapability -Online -Name $capName -ErrorAction SilentlyContinue).State
  Step "capability state: $state"
  if ("$state" -ne 'Installed' -or -not (Get-Service sshd -ErrorAction SilentlyContinue)) {
    Step 'OpenSSH MSI fallback'
    $p = Start-Process msiexec.exe -Wait -PassThru -ArgumentList @('/i', "`"$Media\payload\openssh.msi`"", '/qn', '/norestart')
    Step "openssh msiexec exit $($p.ExitCode)"
  }
  Set-Service -Name sshd -StartupType Automatic
  Start-Service sshd
  if (Get-NetFirewallRule -Name 'OpenSSH-Server-In-TCP' -ErrorAction SilentlyContinue) {
    Set-NetFirewallRule -Name 'OpenSSH-Server-In-TCP' -Enabled True -Profile Any
  } else {
    New-NetFirewallRule -Name 'OpenSSH-Server-In-TCP' -DisplayName 'OpenSSH Server (sshd)' -Enabled True -Direction Inbound -Protocol TCP -Action Allow -LocalPort 22 -Profile Any | Out-Null
  }
  New-Item -ItemType Directory -Force -Path 'C:\ProgramData\ssh' | Out-Null
  $ak = 'C:\ProgramData\ssh\administrators_authorized_keys'
  Copy-Item "$Media\secrets\authorized_key.pub" $ak -Force
  icacls.exe $ak /inheritance:r /grant '*S-1-5-32-544:F' /grant '*S-1-5-18:F' | Out-Host
  $shell = if (Test-Path $pwsh) { $pwsh } else { "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" }
  Set-Reg 'HKLM:\SOFTWARE\OpenSSH' 'DefaultShell' $shell 'String'
  Restart-Service sshd
  Step "sshd: $((Get-Service sshd).Status), default shell $shell"

  # 6. Windows Terminal (latest stable from GitHub, with its PreinstallKit dependencies)
  Step 'Windows Terminal'
  $wt = "$Media\payload\wt"
  $deps = @(Get-ChildItem $wt -Filter '*.appx' | ForEach-Object FullName)
  try {
    Add-AppxProvisionedPackage -Online -PackagePath "$wt\wt.msixbundle" -DependencyPackagePath $deps -LicensePath "$wt\license.xml" -ErrorAction Stop | Out-Host
  } catch { Step "provision failed: $_" }
  try {
    Add-AppxPackage -Path "$wt\wt.msixbundle" -DependencyPath $deps -ForceApplicationShutdown -ErrorAction Stop
  } catch { Step "Add-AppxPackage failed: $_" }
  Get-AppxPackage Microsoft.WindowsTerminal | Format-Table Name, Version | Out-Host

  # Windows Terminal as the default terminal app (stable package delegation GUIDs)
  Set-Reg 'HKCU:\Console\%%Startup' 'DelegationConsole' '{2EACA947-7F5F-4CFA-BA87-8F7FBEEFBE69}' 'String'
  Set-Reg 'HKCU:\Console\%%Startup' 'DelegationTerminal' '{E12CFF52-A866-4C77-9A90-F570A7AA2C6B}' 'String'

  # PowerShell 7 as the default Windows Terminal profile
  $pwshGuid = '{574e775e-4f2a-5b96-ac1e-a2962a402336}'
  $ls = "$env:LOCALAPPDATA\Packages\Microsoft.WindowsTerminal_8wekyb3d8bbwe\LocalState"
  New-Item -ItemType Directory -Force -Path $ls | Out-Null
  $sj = Join-Path $ls 'settings.json'
  if (Test-Path $sj) {
    $txt = [IO.File]::ReadAllText($sj) -replace '"defaultProfile"\s*:\s*"[^"]*"', ('"defaultProfile": "' + $pwshGuid + '"')
  } else {
    $txt = '{ "$schema": "https://aka.ms/terminal-profiles-schema", "defaultProfile": "' + $pwshGuid + '", "profiles": { "defaults": {}, "list": [] } }'
  }
  [IO.File]::WriteAllText($sj, $txt)

  # 7. display mode
  $want = @{}; Get-Content "$Media\secrets\display.txt" | ForEach-Object { $k, $v = $_ -split '=', 2; $want[$k] = [int]$v }
  Start-Sleep -Seconds 10
  Add-Type -TypeDefinition @"
using System; using System.Runtime.InteropServices;
public class TermRes {
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Ansi)]
  public struct DEVMODE {
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 32)] public string dmDeviceName;
    public short dmSpecVersion; public short dmDriverVersion; public short dmSize; public short dmDriverExtra; public int dmFields;
    public int dmPositionX; public int dmPositionY; public int dmDisplayOrientation; public int dmDisplayFixedOutput;
    public short dmColor; public short dmDuplex; public short dmYResolution; public short dmTTOption; public short dmCollate;
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 32)] public string dmFormName;
    public short dmLogPixels; public int dmBitsPerPel; public int dmPelsWidth; public int dmPelsHeight; public int dmDisplayFlags; public int dmDisplayFrequency;
    public int dmICMMethod; public int dmICMIntent; public int dmMediaType; public int dmDitherType; public int dmReserved1; public int dmReserved2; public int dmPanningWidth; public int dmPanningHeight;
  }
  [DllImport("user32.dll")] public static extern int EnumDisplaySettings(string d, int m, ref DEVMODE dm);
  [DllImport("user32.dll")] public static extern int ChangeDisplaySettings(ref DEVMODE dm, int flags);
  public static string Current() { DEVMODE dm = new DEVMODE(); dm.dmSize = (short)Marshal.SizeOf(typeof(DEVMODE)); EnumDisplaySettings(null, -1, ref dm); return dm.dmPelsWidth + "x" + dm.dmPelsHeight; }
  public static int Set(int w, int h) {
    DEVMODE dm = new DEVMODE(); dm.dmSize = (short)Marshal.SizeOf(typeof(DEVMODE));
    if (EnumDisplaySettings(null, -1, ref dm) == 0) return -100;
    dm.dmPelsWidth = w; dm.dmPelsHeight = h; dm.dmFields = 0x80000 | 0x100000;
    return ChangeDisplaySettings(ref dm, 1);
  }
}
"@
  Step "display before: $([TermRes]::Current())"
  foreach ($m in @(@($want.RES_W, $want.RES_H), @(1600, 900), @(1680, 1050), @(1440, 900), @(1280, 800))) {
    $r = [TermRes]::Set($m[0], $m[1]); Step "set $($m[0])x$($m[1]) -> $r"
    if ($r -eq 0) { break }
  }
  Step "display after: $([TermRes]::Current())"
  # 8. start the 90-day evaluation with Microsoft's own online activation (no key changes)
  Step 'activation'
  cscript.exe //nologo "$env:SystemRoot\System32\slmgr.vbs" /ato | Out-Host
  Step 'TERM-SETUP-DONE'
} catch {
  Step "FAILED: $_"
} finally {
  Stop-Transcript | Out-Null
  shutdown.exe /s /t 20 /f /c 'term-win setup finished'
}
