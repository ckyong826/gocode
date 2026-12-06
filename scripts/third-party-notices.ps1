# Run in the same environment as the binary build, after module verification.
# Retain upstream texts verbatim, including nested notices, not guessed SPDX IDs.
param(
    [Parameter(Mandatory = $true)][string]$Destination
)
$ErrorActionPreference = "Stop"
New-Item -ItemType Directory -Path $Destination | Out-Null
$manifest = [System.Collections.Generic.List[string]]::new()
$manifest.Add("Third-party notices for this GoCode binary")
$manifest.Add("Original license and notice files are preserved under numbered directories.")
$manifest.Add("The listed dependencies are determined by go list -deps for the binary's target platform.")
$manifest.Add("")
$format = '{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}{{end}}{{end}}'
$modules = @(go list -mod=readonly -deps -f $format ./cmd/gocode)
if ($LASTEXITCODE -ne 0) { throw "Cannot enumerate binary dependencies" }
$modules = @($modules | Where-Object { $_ } | Sort-Object -Unique)
if ($modules.Count -eq 0) { throw "No binary dependencies found" }

function Copy-Notices([string]$Source, [string]$Target, [switch]$RootOnly) {
    $files = if ($RootOnly) {
        @(Get-ChildItem -LiteralPath $Source -File -Force)
    } else {
        @(Get-ChildItem -LiteralPath $Source -File -Force -Recurse)
    }
    $files = @($files | Where-Object { $_.Name -match '^(LICENSE|LICENCE|COPYING|COPYRIGHT|NOTICE|PATENTS|AUTHORS)([._-].*)?$' })
    foreach ($file in $files) {
        $relative = [IO.Path]::GetRelativePath($Source, $file.FullName)
        $output = Join-Path $Target $relative
        New-Item -ItemType Directory -Path (Split-Path -Parent $output) -Force | Out-Null
        Copy-Item -LiteralPath $file.FullName -Destination $output
    }
    return $files.Count
}

$i = 0
foreach ($module in $modules) {
    $fields = $module.Split('|', 3)
    if ($fields.Count -ne 3 -or -not $fields[1] -or -not (Test-Path -LiteralPath $fields[2] -PathType Container)) {
        throw "Invalid module metadata for notice collection"
    }
    $i++
    $folder = "{0:D3}" -f $i
    $target = Join-Path $Destination $folder
    New-Item -ItemType Directory -Path $target -Force | Out-Null
    $count = Copy-Notices $fields[2] $target
    if ($count -lt 1) {
        # The v0.0.1 tag predates the upstream MIT LICENSE commit. The
        # upstream history confirms that the only intervening change is the
        # addition of this license file; preserve its exact text and provenance.
        if ($fields[0] -ceq "github.com/mattn/go-localereader" -and $fields[1] -ceq "v0.0.1") {
            $override = Join-Path $PSScriptRoot "../third_party/licenses/mattn-go-localereader-v0.0.1/LICENSE"
            if (-not (Test-Path -LiteralPath $override -PathType Leaf)) { throw "Missing reviewed license override: $($fields[0])@$($fields[1])" }
            Copy-Item -LiteralPath $override -Destination (Join-Path $target "LICENSE")
            $count = 1
            $manifest.Add("$folder : $($fields[0])@$($fields[1]) — MIT; original upstream LICENSE added in commit 2491eb6c1c75720122ef321ed7acc3a8d9de95b1 (source code unchanged since v0.0.1)")
        } else {
            throw "Missing upstream notices: $($fields[0])@$($fields[1]); add a reviewed, provenance-documented override or resolve upstream metadata"
        }
    } else {
        $manifest.Add("$folder : $($fields[0])@$($fields[1]) ($count files)")
    }
}
$goRoot = (go env GOROOT).Trim()
if ($LASTEXITCODE -ne 0) { throw "Cannot locate Go standard library" }
$goTarget = Join-Path $Destination "go"
$goCount = Copy-Notices $goRoot $goTarget -RootOnly
if (-not (Test-Path -LiteralPath (Join-Path $goTarget "LICENSE"))) { throw "Missing Go license" }
$vendor = Join-Path $goRoot "src/vendor"
if (Test-Path -LiteralPath $vendor -PathType Container) {
    $goCount += Copy-Notices $vendor (Join-Path $goTarget "vendor")
}
$manifest.Add("go : Go toolchain and standard library (including vendored notices; $goCount files)")
$manifest | Set-Content -LiteralPath (Join-Path $Destination "README.txt") -Encoding utf8
Write-Host "Collected notices for $($modules.Count) external modules and the Go toolchain"
