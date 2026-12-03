# Windows PowerShell 5.1+ / PowerShell 7. Install without administrator rights.
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$InstallDirectory = (Join-Path $env:LOCALAPPDATA "GoCode\bin"),
    [string]$ReleaseDirectory = "",
    [switch]$NoPath,
    [switch]$OnlyNewer
)
$ErrorActionPreference = "Stop"
if ($Version -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$') { throw "Invalid release version" }
if ($env:OS -ne "Windows_NT" -or $env:PROCESSOR_ARCHITECTURE -ne "AMD64") { throw "Windows amd64 (64-bit PowerShell) required" }
$dest = [IO.Path]::GetFullPath($InstallDirectory)
$work = Join-Path ([IO.Path]::GetTempPath()) ("gocode-install-" + [guid]::NewGuid().ToString("N"))
$staged = $null
$lock = $null
$stablePattern = '^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$'
if ($OnlyNewer -and $Version -cnotmatch $stablePattern) { throw "Automatic updates require a stable release" }
try {
    New-Item -ItemType Directory -Path $work | Out-Null
    $name = "gocode-$Version-windows-amd64"
    $archive = "$name.zip"
    $zip = Join-Path $work $archive
    $checksum = "$zip.sha256"
    if ($ReleaseDirectory) {
        Copy-Item -LiteralPath (Join-Path $ReleaseDirectory $archive) -Destination $zip
        Copy-Item -LiteralPath (Join-Path $ReleaseDirectory "$archive.sha256") -Destination $checksum
    } else {
        $base = "https://github.com/ckyong826/gocode/releases/download/$Version"
        Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile $zip -TimeoutSec 120
        Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive.sha256" -OutFile $checksum -TimeoutSec 30
    }
    $line = (Get-Content -LiteralPath $checksum -Raw).Trim()
    $parts = $line -split '\s+'
    if ($parts.Count -ne 2 -or $parts[0] -notmatch '^[a-fA-F0-9]{64}$' -or $parts[1] -cne $archive -or
        (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash -ne $parts[0]) {
        throw "Release checksum mismatch; installation aborted"
    }
    New-Item -ItemType Directory -Path $dest -Force | Out-Null
    $staged = Join-Path $dest (".gocode-install-" + [guid]::NewGuid().ToString("N") + ".exe")
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $reader = [IO.Compression.ZipFile]::OpenRead($zip)
    try {
        $entries = @($reader.Entries | Where-Object { $_.FullName.Replace('\','/') -ceq "$name/gocode.exe" })
        if ($entries.Count -ne 1) { throw "Expected exactly one executable" }
        $source = $entries[0].Open()
        try {
            $target = [IO.File]::Open($staged, [IO.FileMode]::CreateNew)
            try { $source.CopyTo($target) } finally { $target.Dispose() }
        } finally { $source.Dispose() }
    } finally { $reader.Dispose() }
    $identity = & $staged --version
    if ($LASTEXITCODE -ne 0 -or $identity -notlike "gocode $Version (commit *" -or $identity -match 'dirty|unknown') { throw "Unexpected binary version: $identity" }
    # Persistent lock file; the OS releases the exclusive handle on exit.
    try {
        $lock = [IO.File]::Open((Join-Path $dest ".gocode-install.lock"), [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)
    } catch {
        throw "Cannot acquire GoCode installation lock; retry later"
    }
    $installed = Join-Path $dest "gocode.exe"
    if ($OnlyNewer) {
        if (-not [IO.File]::Exists($installed) -or ((Get-Item -LiteralPath $installed).Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "No regular installed binary; reinstall manually"
        }
        $current = & $installed --version
        if ($LASTEXITCODE -ne 0 -or $current -cnotmatch '^gocode (v[^ ]+) \(commit [0-9a-f]{40}\)$') {
            throw "Cannot determine installed stable version; reinstall manually"
        }
        $current = $Matches[1]
        if ($current -cnotmatch $stablePattern) { throw "Installed version is not stable; reinstall manually" }
        if ([version]($Version.Substring(1)) -le [version]($current.Substring(1))) {
            Write-Host "Already on $current (same or newer than $Version)."
            return
        }
    }
    if ([IO.File]::Exists($installed)) {
        # Windows may lock a running executable against replacement. If
        # renaming it is permitted, retain the old image until the new
        # verified image has been moved into place. Never delete it first.
        try {
            [IO.File]::Replace($staged, $installed, $null)
        } catch {
            $backup = Join-Path $dest (".gocode-previous-" + [guid]::NewGuid().ToString("N") + ".exe")
            [IO.File]::Move($installed, $backup)
            try {
                [IO.File]::Move($staged, $installed)
            } catch {
                try { [IO.File]::Move($backup, $installed) }
                catch { throw "Restore the previous executable from $backup before retrying" }
                throw
            }
            try { [IO.File]::Delete($backup) }
            catch { Write-Host "Previous running image retained at $backup; remove after GoCode exits." }
        }
    } else {
        [IO.File]::Move($staged, $installed)
    }
    $staged = $null
    if (-not $NoPath) {
        $path = [Environment]::GetEnvironmentVariable("Path", "User")
        if (($path -split ';') -notcontains $dest) {
            $updated = if ([string]::IsNullOrWhiteSpace($path)) { $dest } else { $path.TrimEnd(';') + ";" + $dest }
            [Environment]::SetEnvironmentVariable("Path", $updated, "User")
        }
        if (($env:Path -split ';') -notcontains $dest) { $env:Path += ";" + $dest }
    }
    Write-Host "Installed $identity to $installed"
    Write-Host "Run: gocode --version"
} finally {
    if ($lock) { $lock.Dispose() }
    if ($staged -and (Test-Path -LiteralPath $staged)) { Remove-Item -LiteralPath $staged -Force }
    if (Test-Path -LiteralPath $work) { Remove-Item -LiteralPath $work -Recurse -Force }
}
