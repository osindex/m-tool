param(
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"

if (Test-Path "C:\Users\os\sdk\go1.27.4\bin") {
    $env:PATH = "C:\Users\os\sdk\go1.27.4\bin;$env:PATH"
}
$env:CGO_ENABLED = "0"

$appDir   = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $appDir "build"
$winOut   = Join-Path $buildDir "windows-amd64"

if ([string]::IsNullOrWhiteSpace($Version)) {
    $manifest = Get-Content (Join-Path $appDir "mygo.json") -Raw | ConvertFrom-Json
    $Version = $manifest.version
}

Push-Location $appDir
try {
    Write-Host "==> Running mygo vet & unit tests..."
    go tool mygo vet .
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    if (Test-Path $winOut) {
        Remove-Item -Recurse -Force $winOut
    }

    Write-Host "==> Building MCore v$Version (windows/amd64)..."
    go tool mygo build -platform windows/amd64 -version $Version -skip-installer
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}
finally {
    Pop-Location
}

$portableName = "MCore-v$Version-windows-amd64-portable"
$portableDir  = Join-Path $buildDir $portableName
$stagingRoot  = Join-Path $buildDir ".staging-portable"
$stagingDir   = Join-Path $stagingRoot $portableName
$zipPath      = Join-Path $buildDir "$portableName.zip"
$shaPath      = Join-Path $buildDir "SHA256SUMS.txt"

if (Test-Path $stagingRoot) {
    Remove-Item -Recurse -Force $stagingRoot
}
New-Item -ItemType Directory -Force -Path $stagingDir, (Join-Path $stagingDir "data"), (Join-Path $stagingDir "proxies"), (Join-Path $stagingDir "plugins") | Out-Null

$items = Get-ChildItem -Path $winOut -Exclude "*-setup-*.exe","*.tar.gz","update-*.json","*.delta","install.ps1",".mygo-files"
foreach ($it in $items) {
    Copy-Item -Path $it.FullName -Destination $stagingDir -Recurse -Force
}

if (Test-Path $zipPath) {
    Remove-Item -Force $zipPath
}
Write-Host "==> Compressing portable archive..."
Compress-Archive -Path $stagingDir -DestinationPath $zipPath -CompressionLevel Optimal -Force

try {
    if (Test-Path $portableDir) {
        foreach ($f in (Get-ChildItem -Path $stagingDir -File)) {
            Copy-Item -Path $f.FullName -Destination $portableDir -Force -ErrorAction Stop
        }
        New-Item -ItemType Directory -Force -Path (Join-Path $portableDir "data"), (Join-Path $portableDir "proxies"), (Join-Path $portableDir "plugins") | Out-Null
    } else {
        Copy-Item -Path $stagingDir -Destination $portableDir -Recurse -Force -ErrorAction Stop
    }
} catch {
    Write-Warning "MCore.exe 正在运行，未能覆写解压目录 $portableDir（ZIP 已成功更新）。"
}
Remove-Item -Recurse -Force $stagingRoot

$hash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
Set-Content -Path $shaPath -Value "$hash  $portableName.zip" -Encoding ASCII
Write-Host "Portable zip : $zipPath"
Write-Host "SHA256       : $hash"
