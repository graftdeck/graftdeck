# graftdeck installer for Windows: graftdeck and its engine (x86sim) run in WSL2 (Ubuntu); the panel opens in the
# Windows browser at http://127.0.0.1:7390 (WSL2 forwards it). Run in PowerShell:
#
#   powershell -ExecutionPolicy Bypass -File "C:\path\to\install.ps1" [-Distro Ubuntu-24.04]
#       [-From "C:\path\to\graftdeck-linux-amd64" | -Url BASE | -Repo OWNER/NAME [-Version latest|vX.Y.Z]]
#       [-X86Sim auto|yes|no] [-X86SimFrom "C:\path\to\x86sim-*.AppImage" | -X86SimUrl BASE |
#        -X86SimRepo OWNER/NAME [-X86SimVersion latest|vX.Y.Z]] [-X86SimDir DIR]
#       [-LinuxUser NAME] [-UbuntuImageBase https://...] [-NoKeepRunning] [-NoBrowser] [-NoPackages] [-Packages "a b"] [-DryRun]
#
# Steps, each checked (the script stops with the reason when one fails):
#   1. WSL2 and the distro. Installing WSL itself needs an administrator PowerShell and may need a restart: the script
#      says so and stops; after the restart, open Ubuntu once to create your Linux user, then run this script again.
#      When WSL is there but the distro is not and the PowerShell is not an administrator's (wsl --install -d then fails
#      with Wsl/0x800705b3), it imports Ubuntu's own WSL image instead: the newest *-wsl-amd64.wsl listed in
#      UbuntuImageBase/SHA256SUMS (default https://releases.ubuntu.com/24.04), checked against it, into
#      %LOCALAPPDATA%\graftdeck\wsl, with a Linux user named after the Windows one (or -LinuxUser) as its default.
#   2. Keeps the distro running when no window is open (WSL stops an idle distro after 15 s and its VM after 60 s, and
#      graftdeck's service with them): instanceIdleTimeout=-1 under [general] and vmIdleTimeout=-1 under [wsl2] in your
#      %USERPROFILE%\.wslconfig, unless the file already sets them (-NoKeepRunning skips this). It applies to every
#      distro of this Windows user. Then systemd inside the distro ([boot] systemd=true in /etc/wsl.conf; WSL restarts,
#      which stops every running distro), and linger for your Linux user. Then, on Debian/Ubuntu, the packages x86sim's
#      Xcode setup and app builds need (Swift's own list and the narrow curses library; -Packages, -NoPackages).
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
  [string]$LinuxUser = "",
  [string]$UbuntuImageBase = "https://releases.ubuntu.com/24.04",
  [switch]$NoKeepRunning,
  [switch]$NoBrowser,
  [switch]$NoPackages,
  [string]$Packages = "binutils git unzip gnupg2 build-essential libcurl4-openssl-dev libedit2 libpython3-dev libsqlite3-0 libxml2-dev libncurses-dev libz3-dev pkg-config tzdata zlib1g-dev libncurses6 libssl-dev",
  [switch]$DryRun
)
# Cmdlet errors stop the script; native programs (wsl.exe, curl.exe) are checked through $LASTEXITCODE instead, because
# Windows PowerShell 5.1 turns their redirected stderr into a terminating error under "Stop" (NativeCommandError).
$ErrorActionPreference = "Stop"
function Native([scriptblock]$b) {
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try { & $b } finally { $ErrorActionPreference = $prev }
}
function Say($m) { Write-Host "==> $m" -ForegroundColor Cyan }
function Fail($m) { Write-Host "error: $m" -ForegroundColor Red; exit 1 }
# wsl.exe writes UTF-16 for its own messages; the distro's programs write UTF-8
function Clean($s) { (($s | Out-String) -replace "`0", "").Trim() }
# Runs a program in the distro without its login shell (--exec), so arguments arrive as they are. Windows PowerShell
# 5.1 breaks native arguments that contain double quotes: the shell snippets below use none.
function Wsl([string[]]$a, [switch]$Root) {
  $pre = @("-d", $Distro)
  if ($Root) { $pre += @("-u", "root") }
  # Windows PowerShell 5.1 turns a native program's stderr into a terminating error under "Stop" (NativeCommandError,
  # seen on win-desk 12 Dec 2026): collect it as text instead
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try { $out = & wsl.exe @($pre + @("--exec") + $a) 2>&1 | ForEach-Object { "$_" } }
  finally { $ErrorActionPreference = $prev }
  $code = $LASTEXITCODE
  return @{ Code = $code; Out = (Clean $out) }
}
# Ubuntu's own WSL image, imported for this Windows user: no administrator rights needed (checked on a standard user,
# 12 Dec 2026: wsl --install -d answered Wsl/0x800705b3, this import took 11 s).
function ImportUbuntu {
  $base = $UbuntuImageBase.TrimEnd('/')
  if ($base -notmatch '^https://') { Fail "-UbuntuImageBase must be an https:// address" }
  Say "importing $Distro from Ubuntu's WSL image at $base (no administrator rights needed)"
  if ($DryRun) { Write-Host "    [dry-run] download $base/SHA256SUMS and the newest *-wsl-amd64.wsl it lists, check it, wsl --import $Distro"; return }
  $tmp = Join-Path $env:TEMP ("graftdeck-" + [guid]::NewGuid().ToString("N"))
  New-Item -ItemType Directory -Path $tmp | Out-Null
  & curl.exe -q -fsSL --proto =https --proto-redir =https -o "$tmp\SHA256SUMS" "$base/SHA256SUMS"
  if ($LASTEXITCODE -ne 0) { Fail "could not download $base/SHA256SUMS (curl exit $LASTEXITCODE)" }
  $pattern = '^([0-9a-f]{64}) [ *]?(ubuntu-([0-9.]+)-wsl-amd64\.wsl)$'
  $line = Get-Content "$tmp\SHA256SUMS" | Where-Object { $_ -match $pattern } |
    Sort-Object { [version]($_ -replace $pattern, '$3') } | Select-Object -Last 1
  if (-not $line -or $line -notmatch $pattern) { Fail "$base/SHA256SUMS lists no ubuntu-<version>-wsl-amd64.wsl" }
  $want = $Matches[1]; $img = $Matches[2]
  Say "downloading $img"
  & curl.exe -q -fsSL --proto =https --proto-redir =https -o "$tmp\$img" "$base/$img"
  if ($LASTEXITCODE -ne 0) { Fail "could not download $base/$img (curl exit $LASTEXITCODE)" }
  $got = (Get-FileHash -Algorithm SHA256 "$tmp\$img").Hash.ToLower()
  if ($got -ne $want) { Remove-Item -Recurse -Force $tmp; Fail "checksum mismatch for $img (want $want, got $got); nothing was imported" }
  $target = Join-Path $env:LOCALAPPDATA "graftdeck\wsl\$Distro"
  New-Item -ItemType Directory -Force -Path $target | Out-Null
  & wsl.exe --import $Distro $target "$tmp\$img" --version 2
  $code = $LASTEXITCODE
  Remove-Item -Recurse -Force $tmp
  if ($code -ne 0) { Fail "wsl --import $Distro failed (exit $code)" }
  NewLinuxUser
}
# The imported image has no first-start screen: make the Linux user (named after the Windows one, or -LinuxUser) and
# the distro's default. Also finishes an import that stopped before this step.
function NewLinuxUser {
  $lu = $LinuxUser
  if ($lu -eq "") { $lu = $env:USERNAME.ToLower() -replace '[^a-z0-9_-]', '-' }
  if ($lu -notmatch '^[a-z_][a-z0-9_-]{0,31}$') { Fail "Linux user name '$lu' is not valid: pass -LinuxUser NAME" }
  # by its full path: wsl --exec looks programs up without /usr/sbin, whatever PATH the process then gets (Ubuntu 26.04
  # answered "execvpe(useradd) failed: No such file or directory" with /usr/sbin/useradd present, 12 Dec 2026)
  $r = Wsl -Root @("/usr/sbin/useradd", "-m", "-s", "/bin/bash", $lu)
  if ($r.Code -ne 0 -and $r.Code -ne 9) { Fail "could not make the Linux user $lu`: $($r.Out)" }
  $r = Wsl -Root @("sh", "-c", "grep -q ^default= /etc/wsl.conf || { echo; echo '[user]'; echo default=$lu; } >> /etc/wsl.conf")
  if ($r.Code -ne 0) { Fail "could not set $lu as the default user: $($r.Out)" }
  & wsl.exe --terminate $Distro | Out-Null
  Say "$Distro imported, Linux user $lu"
}
# Sets KEY=VALUE under [SECTION] of an ini file unless the file sets KEY already (the user's own value wins).
# Answers whether the file changed.
function SetIni([string]$path, [string]$section, [string]$key, [string]$value) {
  $lines = @()
  if (Test-Path -LiteralPath $path) { $lines = @(Get-Content -LiteralPath $path) }
  if ($lines | Where-Object { $_ -match "^\s*$([regex]::Escape($key))\s*=" }) { return $false }
  $out = New-Object System.Collections.Generic.List[string]
  $added = $false
  foreach ($l in $lines) {
    $out.Add($l)
    if (-not $added -and $l -match "^\s*\[\s*$([regex]::Escape($section))\s*\]\s*$") { $out.Add("$key=$value"); $added = $true }
  }
  if (-not $added) { if ($out.Count -gt 0) { $out.Add("") }; $out.Add("[$section]"); $out.Add("$key=$value") }
  if (-not $DryRun) { Set-Content -LiteralPath $path -Value $out -Encoding ascii }
  return $true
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
$have = (Clean (Native { & wsl.exe -l -q 2>$null })) -split "\r?\n" | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne "" }
if (-not ($have -contains $Distro)) {
  $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
  Native { & wsl.exe --status *> $null }
  $wslReady = ($LASTEXITCODE -eq 0)
  if (-not $admin -and -not $wslReady) { Fail "WSL is not set up on this Windows yet. Run this script once in an administrator PowerShell to install it." }
}
if (-not ($have -contains $Distro) -and -not $admin) {
  ImportUbuntu
} elseif (-not ($have -contains $Distro)) {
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
$list = Clean (Native { & wsl.exe -l -v 2>$null })
if ($list -match "(?m)^\*?\s*$([regex]::Escape($Distro))\s+\S+\s+1\s*$") {
  Say "converting $Distro to WSL2"
  if (-not $DryRun) {
    & wsl.exe --set-version $Distro 2
    if ($LASTEXITCODE -ne 0) { Fail "wsl --set-version $Distro 2 failed (exit $LASTEXITCODE); virtualization may be off in the firmware" }
  }
}
$user = (Wsl @("id", "-un")).Out
if ($user -eq "root") {
  $mine = Get-ChildItem "HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss" -ErrorAction SilentlyContinue |
    Get-ItemProperty | Where-Object { $_.DistributionName -eq $Distro -and $_.BasePath -like (Join-Path $env:LOCALAPPDATA "graftdeck\wsl\*") }
  if ($mine) { NewLinuxUser; $user = (Wsl @("id", "-un")).Out }
}
if ($user -eq "" -or $user -eq "root") { Fail "$Distro has no Linux user yet: open $Distro once from the Start menu, create one, then run this script again" }

# 2. Keep the distro running with no window open (see the header), then systemd and linger. The [boot] section of
# /etc/wsl.conf is updated in place (a commented or false setting counts as missing).
$restart = $false
if (-not $NoKeepRunning) {
  $cfg = Join-Path $env:USERPROFILE ".wslconfig"
  $a = SetIni $cfg "general" "instanceIdleTimeout" "-1"
  $b = SetIni $cfg "wsl2" "vmIdleTimeout" "-1"
  if ($a -or $b) { Say "keeping WSL running when no window is open (${cfg}: instanceIdleTimeout=-1, vmIdleTimeout=-1)"; $restart = $true }
}
$pid1 = (Wsl @("ps", "-p", "1", "-o", "comm=")).Out
if ($pid1 -ne "systemd") {
  Say "turning on systemd in $Distro (/etc/wsl.conf), then restarting WSL (this stops every running distro)"
  $restart = $false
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
if ($restart -and -not $DryRun) {
  Say "restarting WSL so the new .wslconfig applies (this stops every running distro of this Windows user)"
  & wsl.exe --shutdown
  if ($LASTEXITCODE -ne 0) { Fail "wsl --shutdown failed (exit $LASTEXITCODE)" }
}
Say "systemd runs in $Distro"
# x86sim's Xcode setup and app builds need Swift's Ubuntu packages and the narrow curses library (see install.sh,
# X86SIM_PACKAGES); WSL gives this script root in the distro, so it installs them (-NoPackages skips, -Packages sets)
if (-not $NoPackages) {
  $want = @($Packages -split '\s+' | Where-Object { $_ -ne "" })
  $r = Wsl @("sh", "-c", "command -v apt-get")
  if ($r.Code -ne 0) { Say "not a Debian/Ubuntu distro: install these yourself if builds fail: $($want -join ' ')" }
  elseif ($DryRun) { Write-Host "    [dry-run] apt-get install $($want -join ' ')" }
  else {
    Say "installing the packages x86sim's Xcode setup and builds need ($($want.Count), apt)"
    $r = Wsl -Root @("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "update", "-qq")
    if ($r.Code -ne 0) { Fail "apt-get update failed in $Distro`: $($r.Out)" }
    $r = Wsl -Root (@("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "-qq") + $want)
    if ($r.Code -ne 0) { Fail "apt-get install failed in $Distro`: $($r.Out)" }
  }
}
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
# install.sh opens the setup page in Windows' browser on a first install; not when this PowerShell runs over SSH
# (WSL does not see SSH_CONNECTION) or with -NoBrowser
if ($NoBrowser -or $env:SSH_CONNECTION) { $shArgs += "--no-browser" }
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
Native { & wsl.exe -d $Distro --exec rm -rf $tmp 2>$null | Out-Null }
if ($code -ne 0) { Fail "install.sh failed inside $Distro (exit $code); its messages are above" }
Say "open the panel from Windows at http://127.0.0.1:7390/ (localhost works too)"
Say "x86sim's own page for its Setup: http://127.0.0.1:7380/ in this Windows browser"
Say "graftdeck's commands run inside $Distro, for example: wsl -d $Distro -- bash -lc 'graftdeck doctor'"
