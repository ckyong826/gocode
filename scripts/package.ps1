# Build a native amd64 candidate. Run from a clean Git checkout with Go and
# PowerShell 7 installed. Never publish a tag or GitHub release here.
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [Parameter(Mandatory = $true)][string]$OutputDirectory,
    [Parameter(Mandatory = $true)][string]$ExpectedRevision
)
$ErrorActionPreference = "Stop"
if ($Version -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$' -or $ExpectedRevision -notmatch '^[0-9a-f]{40}$') {
    throw "Invalid version or Git revision"
}
$repo = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$output = [IO.Path]::GetFullPath($OutputDirectory)
if (Test-Path -LiteralPath $output) { throw "Output directory must be new" }
$stage = Join-Path ([IO.Path]::GetTempPath()) ("gocode-build-" + [guid]::NewGuid().ToString("N"))
$oldEnv = @{}
foreach ($key in @("CGO_ENABLED","GOARCH","GOOS","GOCODE_HOME","OPENAI_API_KEY","DEEPSEEK_API_KEY","GOCODE_PROVIDER","GOCODE_MODEL")) {
    $oldEnv[$key] = [Environment]::GetEnvironmentVariable($key, "Process")
}
Push-Location $repo
try {
    $requiredGo = "go" + (Get-Content -LiteralPath (Join-Path $repo ".go-version") -Raw).Trim()
    $actualGo = (go env GOVERSION).Trim()
    if ($LASTEXITCODE -ne 0 -or $actualGo -cne $requiredGo) { throw "Packaging requires $requiredGo, got $actualGo" }
    $revision = (git rev-parse HEAD).Trim()
    if ($LASTEXITCODE -ne 0 -or $revision -ne $ExpectedRevision) { throw "Checkout revision mismatch" }
    $dirty = git status --porcelain
    if ($LASTEXITCODE -ne 0 -or $dirty) { throw "Build requires a clean checkout: $dirty" }
    $os = if ($IsWindows) { "windows" } elseif ($IsLinux) { "linux" } else { throw "Unsupported packaging host" }
    $env:CGO_ENABLED = "0"
    $env:GOARCH = "amd64"
    $env:GOOS = $os
    $name = "gocode-$Version-$os-amd64"
    $exe = if ($IsWindows) { "gocode.exe" } else { "gocode" }
    $root = Join-Path $stage $name
    New-Item -ItemType Directory -Path $root -Force | Out-Null
    go build -mod=readonly -trimpath -buildvcs=true -ldflags "-X main.releaseVersion=$Version" -o (Join-Path $root $exe) ./cmd/gocode
    if ($LASTEXITCODE -ne 0) { throw "Go build failed" }
    Copy-Item -LiteralPath (Join-Path $repo "README.md"), (Join-Path $repo "LICENSE"), (Join-Path $repo "docs/release-notes-v0.1.0.md") -Destination $root
    & (Join-Path $repo "scripts/third-party-notices.ps1") -Destination (Join-Path $root "third-party")
    New-Item -ItemType Directory -Path $output | Out-Null
    if ($IsWindows) {
        $archive = Join-Path $output "$name.zip"
        Compress-Archive -LiteralPath $root -DestinationPath $archive
    } else {
        $archive = Join-Path $output "$name.tar.gz"
        tar -czf $archive -C $stage $name
        if ($LASTEXITCODE -ne 0) { throw "Archive creation failed" }
    }
    $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant()
    "$hash  $([IO.Path]::GetFileName($archive))" | Set-Content -Encoding ascii -LiteralPath "$archive.sha256"
    $install = Join-Path $stage "extracted distribution"
    New-Item -ItemType Directory -Path $install | Out-Null
    if ($IsWindows) {
        Expand-Archive -LiteralPath $archive -DestinationPath $install
    } else {
        tar -xzf $archive -C $install
        if ($LASTEXITCODE -ne 0) { throw "Archive extraction failed" }
    }
    $extracted = Join-Path $install $name
    foreach ($required in @("LICENSE", "third-party/README.txt", "third-party/go/LICENSE")) {
        if (-not (Test-Path -LiteralPath (Join-Path $extracted $required) -PathType Leaf)) { throw "Missing packaged notice: $required" }
    }
    $installed = Join-Path $extracted $exe
    $env:GOCODE_HOME = Join-Path $stage "clean-home"
    foreach ($key in @("OPENAI_API_KEY","DEEPSEEK_API_KEY","GOCODE_PROVIDER","GOCODE_MODEL")) {
        [Environment]::SetEnvironmentVariable($key, $null, "Process")
    }
    $identity = & $installed --version
    if ($LASTEXITCODE -ne 0 -or $identity -ne "gocode $Version (commit $ExpectedRevision)") { throw "Unexpected installed binary identity: $identity" }
    Write-Host $identity
    $help = & $installed --help 2>&1
    if ($LASTEXITCODE -ne 0 -or ($help -join "`n") -notmatch 'Usage: gocode') { throw "Installed binary help failed" }
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant() -ne $hash) { throw "Archive checksum mismatch" }
    Write-Host "Verified extracted distribution and SHA-256: $archive"
} finally {
    Pop-Location
    foreach ($key in $oldEnv.Keys) { [Environment]::SetEnvironmentVariable($key, $oldEnv[$key], "Process") }
    if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force }
}
