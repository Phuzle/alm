# Install alm from the latest GitHub release (Windows).
#   irm https://raw.githubusercontent.com/phuzle/alm/main/install.ps1 | iex
# Options (env): ALM_VERSION=v0.1.0  ALM_INSTALL_DIR=<dir>
$ErrorActionPreference = 'Stop'
$repo = 'phuzle/alm'
$dir = if ($env:ALM_INSTALL_DIR) { $env:ALM_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\alm' }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
  'AMD64' { 'amd64' }
  'ARM64' { 'arm64' }
  default { throw "alm: unsupported architecture $env:PROCESSOR_ARCHITECTURE" }
}
$base = if ($env:ALM_VERSION) { "https://github.com/$repo/releases/download/$env:ALM_VERSION" } else { "https://github.com/$repo/releases/latest/download" }
$file = "alm_windows_$arch.zip"

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("alm-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "downloading $file..."
  Invoke-WebRequest -UseBasicParsing "$base/$file" -OutFile (Join-Path $tmp $file)
  Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

  $want = (Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { $_ -match "\s$([regex]::Escape($file))$" }) -split '\s+' | Select-Object -First 1
  $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $file)).Hash.ToLower()
  if (-not $want -or $want -ne $got) { throw "alm: checksum mismatch for $file" }

  Expand-Archive -Path (Join-Path $tmp $file) -DestinationPath $tmp -Force
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  Copy-Item (Join-Path $tmp 'alm.exe') (Join-Path $dir 'alm.exe') -Force
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $dir) {
  [Environment]::SetEnvironmentVariable('Path', ($userPath.TrimEnd(';') + ";$dir"), 'User')
  $env:Path += ";$dir"
  Write-Host "added $dir to your user PATH"
}
Write-Host "installed $(& (Join-Path $dir 'alm.exe') --version) to $dir"
Write-Host ""
Write-Host "next: enable alm in your PowerShell profile:"
Write-Host "  Add-Content `$PROFILE 'alm init powershell | Out-String | Invoke-Expression'"
