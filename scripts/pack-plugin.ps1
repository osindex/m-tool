<#
.SYNOPSIS
    Package an MCore dynamic plugin bundle (.zip) + SHA-256 checksum for public GitHub Releases.

.DESCRIPTION
    Packages plugin-bundle.json, web/, and optional cross-compiled Go sidecar binaries into a
    release-ready ZIP archive (pure web plugins produce a single "-any.zip"; sidecar plugins produce
    per-platform ZIPs for windows-amd64, darwin-arm64, darwin-amd64, linux-amd64).
    Outputs a ready-to-paste market-catalog.json manifest snippet with SHA-256 hashes.

.EXAMPLE
    pwsh -File scripts/pack-plugin.ps1 -PluginDir plugins-examples/hello-workbench -ReleaseBaseURL "https://github.com/owner/repo/releases/download/v1.0.0"
#>
param(
    [Parameter(Mandatory = $true)]
    [string]$PluginDir,

    [string]$OutDir = "build/plugins",

    [string]$ReleaseBaseURL = "https://github.com/osindex/m-tool/releases/download/plugins-v1.0.0",

    [string]$SidecarPkg = ""
)

$ErrorActionPreference = "Stop"

$srcDir = (Resolve-Path $PluginDir).Path
$bundleJsonPath = Join-Path $srcDir "plugin-bundle.json"
if (-not (Test-Path $bundleJsonPath)) {
    throw "Missing plugin-bundle.json in $srcDir"
}

$bm = Get-Content -Raw -Encoding UTF8 $bundleJsonPath | ConvertFrom-Json
$pluginID = [string]$bm.id
$version = if ($bm.version) { [string]$bm.version } else { "1.0.0" }
if (-not $pluginID) {
    throw "plugin-bundle.json missing 'id'"
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$absOut = (Resolve-Path $OutDir).Path

function Pack-ZipFromStage {
    param([string]$StageDir, [string]$ZipPath)
    if (Test-Path $ZipPath) { Remove-Item -Force $ZipPath }
    Compress-Archive -Path (Join-Path $StageDir "*") -DestinationPath $ZipPath -CompressionLevel Optimal
    return (Get-FileHash -Algorithm SHA256 $ZipPath).Hash.ToLowerInvariant()
}

$packagesMap = [ordered]@{}

if ([string]::IsNullOrWhiteSpace($SidecarPkg)) {
    # Pure web bundle (cross-platform "any")
    $stage = Join-Path ([System.IO.Path]::GetTempPath()) ("mcore-pack-" + [guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Force -Path $stage | Out-Null
    try {
        Copy-Item -Path $bundleJsonPath -Destination (Join-Path $stage "plugin-bundle.json")
        $webDir = Join-Path $srcDir "web"
        if (Test-Path $webDir) {
            Copy-Item -Recurse -Path $webDir -Destination (Join-Path $stage "web")
        }
        $zipName = "$pluginID-v$version-any.zip"
        $zipPath = Join-Path $absOut $zipName
        $sha = Pack-ZipFromStage -StageDir $stage -ZipPath $zipPath
        $packagesMap["any"] = [ordered]@{
            package_url = ($ReleaseBaseURL.TrimEnd("/") + "/" + $zipName)
            sha256      = $sha
        }
        Write-Host "[OK] $zipPath"
        Write-Host "     SHA256: $sha"
    } finally {
        Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
    }
} else {
    $targets = @(
        @{ Key = "windows-amd64"; GOOS = "windows"; GOARCH = "amd64"; Ext = ".exe" },
        @{ Key = "darwin-arm64";  GOOS = "darwin";  GOARCH = "arm64"; Ext = "" },
        @{ Key = "darwin-amd64";  GOOS = "darwin";  GOARCH = "amd64"; Ext = "" },
        @{ Key = "linux-amd64";   GOOS = "linux";   GOARCH = "amd64"; Ext = "" }
    )
    foreach ($t in $targets) {
        $stage = Join-Path ([System.IO.Path]::GetTempPath()) ("mcore-pack-" + [guid]::NewGuid().ToString("N"))
        New-Item -ItemType Directory -Force -Path (Join-Path $stage "bin") | Out-Null
        try {
            Copy-Item -Path $bundleJsonPath -Destination (Join-Path $stage "plugin-bundle.json")
            $webDir = Join-Path $srcDir "web"
            if (Test-Path $webDir) {
                Copy-Item -Recurse -Path $webDir -Destination (Join-Path $stage "web")
            }
            $binOut = Join-Path $stage ("bin/plugin" + $t.Ext)
            $env:CGO_ENABLED = "0"
            $env:GOOS = $t.GOOS
            $env:GOARCH = $t.GOARCH
            & go build -trimpath -ldflags "-s -w" -o $binOut $SidecarPkg
            if ($LASTEXITCODE -ne 0) {
                throw "go build failed for $($t.Key)"
            }
            $zipName = "$pluginID-v$version-$($t.Key).zip"
            $zipPath = Join-Path $absOut $zipName
            $sha = Pack-ZipFromStage -StageDir $stage -ZipPath $zipPath
            $packagesMap[$t.Key] = [ordered]@{
                package_url = ($ReleaseBaseURL.TrimEnd("/") + "/" + $zipName)
                sha256      = $sha
            }
            Write-Host "[OK] $zipPath"
            Write-Host "     SHA256: $sha"
        } finally {
            Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
        }
    }
}

$snippet = [ordered]@{
    id              = $pluginID
    name            = if ($bm.name) { [string]$bm.name } else { $pluginID }
    version         = $version
    author          = if ($bm.author) { [string]$bm.author } else { "Community" }
    category        = if ($bm.category) { [string]$bm.category } else { "社区扩展" }
    description     = if ($bm.description) { [string]$bm.description } else { "" }
    runtime         = "bundle"
    capabilities    = @("ui_panel")
    workspace_entry = $true
    homepage        = if ($bm.homepage) { [string]$bm.homepage } else { "" }
    packages        = $packagesMap
}

Write-Host ""
Write-Host "=== Paste into your public repo market-catalog.json ==="
$snippet | ConvertTo-Json -Depth 6
