@echo off
setlocal EnableExtensions
rem MCore Offline CLI Config Cleaner (Windows PowerShell 5.1+ / pwsh 7+)
rem Usage: clean-cli-config.cmd [all|codex|claude|agy|ego-lite]
set "MCORE_CLEAN_TARGET=%~1"
if not defined MCORE_CLEAN_TARGET set "MCORE_CLEAN_TARGET=all"

powershell -NoProfile -ExecutionPolicy Bypass -Command ^
  "$ErrorActionPreference = 'Stop';" ^
  "$target = ([string]$env:MCORE_CLEAN_TARGET).Trim().ToLower();" ^
  "$valid = @('all','codex','claude','agy','ego-lite');" ^
  "if ($valid -notcontains $target) { Write-Error ('Unsupported target: ' + $target + ' (use: all|codex|claude|agy|ego-lite)'); exit 1 };" ^
  "$homeDir = $env:USERPROFILE; $stamp = Get-Date -Format 'yyyyMMdd-HHmmss'; $utf8 = New-Object Text.UTF8Encoding($false);" ^
  "function Test-Regular([string]$p) { if (-not (Test-Path -LiteralPath $p)) { return $false }; $it = Get-Item -LiteralPath $p -Force; if ($it.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw ('Refusing to modify symlink: ' + $p) }; if ($it.PSIsContainer) { throw ('Path is a directory: ' + $p) }; return $true };" ^
  "function Backup-File([string]$p) { $bak = $p + '.clean-backup.' + $stamp; if (Test-Path -LiteralPath $bak) { $bak = $bak + '.' + (Get-Random -Maximum 99999) }; if (Test-Path -LiteralPath $bak) { throw ('Backup target already exists: ' + $bak) }; Copy-Item -LiteralPath $p -Destination $bak; Write-Host ('[backup] ' + $bak) };" ^
  "function Prop-Count($o) { if ($null -eq $o) { return 0 }; return @($o.PSObject.Properties).Count };" ^
  "function Remove-Props($o, [string[]]$keys) { $chg = $false; foreach ($k in $keys) { if ($o.PSObject.Properties.Match($k).Count -gt 0) { $o.PSObject.Properties.Remove($k); $chg = $true } }; return $chg };" ^
  "if ($target -eq 'all' -or $target -eq 'codex') {" ^
  "  $cfg = Join-Path $homeDir '.codex\config.toml';" ^
  "  if (Test-Regular $cfg) {" ^
  "    $raw = [IO.File]::ReadAllText($cfg);" ^
  "    if ($raw -match '# Managed by MCore' -or $raw -match '\[model_providers\.mcore_custom\]' -or $raw -match 'model_provider\s*=\s*\"mcore_custom\"') {" ^
  "      Backup-File $cfg;" ^
  "      $lines = ($raw -replace \"`r`n\",\"`n\") -split \"`n\"; $out = @(); $inSec = $false; $skip = $false;" ^
  "      foreach ($l in $lines) {" ^
  "        $tr = $l.Trim(); $lo = $tr.ToLower();" ^
  "        if ($tr.StartsWith('[') -and $tr.EndsWith(']')) { $inSec = $true; $skip = ($lo -eq '[model_providers.mcore_custom]'); if (-not $skip) { $out += $l }; continue };" ^
  "        if ($inSec) { if (-not $skip) { $out += $l }; continue };" ^
  "        if ($tr.StartsWith('# Managed by MCore') -or ($lo -match '^model_provider\s*=.*mcore_custom') -or ($lo -match '^model\s*=')) { continue };" ^
  "        $out += $l;" ^
  "      };" ^
  "      $joined = ($out -join \"`n\").Trim();" ^
  "      if ([string]::IsNullOrWhiteSpace($joined)) { Remove-Item -LiteralPath $cfg -Force; Write-Host ('[clean] removed ' + $cfg) } else { [IO.File]::WriteAllText($cfg, $joined + \"`n\", $utf8); Write-Host ('[clean] stripped MCore section from ' + $cfg) }" ^
  "    }" ^
  "  };" ^
  "  $auth = Join-Path $homeDir '.codex\auth.json';" ^
  "  if (Test-Regular $auth) {" ^
  "    $raw = [IO.File]::ReadAllText($auth);" ^
  "    if (-not [string]::IsNullOrWhiteSpace($raw)) {" ^
  "      $obj = $raw | ConvertFrom-Json;" ^
  "      if ($null -eq $obj -or $obj -is [Array] -or $obj -is [string] -or $obj -is [ValueType]) { throw ('Corrupt non-object JSON: ' + $auth) };" ^
  "      if (Remove-Props $obj @('OPENAI_API_KEY','OPENAI_BASE_URL')) { Backup-File $auth; if ((Prop-Count $obj) -eq 0) { Remove-Item -LiteralPath $auth -Force; Write-Host ('[clean] removed ' + $auth) } else { [IO.File]::WriteAllText($auth, (($obj | ConvertTo-Json -Depth 10) + \"`n\"), $utf8); Write-Host ('[clean] stripped API keys from ' + $auth) } }" ^
  "    }" ^
  "  };" ^
  "  foreach ($v in @('OPENAI_API_KEY','OPENAI_BASE_URL','CODEX_HOME')) { if ([Environment]::GetEnvironmentVariable($v)) { Write-Host ('[warn] lingering env var: ' + $v) } };" ^
  "};" ^
  "if ($target -eq 'all' -or $target -eq 'claude') {" ^
  "  $cfg = Join-Path $homeDir '.claude\settings.json';" ^
  "  if (Test-Regular $cfg) {" ^
  "    $raw = [IO.File]::ReadAllText($cfg);" ^
  "    if (-not [string]::IsNullOrWhiteSpace($raw)) {" ^
  "      $obj = $raw | ConvertFrom-Json;" ^
  "      if ($null -eq $obj -or $obj -is [Array] -or $obj -is [string] -or $obj -is [ValueType]) { throw ('Corrupt non-object JSON: ' + $cfg) };" ^
  "      $chg = Remove-Props $obj @('model');" ^
  "      if ($obj.PSObject.Properties.Match('env').Count -gt 0 -and $null -ne $obj.env) {" ^
  "        if (Remove-Props $obj.env @('ANTHROPIC_BASE_URL','ANTHROPIC_AUTH_TOKEN','ANTHROPIC_API_KEY','ANTHROPIC_MODEL','ANTHROPIC_DEFAULT_SONNET_MODEL','ANTHROPIC_DEFAULT_OPUS_MODEL','ANTHROPIC_DEFAULT_HAIKU_MODEL','CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC')) { $chg = $true };" ^
  "        if ((Prop-Count $obj.env) -eq 0) { $obj.PSObject.Properties.Remove('env') };" ^
  "      };" ^
  "      if ($chg) { Backup-File $cfg; if ((Prop-Count $obj) -eq 0) { Remove-Item -LiteralPath $cfg -Force; Write-Host ('[clean] removed ' + $cfg) } else { [IO.File]::WriteAllText($cfg, (($obj | ConvertTo-Json -Depth 16) + \"`n\"), $utf8); Write-Host ('[clean] stripped gateway env from ' + $cfg) } }" ^
  "    }" ^
  "  };" ^
  "  $bakMarker = Join-Path $homeDir '.claude\.mcore-claude-env.bak.json';" ^
  "  if (Test-Regular $bakMarker) { Remove-Item -LiteralPath $bakMarker -Force };" ^
  "  foreach ($v in @('ANTHROPIC_BASE_URL','ANTHROPIC_AUTH_TOKEN','ANTHROPIC_API_KEY','ANTHROPIC_MODEL')) { if ([Environment]::GetEnvironmentVariable($v)) { Write-Host ('[warn] lingering env var: ' + $v) } };" ^
  "};" ^
  "if ($target -eq 'all' -or $target -eq 'agy') {" ^
  "  $cfg = Join-Path $homeDir '.gemini\antigravity-cli\settings.json';" ^
  "  if (Test-Regular $cfg) {" ^
  "    $raw = [IO.File]::ReadAllText($cfg);" ^
  "    if (-not [string]::IsNullOrWhiteSpace($raw)) {" ^
  "      $obj = $raw | ConvertFrom-Json;" ^
  "      if ($null -eq $obj -or $obj -is [Array] -or $obj -is [string] -or $obj -is [ValueType]) { throw ('Corrupt non-object JSON: ' + $cfg) };" ^
  "      if (Remove-Props $obj @('configuredBy','configuredAt')) { Backup-File $cfg; if ((Prop-Count $obj) -eq 0) { Remove-Item -LiteralPath $cfg -Force; Write-Host ('[clean] removed ' + $cfg) } else { [IO.File]::WriteAllText($cfg, (($obj | ConvertTo-Json -Depth 10) + \"`n\"), $utf8); Write-Host ('[clean] stripped MCore marker from ' + $cfg) } }" ^
  "    }" ^
  "  };" ^
  "};" ^
  "if ($target -eq 'all' -or $target -eq 'ego-lite') {" ^
  "  $cfg = Join-Path $homeDir '.ego-lite\mcore-proxy.json';" ^
  "  if (Test-Regular $cfg) { Backup-File $cfg; Remove-Item -LiteralPath $cfg -Force; Write-Host ('[clean] removed ' + $cfg) };" ^
  "};" ^
  "Write-Host 'Done.'"
exit /b %ERRORLEVEL%
