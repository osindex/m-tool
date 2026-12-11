param(
    [string]$OutDir = "",
    [string]$MihomoBin = ""
)

$ErrorActionPreference = "Stop"
$appDir = Split-Path -Parent $PSScriptRoot
if (-not $OutDir) {
    $manifestObj = Get-Content (Join-Path $appDir "mygo.json") -Raw | ConvertFrom-Json
    $ver = $manifestObj.version
    $OutDir = Join-Path $appDir "build\MCore-v$ver-windows-amd64-portable\plugins\mihomo"
}

$env:PATH = "C:\Users\os\sdk\go1.27.4\bin;$env:PATH"
$env:CGO_ENABLED = "0"

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$exeOut = Join-Path $OutDir "mcore-plugin-mihomo.exe"

Write-Host "==> Building mcore-plugin-mihomo.exe..."
Push-Location $appDir
try {
    go test -count=1 ./cmd/mcore-plugin-mihomo
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    go build -ldflags="-s -w" -o $exeOut ./cmd/mcore-plugin-mihomo
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

$manifest = @{
    id             = "mihomo"
    name           = "Mihomo 通用内核"
    version        = "1.0.0"
    description    = "支持 VLESS-REALITY / XTLS-Vision / VMess / Trojan / Hysteria2 / TUIC / Clash JSON & YAML"
    binary_windows = "mcore-plugin-mihomo.exe"
    binary_darwin  = "mcore-plugin-mihomo"
    binary_linux   = "mcore-plugin-mihomo"
    extensions     = @(".json", ".yaml", ".yml", ".txt", ".uri", ".list", ".sub", ".conf")
} | ConvertTo-Json -Depth 4
[System.IO.File]::WriteAllText((Join-Path $OutDir "plugin.json"), $manifest, [System.Text.UTF8Encoding]::new($false))

if (-not $MihomoBin) {
    foreach ($cand in @(
        "D:\envs\agy\mihomo.exe",
        "D:\envs\claude\mihomo.exe",
        (Join-Path $OutDir "mihomo.exe")
    )) {
        if (Test-Path $cand) {
            $MihomoBin = $cand
            break
        }
    }
}

if ($MihomoBin -and (Test-Path $MihomoBin)) {
    $destMihomo = Join-Path $OutDir "mihomo.exe"
    if ([System.IO.Path]::GetFullPath($MihomoBin) -ne [System.IO.Path]::GetFullPath($destMihomo)) {
        Copy-Item -Force $MihomoBin $destMihomo
    }
    Write-Host "==> Bundled mihomo.exe from $MihomoBin"
} else {
    Write-Warning "mihomo.exe not found automatically; place mihomo.exe next to mcore-plugin-mihomo.exe or on PATH."
}

Write-Host "✓ Installed MCore Mihomo plugin to: $OutDir"
