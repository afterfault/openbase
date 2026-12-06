# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only
#
# Installs the openbase CLI on Windows (PowerShell 5.1 or 7):
#
#   irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex
#
# Settings, from the environment: OPENBASE_VERSION (a release tag such as
# v1.2.3; default the latest release), OPENBASE_INSTALL_DIR (default
# %LOCALAPPDATA%\Programs\openbase), OPENBASE_NO_MODIFY_PATH=1 (leave the user
# PATH alone), OPENBASE_DOWNLOAD_BASE (https only; http only on 127.0.0.1 or
# localhost, for tests).
#
# It downloads the zip for this CPU, checks it against SHA256SUMS and installs
# nothing on a mismatch. It never asks for administrator rights. Errors are
# thrown rather than exiting, so a failed install never closes your terminal.

& {
	$ErrorActionPreference = 'Stop'
	$ProgressPreference = 'SilentlyContinue'
	$repo = 'afterfault/openbase'
	function Fail([string]$msg) { throw "openbase install: $msg" }

	# The machine's own architecture, from the system environment: an x64
	# PowerShell emulated on Windows on Arm sees AMD64 in its own
	# PROCESSOR_ARCHITECTURE (and no PROCESSOR_ARCHITEW6432).
	$arch = [Environment]::GetEnvironmentVariable('PROCESSOR_ARCHITECTURE', 'Machine')
	if (-not $arch) { $arch = $env:PROCESSOR_ARCHITEW6432 }
	if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
	switch ($arch) {
		'AMD64' { $arch = 'amd64' }
		'ARM64' { $arch = 'arm64' }
		default { Fail "unsupported CPU $arch (amd64 and arm64 are published)" }
	}

	$version = if ($env:OPENBASE_VERSION) { $env:OPENBASE_VERSION } else { 'latest' }
	# A tag only: anything else (such as ../ segments) could point the archive
	# and its checksums at another repository.
	if ($version -ne 'latest' -and $version -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$') {
		Fail "OPENBASE_VERSION must be a release tag such as v1.2.3 (got '$version')"
	}
	if ($env:OPENBASE_DOWNLOAD_BASE) {
		$base = $env:OPENBASE_DOWNLOAD_BASE.TrimEnd('/')
		if ($base -notmatch '^https://' -and $base -notmatch '^http://(127\.0\.0\.1|localhost)(:[0-9]+)?(/|$)') {
			Fail 'OPENBASE_DOWNLOAD_BASE must be an https:// URL (http:// is allowed only on 127.0.0.1 or localhost)'
		}
	} elseif ($version -eq 'latest') {
		$base = "https://github.com/$repo/releases/latest/download"
	} else {
		$base = "https://github.com/$repo/releases/download/$version"
	}
	# Windows PowerShell 5.1 may default to TLS 1.0.
	[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

	$dir = if ($env:OPENBASE_INSTALL_DIR) { $env:OPENBASE_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\openbase' }
	$asset = "openbase_windows_$arch.zip"
	$tmp = Join-Path ([IO.Path]::GetTempPath()) ('openbase-' + [guid]::NewGuid().ToString('N'))
	New-Item -ItemType Directory -Path $tmp | Out-Null
	try {
		Write-Host "Downloading $asset ($version)"
		try { Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile (Join-Path $tmp $asset) } catch { Fail "could not download $base/$asset" }
		try { Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS" -OutFile (Join-Path $tmp 'SHA256SUMS') } catch { Fail "could not download $base/SHA256SUMS" }
		$want = $null
		foreach ($line in Get-Content (Join-Path $tmp 'SHA256SUMS')) {
			$f = $line -split '\s+', 2
			if ($f.Count -eq 2 -and ($f[1] -eq $asset -or $f[1] -eq "*$asset")) { $want = $f[0].ToLowerInvariant() }
		}
		if (-not $want) { Fail "SHA256SUMS has no entry for $asset" }
		$got = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $tmp $asset)).Hash.ToLowerInvariant()
		if ($got -ne $want) { Fail "checksum mismatch for $asset (expected $want, got $got); nothing was installed" }

		Expand-Archive -LiteralPath (Join-Path $tmp $asset) -DestinationPath (Join-Path $tmp 'x')
		$exe = Join-Path $tmp 'x\openbase.exe'
		if (-not (Test-Path -LiteralPath $exe)) { Fail 'the archive has no openbase.exe' }
		try { New-Item -ItemType Directory -Force -Path $dir | Out-Null } catch { Fail "cannot write to $dir; set OPENBASE_INSTALL_DIR (this script never asks for administrator rights)" }
		$dest = Join-Path $dir 'openbase.exe'
		if (Test-Path -LiteralPath $dest) {
			# A running openbase.exe (an MCP bridge, a tunnel) cannot be
			# overwritten, but it can be renamed out of the way.
			$old = "$dest.old"
			Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
			Move-Item -LiteralPath $dest -Destination $old -Force
			Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
		}
		Move-Item -LiteralPath $exe -Destination $dest
		Write-Host "Installed $(& $dest version) to $dest"

		$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
		$parts = @($userPath -split ';' | Where-Object { $_ })
		if ($parts -notcontains $dir) {
			if ($env:OPENBASE_NO_MODIFY_PATH -eq '1') {
				Write-Host "Add $dir to your PATH to run openbase from anywhere."
			} else {
				[Environment]::SetEnvironmentVariable('Path', (($parts + $dir) -join ';'), 'User')
				Write-Host "Added $dir to your user PATH (new terminals pick it up)."
			}
		}
		if (($env:Path -split ';') -notcontains $dir) { $env:Path = "$env:Path;$dir" }
		Write-Host 'Next: openbase connect claude-code --local (a Chrome on this machine, no server), or openbase up (needs Docker Desktop) and then openbase connect claude-code'
	} finally {
		Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
	}
}
