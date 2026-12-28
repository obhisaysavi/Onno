<#
.SYNOPSIS
  Onno one-command installer for Windows (amd64 / arm64).
.DESCRIPTION
  Downloads SHA256SUMS and the Windows Onno binary, verifies the exact SHA-256
  checksum before installing, clears Mark-of-the-Web, and optionally installs
  WinFsp (under its FLOSS exception) for `onno mount`.
#>
[CmdletBinding()]
param(
    [string]$Version = "latest",
    [string]$ReleaseUrl = "",
    [string]$InstallDir = "",
    [ValidateSet("", "amd64", "arm64")]
    [string]$Arch = "",
    [switch]$WithMountDeps,
    [switch]$InstallService,
    [switch]$NoPathUpdate
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    $InstallDir = Join-Path $env:LOCALAPPDATA "Programs\onno"
}

if ([string]::IsNullOrWhiteSpace($Arch)) {
    $procArch = $env:PROCESSOR_ARCHITECTURE
    if ($procArch -eq "ARM64") {
        $Arch = "arm64"
    } else {
        $Arch = "amd64"
    }
}

if ([string]::IsNullOrWhiteSpace($ReleaseUrl)) {
    if ($Version -eq "latest") {
        $ReleaseUrl = "https://github.com/obhisaysavi/Onno/releases/latest/download"
    } else {
        $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
        $ReleaseUrl = "https://github.com/obhisaysavi/Onno/releases/download/$tag"
    }
}

$asset = "onno-windows-$Arch.exe"
$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("onno-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

function Get-ReleaseArtifact {
    param([string]$BaseUrl, [string]$Name, [string]$OutFile)
    if ($BaseUrl -match '^https?://') {
        $uri = $BaseUrl.TrimEnd('/') + "/" + $Name
        Invoke-WebRequest -Uri $uri -OutFile $OutFile -UseBasicParsing
    } elseif ($BaseUrl -match '^file://') {
        $uri = [System.Uri]($BaseUrl.TrimEnd('/') + "/" + $Name)
        Copy-Item -LiteralPath $uri.LocalPath -Destination $OutFile -Force
    } else {
        $src = Join-Path $BaseUrl $Name
        Copy-Item -LiteralPath $src -Destination $OutFile -Force
    }
}

try {
    $sumsPath = Join-Path $tmpDir "SHA256SUMS"
    $binTmpPath = Join-Path $tmpDir $asset

    Write-Host "Fetching SHA256SUMS and $asset..."
    Get-ReleaseArtifact -BaseUrl $ReleaseUrl -Name "SHA256SUMS" -OutFile $sumsPath
    Get-ReleaseArtifact -BaseUrl $ReleaseUrl -Name $asset -OutFile $binTmpPath

    $expected = $null
    foreach ($line in Get-Content -LiteralPath $sumsPath) {
        $trimmed = $line.Trim()
        if ([string]::IsNullOrWhiteSpace($trimmed) -or $trimmed.StartsWith("#")) {
            continue
        }
        $parts = $trimmed -split '\s+'
        if ($parts.Length -ge 2) {
            $name = $parts[1].TrimStart('*')
            if ($name -eq $asset) {
                $expected = $parts[0].ToLowerInvariant()
                break
            }
        }
    }

    if ([string]::IsNullOrWhiteSpace($expected)) {
        throw "Asset '$asset' not found in SHA256SUMS."
    }

    $actual = (Get-FileHash -LiteralPath $binTmpPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected) {
        throw "SHA-256 checksum mismatch for ${asset}: expected $expected, got $actual"
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $targetExe = Join-Path $InstallDir "onno.exe"
    $oldExe = $targetExe + ".old"
    if (Test-Path -LiteralPath $oldExe) {
        Remove-Item -LiteralPath $oldExe -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path -LiteralPath $targetExe) {
        Move-Item -LiteralPath $targetExe -Destination $oldExe -Force
    }
    try {
        Move-Item -LiteralPath $binTmpPath -Destination $targetExe -Force
    } catch {
        if (Test-Path -LiteralPath $oldExe) {
            Move-Item -LiteralPath $oldExe -Destination $targetExe -Force
        }
        throw
    }
    if (Test-Path -LiteralPath $oldExe) {
        Remove-Item -LiteralPath $oldExe -Force -ErrorAction SilentlyContinue
    }

    Unblock-File -LiteralPath $targetExe -ErrorAction SilentlyContinue
    Write-Host "Installed Onno to $targetExe (SHA-256 verified: $actual)."

    if (-not $NoPathUpdate) {
        $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
        $entries = @()
        if (-not [string]::IsNullOrWhiteSpace($userPath)) {
            $entries = $userPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
        }
        if ($entries -notcontains $InstallDir) {
            $newPath = ($entries + $InstallDir) -join ';'
            [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
            Write-Host "Added $InstallDir to user PATH. Restart your terminal to use 'onno'."
        }
    }

    if ($WithMountDeps) {
        Write-Host "Installing WinFsp (used under its FLOSS exception for 'onno mount')..."
        if (Get-Command winget -ErrorAction SilentlyContinue) {
            & winget install -e --id WinFsp.WinFsp
        } else {
            Write-Host "winget not found. Download WinFsp from https://winfsp.dev/rel/ to enable 'onno mount'."
        }
    }

    if ($InstallService) {
        Write-Host "Registering Onno background hub service (survives reboot)..."
        & $targetExe hub install-service --listen 127.0.0.1:8443 --local-http
    }

    Write-Host "Note: Onno provides eventual file-level sync (not POSIX file locking or live database hosting)."
} finally {
    if (Test-Path -LiteralPath $tmpDir) {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
