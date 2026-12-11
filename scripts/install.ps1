# graftdeck installer for Windows: graftdeck and its engine (x86sim) run in WSL2 (Ubuntu); the panel opens in the
# Windows browser at http://127.0.0.1:7390 (WSL2 forwards it). Run in PowerShell:
#
#   powershell -ExecutionPolicy Bypass -File "C:\path\to\install.ps1" [-Distro Ubuntu-24.04]
#       [-From "C:\path\to\graftdeck-linux-amd64" | -Url BASE | -Repo OWNER/NAME [-Version latest|vX.Y.Z]]
#       [-X86Sim auto|yes|no] [-X86SimFrom "C:\path\to\x86sim-*.AppImage" | -X86SimUrl BASE |
#        -X86SimRepo OWNER/NAME [-X86SimVersion latest|vX.Y.Z]] [-X86SimDir DIR] [-DryRun]
#
# Steps, each checked (the script stops with the reason when one fails):
#   1. WSL2 and the distro. Installing WSL needs an administrator PowerShell and may need a restart: the script says so
#      and stops; after the restart, open Ubuntu once to create your Linux user, then run this script again.
#   2. systemd inside the distro ([boot] systemd=true in /etc/wsl.conf; WSL restarts, which stops every running distro),
#      and linger for your Linux user, so graftdeck's user service keeps running without an open Ubuntu window.
#   3. install.sh inside WSL with the same options (Windows paths are turned into WSL paths). install.sh is taken from
#      next to this script, or from the GitHub release named by -Repo when it is not there. Windows line endings in it
#      are removed first.
#   4. prints the panel's address. Nothing here installs Apple software or asks for an Apple account.
param(
  [string]$Distro = "Ubuntu-24.04",
  [string]$From = "",
  [string]$Url = "",
  [string]$Repo = "",
  [string]$Version = "latest",
  [ValidateSet("auto", "yes", "no")][string]$X86Sim = "auto",
  [string]$X86SimFrom = "",
  [string]$X86SimUrl = "",
  [string]$X86SimRepo = "",
  [string]$X86SimVersion = "",
  [string]$X86SimDir = "",
  [switch]$DryRun
)
$ErrorActionPreference = "Stop"
function Say($m) { Write-Host "==> $m" -ForegroundColor Cyan }
function Fail($m) { Write-Host "error: $m" -ForegroundColor Red; exit 1 }
# wsl.exe writes UTF-16 for its own messages; the distro's programs write UTF-8
function Clean($s) { (($s | Out-String) -replace "`0", "").Trim() }
# Runs a program in the distro without its login shell (--exec), so arguments arrive as they are. Windows PowerShell
# 5.1 breaks native arguments that contain double quotes: the shell snippets below use none.
function Wsl([string[]]$a, [switch]$Root) {
  $pre = @("-d", $Distro)
  if ($Root) { $pre += @("-u", "root") }
  $out = & wsl.exe @($pre + @("--exec") + $a) 2>&1
  $code = $LASTEXITCODE
  return @{ Code = $code; Out = (Clean $out) }
}
function WinToWsl([string]$p) {
  if (-not (Test-Path -LiteralPath $p)) { Fail "$p does not exist" }
  $full = (Resolve-Path -LiteralPath $p).Path
  $r = Wsl @("wslpath", "-a", ($full -replace '\\', '/'))
  if ($r.Code -ne 0 -or $r.Out -eq "") { Fail "could not turn $full into a WSL path: $($r.Out)" }
  return $r.Out
}

# 1. WSL2 and the distro
if (-not (Get-Command wsl.exe -ErrorAction SilentlyContinue)) {
  Fail "WSL is not available on this Windows. Windows 10 version 2004 or later, or Windows 11, is needed."
}
$have = (Clean (& wsl.exe -l -q 2>$null)) -split "\r?\n" | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne "" }
if (-not ($have -contains $Distro)) {
  $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
  if (-not $admin) { Fail "$Distro is not installed. Run this script once in an administrator PowerShell to install WSL2 and $Distro." }
  Say "installing WSL2 with $Distro (Windows may ask for a restart)"
  if ($DryRun) { Write-Host "    [dry-run] wsl --install -d $Distro" } else {
    & wsl.exe --install -d $Distro
    if ($LASTEXITCODE -ne 0) { Fail "wsl --install -d $Distro failed (exit $LASTEXITCODE)" }
    Write-Host "When the install (and any restart) is done, open $Distro from the Start menu once and create your Linux user,"
    Write-Host "then run this script again (an ordinary PowerShell is enough from now on)."
    exit 0
  }
}
Say "WSL2 distro: $Distro"
$list = Clean (& wsl.exe -l -v 2>$null)
if ($list -match "(?m)^\*?\s*$([regex]::Escape($Distro))\s+\S+\s+1\s*$") {
  Say "converting $Distro to WSL2"
  if (-not $DryRun) {
    & wsl.exe --set-version $Distro 2
    if ($LASTEXITCODE -ne 0) { Fail "wsl --set-version $Distro 2 failed (exit $LASTEXITCODE); virtualization may be off in the firmware" }
  }
}
$user = (Wsl @("id", "-un")).Out
if ($user -eq "" -or $user -eq "root") { Fail "$Distro has no Linux user yet: open $Distro once from the Start menu, create one, then run this script again" }

# 2. systemd and linger. The [boot] section is updated in place (a commented or false setting counts as missing).
$pid1 = (Wsl @("ps", "-p", "1", "-o", "comm=")).Out
if ($pid1 -ne "systemd") {
  Say "turning on systemd in $Distro (/etc/wsl.conf), then restarting WSL (this stops every running distro)"
  if (-not $DryRun) {
    # drop any systemd= line inside [boot], then put systemd=true right under [boot] (or add the section)
    $edit = 'f=/etc/wsl.conf; touch $f && sed -i ''/^\[boot\]/,/^\[/{/^[[:space:]]*systemd[[:space:]]*=/d}'' $f && if grep -q ''^\[boot\]'' $f; then sed -i ''/^\[boot\]/a systemd=true'' $f; else printf ''\n[boot]\nsystemd=true\n'' >> $f; fi'
    $r = Wsl -Root @("sh", "-c", $edit)
    if ($r.Code -ne 0) { Fail "could not update /etc/wsl.conf: $($r.Out)" }
    & wsl.exe --shutdown
    if ($LASTEXITCODE -ne 0) { Fail "wsl --shutdown failed (exit $LASTEXITCODE)" }
    $pid1 = (Wsl @("ps", "-p", "1", "-o", "comm=")).Out
    if ($pid1 -ne "systemd") { Fail "systemd is still not running in $Distro after the restart (PID 1 is '$pid1'); WSL 0.67.6 or later is needed: run 'wsl --update'" }
  }
}
Say "systemd runs in $Distro"
if (-not $DryRun) {
  $r = Wsl -Root @("loginctl", "enable-linger", $user)
  if ($r.Code -ne 0) { Fail "loginctl enable-linger $user failed: $($r.Out)" }
}

# 3. install.sh inside WSL
$shArgs = @()
if ($From -ne "") { $shArgs += @("--from", (WinToWsl $From)) }
if ($Url -ne "") { $shArgs += @("--url", $Url) }
if ($Repo -ne "") { $shArgs += @("--repo", $Repo, "--version", $Version) }
$shArgs += @("--x86sim", $X86Sim)
if ($X86SimFrom -ne "") { $shArgs += @("--x86sim-from", (WinToWsl $X86SimFrom)) }
if ($X86SimUrl -ne "") { $shArgs += @("--x86sim-url", $X86SimUrl) }
if ($X86SimRepo -ne "") { $shArgs += @("--x86sim-repo", $X86SimRepo) }
if ($X86SimVersion -ne "") { $shArgs += @("--x86sim-version", $X86SimVersion) }
if ($X86SimDir -ne "") { $shArgs += @("--x86sim-dir", $X86SimDir) }
if ($DryRun) { $shArgs += "--dry-run" }

$tmp = (Wsl @("mktemp", "-d")).Out
if ($tmp -eq "") { Fail "could not make a temporary folder in $Distro" }
$local = Join-Path $PSScriptRoot "install.sh"
if (Test-Path -LiteralPath $local) {
  $src = WinToWsl $local
  # POSIX sh does not split a redirection's target, so $1 may hold spaces without quotes
  $r = Wsl @("sh", "-c", 'tr -d ''\r'' < $1 > $2/install.sh', "sh", $src, $tmp)
} elseif ($Repo -ne "") {
  if ($Version -eq "latest") { $base = "https://github.com/$Repo/releases/latest/download" } else { $base = "https://github.com/$Repo/releases/download/$Version" }
  Say "downloading install.sh from $base"
  $r = Wsl @("sh", "-c", 'curl -q -fsSL --proto =https --proto-redir =https $1/install.sh | tr -d ''\r'' > $2/install.sh', "sh", $base, $tmp)
} else {
  Fail "install.sh is not next to this script: put both files in one folder, or pass -Repo OWNER/NAME"
}
if ($r.Code -ne 0) { Fail "could not prepare install.sh in $Distro`: $($r.Out)" }

Say "running install.sh inside $Distro"
& wsl.exe -d $Distro --exec bash "$tmp/install.sh" @shArgs
$code = $LASTEXITCODE
& wsl.exe -d $Distro --exec rm -rf $tmp 2>$null | Out-Null
if ($code -ne 0) { Fail "install.sh failed inside $Distro (exit $code); its messages are above" }
Say "open the panel from Windows at http://127.0.0.1:7390/ (use 127.0.0.1, not localhost: the live screens are allowed only there)"
Say "graftdeck's commands run inside $Distro, for example: wsl -d $Distro -- bash -lc 'graftdeck doctor'"
