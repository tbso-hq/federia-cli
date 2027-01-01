# Installs the Federia CLI for your user: downloads one program from this GitHub release,
# checks its SHA-256 and copies it to %LOCALAPPDATA%\Federia. It starts nothing and changes no other file.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$version = 'unreleased' # set by the release
$release = "https://github.com/tbso-hq/federia-cli/releases/download/$version"

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$file = "federia-windows-$arch.exe"
$folder = Join-Path $env:LOCALAPPDATA 'Federia'
$program = Join-Path $folder 'federia.exe'
$download = "$program.new"

New-Item -ItemType Directory -Force $folder | Out-Null
Invoke-WebRequest -UseBasicParsing "$release/$file" -OutFile $download
$bytes = (New-Object Net.WebClient).DownloadData("$release/SHA256SUMS")
$sha = [Security.Cryptography.SHA256]::Create()
try { $digest = [BitConverter]::ToString($sha.ComputeHash($bytes)).Replace('-', '') }
finally { $sha.Dispose() }
if ($digest -ne 'SUMS_SHA256') {
  Remove-Item $download
  throw 'The checksum manifest does not match its SHA-256.'
}
$sums = [Text.Encoding]::ASCII.GetString($bytes)
$expected = (($sums -split "`n") -match " $([regex]::Escape($file))$" -split ' ')[0]
if (-not $expected -or (Get-FileHash $download -Algorithm SHA256).Hash -ne $expected) {
  Remove-Item $download
  throw 'The download does not match its SHA-256.'
}

# Windows cannot replace a running program, but it can rename it.
Remove-Item "$program.old" -ErrorAction SilentlyContinue
if (Test-Path $program) { Move-Item $program "$program.old" }
Move-Item $download $program
Write-Host "Installed $program ($version)."
if (Test-Path (Join-Path $env:USERPROFILE '.federia\config.json')) {
  Write-Host "If you use Claude Code, review task folder trust once with & `"$program`" setup-claude"
  Write-Host 'To restart the background service with this update, sign out and back in to Windows.'
} else {
  Write-Host "Next, run:`n`n& `"$program`" connect"
}
