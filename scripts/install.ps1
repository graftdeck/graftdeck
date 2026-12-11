# graftdeck installer for Windows: graftdeck and its backend run in WSL2 (Ubuntu); the panel opens in the Windows browser
# at http://localhost:7390 (WSL2 forwards localhost). Run in PowerShell:
#
#   powershell -ExecutionPolicy Bypass -File install.ps1 [-Distro Ubuntu-24.04] [-From C:\path\graftdeck-linux-amd64] [-Url BASE]
#
# Steps: 1. WSL2 and the distro (installing WSL needs an administrator PowerShell and may need a restart: the script
# says so and stops); 2. systemd inside the distro (so graftdeck runs as a user service); 3. install.sh inside WSL with
# the same options; 4. prints the panel's address. Nothing here installs Apple software or asks for an Apple account.
param(
  [string]$Distro = "Ubuntu-24.04",
  [string]$From = "",
  [string]$Url = "",
  [switch]$DryRun
)
$ErrorActionPreference = "Stop"
function Say($m) { Write-Host "==> $m" -ForegroundColor Cyan }

if (-not (Get-Command wsl.exe -ErrorAction SilentlyContinue)) {
  throw "WSL is not available on this Windows. Windows 10 2004+ or Windows 11 is needed."
}
$have = (wsl.exe -l -q 2>$null) -replace "`0", "" | Where-Object { $_ -ne "" }
if (-not ($have -contains $Distro)) {
  Say "installing WSL2 with $Distro (needs an administrator PowerShell; Windows may ask for a restart)"
  if ($DryRun) { Write-Host "    [dry-run] wsl --install -d $Distro" } else {
    wsl.exe --install -d $Distro
    Write-Host "When the install (and any restart) is done and $Distro has asked for a user name, run this script again."
    exit 0
  }
}
Say "WSL2 distro: $Distro"
if ((wsl.exe -l -v | Out-String) -replace "`0", "" -match "$Distro\s+\S+\s+1") {
  Say "converting $Distro to WSL2"
  if (-not $DryRun) { wsl.exe --set-version $Distro 2 }
}

# systemd in the distro: Graftdeck's service and x86sim's per-device limits use it
$conf = wsl.exe -d $Distro -- cat /etc/wsl.conf 2>$null
if (-not ($conf -match "systemd\s*=\s*true")) {
  Say "turning on systemd in $Distro (/etc/wsl.conf), then restarting WSL"
  if (-not $DryRun) {
    wsl.exe -d $Distro -u root -- sh -c "printf '[boot]\nsystemd=true\n' >> /etc/wsl.conf"
    wsl.exe --shutdown
  }
}

$shArgs = @()
if ($From -ne "") {
  $p = (wsl.exe -d $Distro -- wslpath -a ($From -replace '\\', '/')).Trim()
  $shArgs += @("--from", $p)
}
if ($Url -ne "") { $shArgs += @("--url", $Url) }
if ($DryRun) { $shArgs += "--dry-run" }
$script = Join-Path $PSScriptRoot "install.sh"
$wslScript = (wsl.exe -d $Distro -- wslpath -a ($script -replace '\\', '/')).Trim()
Say "running install.sh inside $Distro"
wsl.exe -d $Distro -- bash $wslScript @shArgs
if ($LASTEXITCODE -ne 0) { throw "install.sh failed inside $Distro (exit $LASTEXITCODE)" }
Say "open the panel from Windows at http://localhost:7390/?t=<token>; the token: wsl -d $Distro -- cat ~/.graftdeck/panel.token"
