# Graftdeck for Windows (x86-64): install in PowerShell, or run the release's one-line bootstrap.
#   irm https://github.com/graftdeck/graftdeck/releases/latest/download/install.ps1 | iex
#   .\install.ps1 -Xcode 'C:\Downloads\Xcode_27.2.xip' -IOS latest
#   .\install.ps1 -Uninstall
# What it downloads from a release (install.sh and its helpers here, the graftdeck binary in install.sh) runs only when
# the release's SHA256SUMS carries the Graftdeck release key's signature and lists the file's SHA-256.
param(
  [string]$Distro = "Graftdeck",
  [string]$From = "",
  [string]$Url = "",
  [string]$Repo = "",
  [string]$Version = "latest",
  [string]$X86Sim = "auto",
  [string]$X86SimFrom = "",
  [string]$X86SimUrl = "",
  [string]$X86SimRepo = "",
  [string]$X86SimVersion = "",
  [string]$X86SimDir = "",
  [string]$LinuxUser = "",
  [string]$UbuntuImageBase = "https://releases.ubuntu.com/24.04",
  [string]$LibimobiledeviceBase = "",
  [string]$Xcode = "",
  [switch]$RebuildXcode,
  [string]$IOS = "latest",
  [string]$Android = "ask",
  [switch]$AcceptAndroidSdkLicense,
  [string]$Pools = "",
  [int]$PoolReserveMiB = 6144,
  [int]$PoolIOSMiB = 3584,
  [int]$PoolAndroidMiB = 3584,
  [int]$WslMemoryGB = -1,
  [int]$ReadyTimeoutSeconds = 1500,
  [int]$ReadyPollSeconds = 5,
  [int]$ReadyProbeSeconds = 15,
  [int]$ReadyStallSeconds = 600,
  [int]$PanelPort = 0,
  [int]$DevicePort = 0,
  [int]$ServePort = 0,
  [int]$IOSWaitSeconds = 3600,
  [int]$XcodeTimeoutSeconds = 3600,
  [switch]$NoKeepRunning,
  [switch]$NoBrowser,
  [switch]$NoPackages,
  [switch]$NoAutostart,
  [switch]$NoKsm,
  [string]$Ksm = "auto",
  # xcbuild needs ninja for React Native and Expo CocoaPods workspaces.
  [string]$Packages = "binutils git unzip gnupg2 build-essential libcurl4-openssl-dev libedit2 libpython3-dev libsqlite3-0 libxml2-dev libncurses-dev libz3-dev pkg-config tzdata zlib1g-dev libncurses6 libssl-dev liblzma-dev zip poppler-utils libheif-examples libheif-plugin-libde265 librsvg2-bin python3-venv python3-pip libbz2-dev libsqlite3-dev libusb-1.0-0-dev uuid-dev ffmpeg ninja-build curl bzip2 fuse3 python3 iproute2",
  [switch]$DryRun,
  [switch]$Uninstall
)

# Flag values take precedence. Keep the resolved settings together so RunOnce can replay them even after | iex.
$settings = @{}
$envNames = @{
  Distro='DISTRO'; From='FROM'; Url='BASE_URL'; Repo='REPO'; Version='VERSION'; X86Sim='X86SIM'
  X86SimFrom='X86SIM_FROM'; X86SimUrl='X86SIM_URL'; X86SimRepo='X86SIM_REPO'; X86SimVersion='X86SIM_VERSION'
  X86SimDir='X86SIM_DIR'; LinuxUser='LINUX_USER'; UbuntuImageBase='UBUNTU_IMAGE_BASE'
  LibimobiledeviceBase='LIBIMOBILEDEVICE_BASE'; Xcode='XCODE'; RebuildXcode='REBUILD_XCODE'; IOS='IOS'; Android='ANDROID'; PanelPort='PANEL_PORT'
  Pools='POOLS'; PoolReserveMiB='POOL_RESERVE_MIB'; PoolIOSMiB='POOL_IOS_MIB'; PoolAndroidMiB='POOL_ANDROID_MIB'; WslMemoryGB='WSL_MEMORY_GB'
  ReadyTimeoutSeconds='READY_TIMEOUT_SECONDS'; ReadyPollSeconds='READY_POLL_SECONDS'
  ReadyProbeSeconds='READY_PROBE_SECONDS'; ReadyStallSeconds='READY_STALL_SECONDS'
  DevicePort='DEVICE_PORT'; ServePort='SERVE_PORT'; IOSWaitSeconds='IOS_WAIT_SECONDS'; XcodeTimeoutSeconds='XCODE_TIMEOUT_SECONDS'
  NoKeepRunning='NO_KEEP_RUNNING'; NoBrowser='NO_BROWSER'; NoPackages='NO_PACKAGES'; NoAutostart='NO_AUTOSTART'; NoKsm='NO_KSM'; Ksm='KSM'
  Packages='X86SIM_PACKAGES'; DryRun='DRY_RUN'; Uninstall='UNINSTALL'
}
foreach ($name in $envNames.Keys) {
  $value = Get-Variable -Name $name -ValueOnly
  $envName = 'GRAFTDECK_' + $envNames[$name]
  $override = [Environment]::GetEnvironmentVariable($envName)
  if ($value -is [switch]) {
    $value = [bool]$value
    if (-not $PSBoundParameters.ContainsKey($name) -and $override) {
      if ($override -notmatch '^(0|1|true|false|yes|no)$') { throw "$envName must be 0 or 1" }
      $value = $override -match '^(1|true|yes)$'
    }
  } elseif (-not $PSBoundParameters.ContainsKey($name) -and $override) {
    if ($value -is [int]) { $value = [int]$override } else { $value = $override }
  }
  $settings[$name] = $value
}
$settings.AcceptAndroidSdkLicense = [bool]$AcceptAndroidSdkLicense
$settings.PoolsSpecified = $PSBoundParameters.ContainsKey('Pools')
$settings.DistroSpecified = $PSBoundParameters.ContainsKey('Distro') -or [bool]$env:GRAFTDECK_DISTRO

# Use a script block with explicit settings so its body can also be saved and run at the next Windows sign-in.
& {
param([hashtable]$settings, [switch]$Resuming)
$ErrorActionPreference = 'Stop'
# Over SSH Windows PowerShell writes progress records to stderr as CLIXML (a bare "#< CLIXML" line after step 1 on a
# Windows 11 test PC, 12 Dec 2026; which call wrote it is unproven). Only this block's scope, not the caller's session.
$ProgressPreference = 'SilentlyContinue'
$scriptBlock = $MyInvocation.MyCommand.ScriptBlock
if (-not $Resuming) {
  $settings.ScriptDir = if ($scriptBlock.File) { Split-Path -Parent $scriptBlock.File } else { '' }
}
foreach ($name in $settings.Keys) { Set-Variable -Name $name -Value $settings[$name] }

# Every run keeps a transcript and names it first: over SSH a dropped connection leaves the installer running with
# nowhere to print (a Windows 11 test PC, 12 Dec 2026), and the transcript is the way back in. Like the panel's token
# file it holds the first-visit setup code, in this Windows user's own folder.
$installLog = ''
$transcribing = $false
try {
  $installLog = Join-Path $env:LOCALAPPDATA ('graftdeck\install-{0:yyyyMMdd-HHmmss}.log' -f (Get-Date))
  New-Item -ItemType Directory -Force -Path (Split-Path -Parent $installLog) | Out-Null
  Start-Transcript -LiteralPath $installLog | Out-Null
  if (-not (Test-Path -LiteralPath $installLog -PathType Leaf)) { throw "Could not write $installLog." }
  $transcribing = $true
  Write-Host "  Log of this run: $installLog"
} catch {
  try { Stop-Transcript | Out-Null } catch { }
  Write-Warning "This run keeps no log. $($_.Exception.Message)"
}
$installError = $null
# The rest of the block runs inside this try, so the transcript ends on every return and error.
try {

# Keep the script ASCII so Windows PowerShell can read it without a BOM.
$iosPanelPage = "Platforms $([char]0x203A) iOS"
$androidPanelPage = "Platforms $([char]0x203A) Android"
# The Graftdeck release key (internal/release/release.pub, the key `graftdeck update` and install.sh trust too).
# scripts/release.sh writes it here in a release's install.ps1, inside this block so a resumed run keeps it; run from a
# checkout, install.ps1 reads the checkout's file.
$releaseKey = ''
if (-not $releaseKey -and $ScriptDir) {
  $keyFile = Join-Path $ScriptDir '..\internal\release\release.pub'
  if (Test-Path -LiteralPath $keyFile -PathType Leaf) {
    $releaseKey = ((Get-Content -LiteralPath $keyFile -TotalCount 1) -split '\s+')[0..1] -join ' '
  }
}

function Step([int]$n, [string]$message) { Write-Host "`n[$n/8] $message" -ForegroundColor Cyan }
function Say([string]$message) { Write-Host "  $message" }
function Clean($lines) { (($lines -join "`n") -replace "`0", '').Trim() }

# Windows PowerShell 5.1 can turn redirected native stderr into a terminating NativeCommandError under Stop.
# Native arguments must contain no literal double quotes. Pass paths as individual arguments to --exec.
function Native([string]$Program, [string[]]$Arguments, [switch]$Live, [string]$Log) {
  foreach ($arg in $Arguments) {
    if ($arg.Contains('"')) { throw "A native argument for $Program contains a double quote. Check the installer settings." }
  }
  $ErrorActionPreference = 'Continue'
  if ($Live) {
    $writer = if ($Log) { [IO.StreamWriter]::new($Log, $false, [Text.Encoding]::UTF8) }
    try {
      & $Program @Arguments 2>&1 | ForEach-Object {
        $line = "$_" -replace "`0", ''
        if ($writer) { $writer.WriteLine($line) }
        Write-Host $line
      }
      $code = $LASTEXITCODE
    } finally {
      if ($writer) { $writer.Dispose() }
    }
    return @{ Code = $code; Out = '' }
  }
  $lines = & $Program @Arguments 2>&1 | ForEach-Object { "$_" }
  $code = $LASTEXITCODE
  return @{ Code = $code; Out = (Clean $lines) }
}
function Wsl([string[]]$Arguments, [switch]$Root, [switch]$Live, [string]$Log) {
  $pre = @('-d', $Distro)
  if ($Root) { $pre += @('-u', 'root') }
  Native 'wsl.exe' ($pre + @('--cd', '~', '--exec') + $Arguments) -Live:$Live -Log $Log
}
function Require($result, [string]$action) {
  if ($result.Code -ne 0) { throw "$action failed (exit $($result.Code)). $($result.Out)" }
  return $result.Out
}

if ($Distro -notmatch '^[a-zA-Z0-9][a-zA-Z0-9._ -]{0,63}$' -or $Distro.EndsWith('.') -or $Distro.EndsWith(' ')) {
  throw 'Use a distro name with letters, digits, dots, underscores, hyphens or spaces.'
}
if ($Distro -match '^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(\.|$)') { throw "Choose a different distro name than $Distro." }
$localData = Join-Path $env:LOCALAPPDATA 'graftdeck'
$state = Join-Path $localData "install\$Distro"
$target = Join-Path $localData "wsl\$Distro"
# Over SSH Windows gives no shell folders (GetFolderPath('Startup') was empty on a Windows 11 test PC, 12 Dec 2026): use the
# folder's fixed place under the roaming profile then.
$startupDir = [Environment]::GetFolderPath('Startup')
if (-not $startupDir) { $startupDir = Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Startup' }
$startup = Join-Path $startupDir "Graftdeck-$Distro.vbs"
$runOnce = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\RunOnce'
$entryName = "Graftdeck-$Distro"

function Clear-Continuation {
  if (Test-Path -LiteralPath $runOnce) { Remove-ItemProperty -LiteralPath $runOnce -Name $entryName -ErrorAction SilentlyContinue }
  $resume = Join-Path $state 'resume.ps1'
  if (Test-Path -LiteralPath $resume) { Remove-Item -LiteralPath $resume -Force }
}

$distroList = if (Get-Command wsl.exe -ErrorAction SilentlyContinue) { Native 'wsl.exe' @('--list', '--quiet') }
$exists = $distroList -and $distroList.Code -eq 0 -and (($distroList.Out -split '\r?\n').Trim() -contains $Distro)
if ($Uninstall) {
  # only a distro this installer imported (its files in its own folder): a distro of the same name made another way
  # is the user's to remove (wsl --unregister deletes all its files)
  $registered = Get-ChildItem 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss' -ErrorAction SilentlyContinue |
    Get-ItemProperty | Where-Object { $_.DistributionName -eq $Distro }
  if ($registered -and (($registered.BasePath -replace '^\\\\\?\\', '').TrimEnd('\') -ne $target)) {
    throw "$Distro was not made by this installer (its files are in $($registered.BasePath)). If you mean to delete it and all its files, run: wsl --unregister $Distro"
  }
  if ($DryRun) { Say "Would unregister $Distro and remove its Startup and RunOnce entries."; return }
  if ((Read-Host "Type $Distro to permanently delete the distro and all its Linux files") -cne $Distro) {
    Say 'Uninstall cancelled.'
    return
  }
  if ($exists) { $null = Require (Native 'wsl.exe' @('--unregister', $Distro)) "Unregistering $Distro" }
  elseif ($registered) { throw "Cannot unregister $Distro. WSL did not list it. $($distroList.Out)" }
  if (Test-Path -LiteralPath $startup) { Remove-Item -LiteralPath $startup -Force }
  Clear-Continuation
  Say "Uninstalled $Distro. Your .wslconfig is still in place."
  return
}

if ($Repo -and $Repo -notmatch '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$') { throw 'Use -Repo OWNER/NAME.' }
if ($Version -notmatch '^[A-Za-z0-9][A-Za-z0-9._+-]*$') { throw 'Use -Version latest or a release tag.' }
if ($X86Sim -notin @('auto', 'yes', 'no')) { throw 'Use -X86Sim auto, yes or no.' }
if ($Android -notin @('emulator', 'cuttlefish', 'no', 'ask', 'auto', 'yes')) {
  throw 'Use -Android emulator, cuttlefish, no, ask, auto or yes.'
}
$androidSdkTerms = 'https://developer.android.com/studio/terms'
$androidInteractive = (-not $DryRun -and [Environment]::UserInteractive -and -not [Console]::IsInputRedirected -and
  -not ($env:SSH_CONNECTION -or $env:SSH_TTY -or $env:CI) -and
  -not ([Environment]::GetCommandLineArgs() -match '^[-/]noni(?:nteractive)?$'))
if ($Android -eq 'emulator' -and -not $androidInteractive -and -not $AcceptAndroidSdkLicense) {
  throw "-Android emulator requires -AcceptAndroidSdkLicense when running without a prompt. Review $androidSdkTerms"
}
function Resolve-Android {
  $choice = $Android.ToLowerInvariant()
  if ($choice -eq 'ask') {
    if (-not $androidInteractive) {
      Say 'Android skipped. To add it, run again with -Android emulator -AcceptAndroidSdkLicense or -Android cuttlefish.'
      return 'no'
    }
    if ((Read-Host "Install Android in this PC's WSL distro? [y/N]") -notmatch '^\s*(y|yes|e|evet)\s*$') { return 'no' }
    $choice = 'yes'
  }
  if ($choice -eq 'auto') { return 'cuttlefish' }
  if ($choice -eq 'emulator' -and $AcceptAndroidSdkLicense) {
    Say "Android SDK License Agreement accepted via -AcceptAndroidSdkLicense ($androidSdkTerms)."
    return 'emulator'
  }
  if ($choice -in @('yes', 'emulator')) {
    if (-not $androidInteractive) {
      Say "No Android SDK licence prompt in this run. Selecting Cuttlefish. To install the Emulator unattended, use -Android emulator -AcceptAndroidSdkLicense after reviewing $androidSdkTerms."
      return 'cuttlefish'
    }
    Say 'Android SDK License Agreement. Google grants limited use of the SDK to develop for compatible Android devices. It restricts redistribution and requires compliance with applicable law.'
    Say "Full agreement: $androidSdkTerms"
    if ((Read-Host "Accept Google's Android SDK licence and install the Emulator? [y/N]") -match '^\s*(y|yes|e|evet)\s*$') { return 'emulator' }
    Say 'Android SDK licence declined.'
    return 'cuttlefish'
  }
  return $choice
}
function Describe-Android([string]$engine) {
  if ($engine -eq 'no') { Say 'Skip Android installation.'; return }
  Say "Installing Android ($engine) on the engine host inside this PC's WSL distro. The browser connects to its devices."
  if ($engine -eq 'cuttlefish') {
    Say 'The Cuttlefish image comes from Google (ci.android.com). Using it means agreeing to the Google Terms of Service (https://policies.google.com/terms).'
    Say "You can switch to Google's Emulator later in Engines $([char]0x203A) Android in the panel or by rerunning the installer."
  }
}
if ($Ksm -notin @('auto', 'on', 'off')) { throw 'Use -Ksm auto, on or off.' }
if ($NoKsm) {
  if ($Ksm -eq 'on') { throw 'Use -Ksm on or -NoKsm, not both.' }
  $Ksm = 'off'
}
if (($Pools -or $PoolsSpecified) -and $Pools -cnotmatch '\A(?:auto|off|ios=(?:0|[1-9][0-9]{0,8}),android=(?:0|[1-9][0-9]?))\z') {
  throw 'Use -Pools auto, off or "ios=N,android=M".'
}
foreach ($value in @($PoolReserveMiB, $ReadyTimeoutSeconds)) {
  if ($value -lt 0 -or $value -gt 999999999) { throw 'Use nonnegative pool reserve MiB and readiness timeout seconds.' }
}
foreach ($value in @($PoolIOSMiB, $PoolAndroidMiB, $ReadyPollSeconds, $ReadyProbeSeconds, $ReadyStallSeconds)) {
  if ($value -lt 1 -or $value -gt 999999999) { throw 'Use positive per-device memory in MiB and readiness intervals in seconds.' }
}
if ($IOS -notin @('latest', 'none') -and $IOS -cnotmatch '^[0-9]{2}[A-Z][0-9A-Za-z]{2,10}$') { throw 'Use -IOS latest, none or an iOS build such as 24B8117.' }
foreach ($port in @($PanelPort, $DevicePort, $ServePort)) {
  if ($port -ne 0 -and ($port -lt 1024 -or $port -gt 65535)) { throw 'Use a port from 1024 to 65535, or 0 for automatic selection.' }
}
if ($IOSWaitSeconds -lt 0 -or $XcodeTimeoutSeconds -lt 60) { throw 'Use a nonnegative -IOSWaitSeconds and an -XcodeTimeoutSeconds of at least 60.' }
foreach ($name in @('From', 'X86SimFrom', 'Xcode')) {
  $file = $settings[$name]
  if ($file) {
    if (-not (Test-Path -LiteralPath $file -PathType Leaf)) { throw "-$name file was not found: $file" }
    $settings[$name] = (Resolve-Path -LiteralPath $file).Path
    Set-Variable -Name $name -Value $settings[$name]
  }
}
if ($Xcode -and $Xcode -notlike '*.xip') { throw 'Use -Xcode with a downloaded Xcode .xip file.' }
if (-not ($From -or $Url -or $Repo)) { throw 'Run the one-line command from a release, or pass -Repo OWNER/NAME, -From FILE or -Url BASE.' }

$release = if ($Repo) {
  if ($Version -eq 'latest') { "https://github.com/$Repo/releases/latest/download" }
  else { "https://github.com/$Repo/releases/download/$Version" }
}
if (-not $Xcode) {
  $folders = Get-ItemProperty -LiteralPath 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders' -ErrorAction SilentlyContinue
  $downloads = $folders.'{374DE290-123F-4565-9164-39C4925E467B}'
  if ($downloads) { $downloads = [Environment]::ExpandEnvironmentVariables($downloads) }
  else { $downloads = Join-Path $env:USERPROFILE 'Downloads' }
  $Xcode = (Get-ChildItem -LiteralPath $downloads -Filter 'Xcode_*.xip' -File -ErrorAction SilentlyContinue |
    Sort-Object LastWriteTime -Descending | Select-Object -First 1).FullName
}
if ($RebuildXcode -and (-not $Xcode -or $X86Sim -eq 'no')) { throw 'Use -RebuildXcode with an Xcode archive and x86sim enabled.' }

# This PC's memory and free disk, read without administrator rights (WMI can refuse a non-admin SSH session).
function HostMemoryGB {
  try {
    Add-Type -AssemblyName Microsoft.VisualBasic
    return [int][math]::Floor((New-Object Microsoft.VisualBasic.Devices.ComputerInfo).TotalPhysicalMemory / 1GB)
  } catch { return 0 }
}
$hostMemoryGB = HostMemoryGB
$freeGB = -1; $wslDrive = '?'
try {
  $driveInfo = New-Object System.IO.DriveInfo ([IO.Path]::GetPathRoot($env:LOCALAPPDATA))
  $wslDrive = $driveInfo.Name.TrimEnd('\'); $freeGB = [int][math]::Floor($driveInfo.AvailableFreeSpace / 1GB)
} catch { }
Say "This PC: $hostMemoryGB GB of memory, $freeGB GB free on $wslDrive (where WSL keeps the distro)."
if ($freeGB -ge 0 -and $freeGB -lt 25) {
  $tooSmall = "Only $freeGB GB is free on $wslDrive. Graftdeck needs about 60 GB there (an iOS runtime takes about 27 GB, Xcode more while it unpacks). Free some space and run the installer again."
  if (-not $DryRun) { throw $tooSmall }
  Write-Warning "$tooSmall (A real run stops here; this dry run shows the rest of the plan.)"
}
if ($freeGB -ge 25 -and $freeGB -lt 60) { Write-Warning "$freeGB GB is free on $wslDrive; about 60 GB is recommended (iOS runtime about 27 GB, Xcode, the Android image about 3 GB)." }
if ($hostMemoryGB -gt 0 -and $hostMemoryGB -lt 16) { Write-Warning "This PC has $hostMemoryGB GB of memory; 16 GB is the minimum for an iPhone simulator, and 32 GB is recommended." }
if ($DryRun) {
  Step 1 'WSL and Ubuntu'; Say "Check WSL2 and import Ubuntu 24.04 as $Distro if needed."
  Step 2 'Linux service'; Say "Configure systemd, linger and WSL idle timeouts (unless skipped)."
  Say "WSL memory limit: -WslMemoryGB $WslMemoryGB (-1: all but 8 GB of this PC's $hostMemoryGB GB when 24 GB or more and no limit is set)."
  Step 3 'Linux packages'; Say 'Install the selected packages and build libimobiledevice 1.4 if needed (unless skipped).'
  $androidEngine = Resolve-Android
  Describe-Android $androidEngine
  if ($androidEngine -eq 'emulator') {
    Say 'Check /dev/kvm, install Java 17 and the SDK command-line tools, and install emulator, platform-tools and the Android 16 (API 36) Google Play image, accepting only the Android SDK licence these packages ask for.'
    Say 'Set backend.android.engine=emulator and configure the Android ready-device pool.'
  } elseif ($androidEngine -eq 'cuttlefish') {
    Say 'Check /dev/kvm, install Cuttlefish and adb, and fetch the Cuttlefish image.'
    Say 'Set backend.android.engine=cuttlefish and configure the Android ready-device pool.'
  }
  Say "Shared device memory (KSM): $Ksm (auto: on unless an earlier choice turned it off; its pages are shared between organizations)."
  Step 4 'Graftdeck'; Say 'Find three unused ports, install Graftdeck and x86sim, and verify the service.'
  Step 5 'Xcode'; Say "Archive: $Xcode. Force rebuild: $RebuildXcode."
  Step 6 'iOS and Android'; Say "Runtime: $IOS. Android image: when Android is installed."
  Step 7 'x86sim Setup'; Say 'Check Setup and mark it done, then apply pool sizes.'
  $poolMode = if ($Pools) { $Pools } else { 'auto' }
  Say "Device pools: $poolMode (engine-host MemTotal in auto mode). Readiness timeout: ${ReadyTimeoutSeconds}s."
  Step 8 'Windows sign-in'; Say 'Add a Startup entry unless skipped and print the panel address.'
  return
}

Step 1 'Set up WSL2 and Ubuntu 24.04'
if (-not $distroList) { throw 'Windows could not find wsl.exe. Use Windows 11 or an up-to-date Windows 10 (2004 or later).' }
$status = if (-not $exists -and $distroList.Code -ne 0) { Native 'wsl.exe' @('--status') }
if ($status -and $status.Code -ne 0) {
  if ($Resuming) { throw "WSL is still unavailable after restart. $($status.Out)" }
  if (-not [Environment]::UserInteractive -or $env:SSH_CONNECTION -or $env:SSH_TTY) {
    throw 'WSL needs a Windows approval prompt. Run this installer in PowerShell on the Windows desktop, then restart when asked.'
  }
  New-Item -ItemType Directory -Path $state -Force | Out-Null
  $savedSettings = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(($settings | ConvertTo-Json -Compress)))
  $body = $scriptBlock.ToString()
  $resumePath = Join-Path $state 'resume.ps1'
  @"
`$values = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('$savedSettings')) | ConvertFrom-Json
`$saved = @{}
foreach (`$p in `$values.PSObject.Properties) { `$saved[`$p.Name] = `$p.Value }
try { & {
$body
} `$saved -Resuming } catch {
  Write-Host `$_.Exception.Message -ForegroundColor Red
  Read-Host 'Press Enter to close this installer window' | Out-Null
  exit 1
}
"@ | Set-Content -LiteralPath $resumePath -Encoding UTF8
  $resumeCommand = 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%LOCALAPPDATA%\graftdeck\install\' + $Distro + '\resume.ps1"'
  if (-not (Test-Path -LiteralPath $runOnce)) { New-Item -Path $runOnce | Out-Null }
  New-ItemProperty -LiteralPath $runOnce -Name $entryName -PropertyType ExpandString -Value $resumeCommand -Force | Out-Null

  Say 'Approve the Windows prompt to enable WSL. The administrator step only installs WSL.'
  $wslInstall = @'
$ErrorActionPreference = 'Continue'
& wsl.exe --install --no-distribution
exit $LASTEXITCODE
'@
  $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($wslInstall))
  try {
    $windowsPowerShell = Join-Path ([Environment]::SystemDirectory) 'WindowsPowerShell\v1.0\powershell.exe'
    $process = Start-Process -FilePath $windowsPowerShell -Verb RunAs -ArgumentList @('-NoProfile', '-EncodedCommand', $encoded) -PassThru
    if (-not $process.WaitForExit(1800000)) { throw 'Windows did not report a WSL setup result within 30 minutes.' }
    if ($process.ExitCode -notin @(0, 3010)) { throw "WSL setup exited with code $($process.ExitCode)." }
  } catch {
    Clear-Continuation
    throw "Windows did not finish installing WSL. $($_.Exception.Message)"
  }
  Say 'Restart Windows, then sign in with this same Windows account. Graftdeck setup will continue automatically.'
  return
}

function Download([string]$address, [string]$destination) {
  Require (Native 'curl.exe' @('-q', '-fsSL', '--globoff', '--proto', '=https', '--proto-redir', '=https',
      '--connect-timeout', '30', '--max-time', '1800', '-o', $destination, $address)) "Downloading $address" | Out-Null
}
function ImportUbuntu {
  $base = $UbuntuImageBase.TrimEnd('/')
  if ($base -notmatch '^https://') { throw 'Use an HTTPS address for -UbuntuImageBase.' }
  $tmp = Join-Path $env:TEMP ('graftdeck-' + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Path $tmp | Out-Null
  try {
    Download "$base/SHA256SUMS" "$tmp\SHA256SUMS"
    $pattern = '^([0-9a-f]{64}) [ *]?(ubuntu-([0-9.]+)-wsl-amd64\.wsl)$'
    $line = Get-Content -LiteralPath "$tmp\SHA256SUMS" | Where-Object { $_ -match $pattern } |
      Sort-Object { [version]($_ -replace $pattern, '$3') } | Select-Object -Last 1
    if (-not $line -or $line -notmatch $pattern) { throw "$base/SHA256SUMS lists no Ubuntu amd64 WSL image." }
    $want = $Matches[1]; $image = $Matches[2]
    Say "Downloading and verifying $image. This can take several minutes."
    Download "$base/$image" "$tmp\$image"
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath "$tmp\$image").Hash -ne $want) { throw "Checksum mismatch for $image." }
    New-Item -ItemType Directory -Force -Path $target | Out-Null
    Require (Native 'wsl.exe' @('--import', $Distro, $target, "$tmp\$image", '--version', '2')) "Importing $Distro" | Out-Null
  } finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force
  }
}

# Update one setting in its own Linux INI section. There are no double quotes in the native argument.
function Set-LinuxIni([string]$section, [string]$key, [string]$value) {
  $edit = 'set -ef; f=/etc/wsl.conf; touch $f; h=''^\[''$1''\][[:space:]]*$''; if grep -Eq $h $f; then sed -i -e ''/''$h''/,/^\[/{/^[[:space:]]*''$2''[[:space:]]*=/d;}'' -e ''/''$h''/a\ ''$2=$3 $f; else printf ''\n[%s]\n%s=%s\n'' $1 $2 $3 >> $f; fi'
  Require (Wsl @('sh', '-c', $edit, 'sh', $section, $key, $value) -Root) "Setting $key in /etc/wsl.conf" | Out-Null
}

if (-not $exists) {
  ImportUbuntu
  $ours = $true
} else {
  $registered = Get-ChildItem 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss' -ErrorAction SilentlyContinue |
    Get-ItemProperty | Where-Object { $_.DistributionName -eq $Distro }
  $ours = $registered -and (($registered.BasePath -replace '^\\\\\?\\', '').TrimEnd('\') -eq $target)
  if (-not $ours -and -not $DistroSpecified) {
    throw "An existing distro named $Distro belongs to another installation. Use -Distro with a new name, or explicitly choose that distro."
  }
  $list = Require (Native 'wsl.exe' @('--list', '--verbose')) 'Checking the distro version'
  if ($list -match "(?m)^\*?\s*$([regex]::Escape($Distro))\s+.+?\s+1\s*$") {
    Say "Converting $Distro to WSL2."
    Require (Native 'wsl.exe' @('--set-version', $Distro, '2') -Live) "Converting $Distro to WSL2" | Out-Null
  }
}
$user = Require (Wsl @('id', '-un')) "Finding the Linux user in $Distro"
$restartDistro = $false
if ($user -eq 'root' -and ($ours -or $LinuxUser)) {
  $user = $LinuxUser
  if (-not $user) {
    $user = $env:USERNAME.ToLowerInvariant() -replace '[^a-z0-9_-]', '-'
    if ($user -notmatch '^[a-z_][a-z0-9_-]{0,31}$' -or $user -eq 'root') { $user = 'graftdeck' }
  }
  if ($user -cnotmatch '^[a-z_][a-z0-9_-]{0,31}$' -or $user -eq 'root') { throw 'Choose a non-root Linux account name with -LinuxUser.' }
  $r = Wsl @('id', '-u', $user) -Root
  if ($r.Code -ne 0) {
    Require (Wsl @('/usr/sbin/useradd', '-m', '-s', '/bin/bash', $user) -Root) "Creating Linux user $user" | Out-Null
  }
  Set-LinuxIni 'user' 'default' $user
  $restartDistro = $true
} elseif ($user -eq 'root') {
  throw "$Distro defaults to root. Pass -LinuxUser to set a non-root default user, or use the dedicated Graftdeck distro."
}
Say "$Distro is registered for this Windows user. Linux user: $user."

Step 2 'Keep the Linux service running'
function Set-Ini([string]$path, [string]$section, [string]$key, [string]$value) {
  $lines = if (Test-Path -LiteralPath $path) { [IO.File]::ReadAllLines($path) }
  $out = New-Object 'System.Collections.Generic.List[string]'
  $inSection = $false
  $added = $false
  foreach ($line in $lines) {
    if ($line -match '^\s*\[([^\]]+)\]\s*$') {
      $inSection = $Matches[1].Trim() -eq $section
      $out.Add($line)
      if ($inSection -and -not $added) { $out.Add("$key=$value"); $added = $true }
    } elseif (-not ($inSection -and $line -match "^\s*$key\s*=")) { $out.Add($line) }
  }
  if (-not $added) {
    if ($out.Count) { $out.Add('') }
    $out.Add("[$section]"); $out.Add("$key=$value")
  }
  if (($out -join "`n") -ceq ($lines -join "`n")) { return $false }
  [IO.File]::WriteAllLines($path, $out)
  return $true
}
$restartWsl = $false
$config = Join-Path $env:USERPROFILE '.wslconfig'
if (-not $NoKeepRunning) {
  $changed1 = Set-Ini $config 'general' 'instanceIdleTimeout' '-1'
  $changed2 = Set-Ini $config 'wsl2' 'vmIdleTimeout' '-1'
  $restartWsl = $changed1 -or $changed2
}
# WSL gives Linux half of this PC's memory by default. With 24 GB or more, the installer raises the limit to all
# but 8 GB, unless a limit is already set in .wslconfig; -WslMemoryGB N sets N, -WslMemoryGB 0 leaves it alone.
$wslMemorySet = (Test-Path -LiteralPath $config) -and [bool](Get-Content -LiteralPath $config | Where-Object { $_ -match '^\s*memory\s*=' })
$wantGB = $WslMemoryGB
if ($wantGB -lt 0) { $wantGB = if (-not $wslMemorySet -and $hostMemoryGB -ge 24) { $hostMemoryGB - 8 } else { 0 } }
if ($wantGB -gt 0) {
  if ($hostMemoryGB -gt 0 -and $wantGB -gt $hostMemoryGB - 4) { throw "-WslMemoryGB $wantGB leaves Windows less than 4 GB of this PC's $hostMemoryGB GB." }
  if (Set-Ini $config 'wsl2' 'memory' "$($wantGB)GB") {
    $restartWsl = $true
    Say "WSL may now use up to $wantGB GB of this PC's $hostMemoryGB GB (half by default). Change it with -WslMemoryGB or in $config."
  }
} elseif ($WslMemoryGB -lt 0 -and -not $wslMemorySet -and $hostMemoryGB -gt 0) {
  $half = [int][math]::Floor($hostMemoryGB / 2)
  Write-Warning "WSL gets half of this PC's memory ($half GB). A simulator with a build needs about 14 GB: close other programs while you use Graftdeck."
}
$pid1 = Require (Wsl @('ps', '-p', '1', '-o', 'comm=')) 'Checking systemd'
if ($pid1 -ne 'systemd') { Set-LinuxIni 'boot' 'systemd' 'true'; $restartDistro = $true }
if ($restartWsl) {
  Say 'Applying .wslconfig. WSL will briefly restart the running distros for this Windows user.'
  $running = Require (Native 'wsl.exe' @('--list', '--running', '--quiet')) 'Listing the running WSL distros'
  Require (Native 'wsl.exe' @('--shutdown')) 'Restarting WSL' | Out-Null
  foreach ($other in ($running -split '\r?\n').Trim()) {
    if ($other -and $other -ne $Distro) {
      $wake = Native 'wsl.exe' @('-d', $other, '--exec', '/bin/true')
      if ($wake.Code -ne 0) { Write-Warning "Could not restart $other. $($wake.Out)" }
    }
  }
} elseif ($restartDistro) {
  Require (Native 'wsl.exe' @('--terminate', $Distro)) "Restarting $Distro" | Out-Null
}
$pid1 = Require (Wsl @('ps', '-p', '1', '-o', 'comm=')) 'Checking systemd after WSL start'
if ($pid1 -ne 'systemd') { throw "systemd did not start in $Distro. Update WSL with 'wsl --update' and try again." }
$uid = Require (Wsl @('id', '-u')) 'Checking the Linux user after WSL start'
$actualUser = Require (Wsl @('id', '-un')) 'Checking the default Linux account'
if ($actualUser -ne $user -or $uid -eq '0') { throw "$Distro did not start as $user." }
$linuxHome = Require (Wsl @('printenv', 'HOME')) "Finding the Linux home for $user"
Require (Wsl @('loginctl', 'enable-linger', $user) -Root) "Enabling linger for $user" | Out-Null
$userEnv = @('env', "XDG_RUNTIME_DIR=/run/user/$uid", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus")
function UserWsl([string[]]$Arguments, [switch]$Live, [string]$Log) { Wsl ($userEnv + $Arguments) -Live:$Live -Log $Log }
$readyBy = [DateTime]::UtcNow.AddSeconds(30)
do {
  $manager = UserWsl @('timeout', '5s', 'systemctl', '--user', 'show-environment')
  if ($manager.Code -eq 0) { break }
  Start-Sleep -Seconds 1
} while ([DateTime]::UtcNow -lt $readyBy)
Require $manager "Connecting to $user's systemd manager" | Out-Null
Say 'systemd and the Linux user service manager are ready.'

function WinToWsl([string]$path) {
  Require (Wsl @('wslpath', '-a', ($path -replace '\\', '/'))) "Opening $path in WSL"
}
# What install.ps1 downloads from a release runs in the distro, some of it as root, so it is checked the way install.sh
# checks the graftdeck binary: the release's SHA256SUMS must carry the release key's signature (checked by Windows' own
# OpenSSH ssh-keygen.exe) and list the file's SHA-256. $releaseSums keeps the checked list for the rest of the run.
$releaseSums = @{}
function Find-SshKeygen {
  # Windows 10 and 11 ship OpenSSH Client as an optional feature, in System32\OpenSSH. A 32-bit PowerShell sees
  # SysWOW64 as System32, which has no OpenSSH; Sysnative is System32 from there.
  $dirs = @("$env:SystemRoot\System32\OpenSSH")
  if (-not [Environment]::Is64BitProcess) { $dirs = @("$env:SystemRoot\Sysnative\OpenSSH") + $dirs }
  foreach ($dir in $dirs) {
    $exe = Join-Path $dir 'ssh-keygen.exe'
    if (Test-Path -LiteralPath $exe -PathType Leaf) { return $exe }
  }
  $found = Get-Command 'ssh-keygen.exe' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
  if ($found) { return $found.Source }
  throw ('Checking the release signature needs ssh-keygen.exe from Windows'' OpenSSH Client. Add OpenSSH Client in Settings > ' +
    'System > Optional features, or in an administrator PowerShell: Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0')
}
# ssh-keygen -Y verify reads SHA256SUMS on stdin, and the signature covers its bytes exactly. A PowerShell pipe
# re-encodes text, and .NET's Process.StandardInput is a text writer that can put a byte-order mark first
# (dotnet/runtime#16174), so Start-Process hands ssh-keygen.exe the file itself as its stdin handle (on Windows it opens
# the file for CreateProcess: SetStartupInfo in PowerShell's Process.cs). Reading $process.Handle before the wait keeps
# the exit code, which a process started with -NoNewWindow or redirections otherwise loses (PowerShell/PowerShell#5421).
function Test-ReleaseSignature([string]$dir) {
  # Windows file names cannot hold double quotes, so quoting each path is enough.
  $arguments = '-Y verify -f "{0}\allowed_signers" -I graftdeck -n release@graftdeck -s "{0}\SHA256SUMS.sig"' -f $dir
  $redirect = @{ RedirectStandardInput = "$dir\SHA256SUMS"; RedirectStandardOutput = "$dir\verify.out"; RedirectStandardError = "$dir\verify.err" }
  $process = Start-Process -FilePath (Find-SshKeygen) -ArgumentList $arguments -NoNewWindow -PassThru @redirect
  $null = $process.Handle
  if (-not $process.WaitForExit(60000)) {
    $process.Kill()
    throw 'ssh-keygen.exe did not finish checking the release signature within a minute.'
  }
  $said = foreach ($file in @("$dir\verify.out", "$dir\verify.err")) { Get-Content -LiteralPath $file -ErrorAction SilentlyContinue }
  return @{ Code = $process.ExitCode; Out = (Clean $said) }
}
function Release-Sums {
  if ($releaseSums.Count) { return $releaseSums }
  if (-not $releaseKey) {
    throw 'This install.ps1 has no release key to check downloads with. Use the install.ps1 of a release, or scripts\install.ps1 in a checkout.'
  }
  $dir = Join-Path $env:TEMP ('graftdeck-' + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Path $dir | Out-Null
  try {
    Download "$release/SHA256SUMS" "$dir\SHA256SUMS"
    try { Download "$release/SHA256SUMS.sig" "$dir\SHA256SUMS.sig" }
    catch {
      throw ("Could not download $release/SHA256SUMS.sig, so its files cannot be proven to be a Graftdeck release. Releases " +
        "v0.9.0-rc.1 to v0.9.0-rc.7 were published before releases were signed and have none: use a signed release (-Version vX.Y.Z, or that " +
        "release's one-line command). $($_.Exception.Message)")
    }
    [IO.File]::WriteAllText("$dir\allowed_signers", "graftdeck namespaces=`"release@graftdeck`" $releaseKey`n", [Text.Encoding]::ASCII)
    $check = Test-ReleaseSignature $dir
    if ($check.Code -ne 0) {
      # ssh-keygen -Y verify came with OpenSSH 8.1 (openssh-portable commit 2a9c9f7272, between V_8_0_P1 and
      # V_8_1_P1); an older ssh-keygen.exe answers with its usage.
      if ($check.Out -match 'unknown option|illegal option|usage:') {
        throw "ssh-keygen.exe is too old to check signatures (-Y verify needs OpenSSH 8.1 or later): update Windows' OpenSSH Client. $($check.Out)"
      }
      throw "$release/SHA256SUMS.sig is not the Graftdeck release key's signature of SHA256SUMS: nothing from this release was run. $($check.Out)"
    }
    foreach ($line in [IO.File]::ReadAllLines("$dir\SHA256SUMS")) {
      if ($line -match '^([0-9a-fA-F]{64}) [ *](.+)$') { $releaseSums[$Matches[2]] = $Matches[1].ToLowerInvariant() }
    }
  } finally {
    Remove-Item -LiteralPath $dir -Recurse -Force
  }
  Say "Checked the signature of $release/SHA256SUMS with the Graftdeck release key."
  return $releaseSums
}
function StageScript([string]$name) {
  $out = "$temp/$name"
  $local = if ($ScriptDir) { Join-Path $ScriptDir $name }
  if ($local -and (Test-Path -LiteralPath $local -PathType Leaf)) {
    $source = WinToWsl $local
  } elseif ($release) {
    $source = "$temp/$name.download"
    $address = "$release/$name"
    $expected = (Release-Sums)[$name]
    if (-not $expected) { throw "$release/SHA256SUMS does not list $name." }
    Require (Wsl @('curl', '-q', '-fsSL', '--globoff', '--proto', '=https', '--proto-redir', '=https',
        '--connect-timeout', '30', '--max-time', '120', '-o', $source, $address)) "Downloading $address" | Out-Null
    $got = ((Require (Wsl @('sha256sum', '--', $source)) "Checking $name") -split '\s+')[0]
    if ($got -ne $expected) { throw "Checksum mismatch for $name from $address (SHA256SUMS has $expected, the download $got): not run." }
  } else { throw "Put $name beside install.ps1 or pass -Repo OWNER/NAME." }
  Require (Wsl @('sh', '-c', 'tr -d ''\r'' < $1 > $2', 'sh', $source, $out)) "Staging $name" | Out-Null
  return $out
}

Step 3 'Install Linux dependencies'
$temp = Require (Wsl @('mktemp', '-d')) 'Creating a temporary installer folder'
try {
  $installer = StageScript 'install.sh'
  $graftHome = "$linuxHome/.graftdeck"
  $bin = "$linuxHome/.local/bin/graftdeck"
  $configPath = "$graftHome/graftdeck.json"
  $graftdeck = @('env', "GRAFTDECK_HOME=$graftHome", "GRAFTDECK_CONFIG=$configPath", $bin)
  $existing = $null
  $r = Wsl @('test', '-f', $configPath)
  if ($r.Code -eq 0) {
    $read = Wsl ($graftdeck + 'config')
    if ($read.Code -eq 0) { $existing = $read.Out | ConvertFrom-Json }
    else {
      # graftdeck itself is missing or broken (an interrupted run): its own settings file still has the ports
      Say "graftdeck could not print its settings (exit $($read.Code)); reading $configPath instead."
      $raw = Require (Wsl @('cat', '--', $configPath)) 'Reading the existing Graftdeck settings'
      $existing = (($raw -split '\r?\n') | Where-Object { $_ -notmatch '^\s*//' }) -join "`n" | ConvertFrom-Json
    }
  }
  elseif ($r.Code -ne 1) { Require $r 'Checking the existing Graftdeck settings' | Out-Null }

  $oldService = UserWsl @('systemctl', '--user', 'show', '-p', 'LoadState', '--value', 'graftdeck.service')
  function Pause-InstalledService {
    Require (UserWsl @('timeout', '120s', 'env', 'GRAFTDECK_ANDROID=0', 'bash', $installer, '--pause-pools')) 'Pausing device pools for installation' | Out-Null
    if ($existing -and $existing.backend.x86sim.command) {
      # x86sim serve outlives Graftdeck. Use the existing AppImage setting so stopping it works without FUSE.
      $stopArgs = @('timeout', '30s', 'env')
      $appImageSetting = Wsl @('test', '-f', "$linuxHome/.config/systemd/user/graftdeck.service.d/80-graftdeck-appimage.conf")
      if ($appImageSetting.Code -eq 0) { $stopArgs += 'APPIMAGE_EXTRACT_AND_RUN=1' }
      $stopServe = UserWsl ($stopArgs + @($existing.backend.x86sim.command) + @('serve', 'stop'))
      if ($stopServe.Code -ne 0) { Say "x86sim serve was not stopped (exit $($stopServe.Code)): $($stopServe.Out)" }
    }
  }
  Pause-InstalledService

  if ($NoPackages -or $X86Sim -eq 'no') { Say 'Package installation skipped.' }
  else {
    $want = @($Packages -split '\s+' | Where-Object { $_ })
    foreach ($package in $want) {
      if ($package -notmatch '^[a-z0-9][a-z0-9+.:=-]*$' -or $package -match '^libimobiledevice-dev($|[:=])') {
        throw "Unsupported -Packages entry: $package. Use the build helper for libimobiledevice."
      }
    }
    # install.sh checks a downloaded graftdeck's release signature with ssh-keygen, from openssh-client.
    if (-not $From) { $want += 'openssh-client' }
    $apt = @('timeout', '--kill-after=15s', '1800s', 'env', 'DEBIAN_FRONTEND=noninteractive', 'apt-get', '-o', 'Acquire::http::Timeout=60', '-o', 'Acquire::https::Timeout=60')
    Require (Wsl ($apt + @('update', '-q')) -Root -Live) 'Updating the Ubuntu package list' | Out-Null
    Require (Wsl ($apt + @('install', '-y', '-q', '--') + $want) -Root -Live) 'Installing Ubuntu packages' | Out-Null
    $pkg = Wsl @('pkg-config', '--atleast-version=1.4', 'libimobiledevice-1.0')
    if ($pkg.Code -ne 0) {
      Say 'Building libimobiledevice 1.4 for Xcode source builds.'
      $helper = StageScript 'build-libimobiledevice.sh'
      $build = @('timeout', '--kill-after=15s', '1800s', 'env')
      if ($LibimobiledeviceBase) { $build += "GRAFTDECK_LIBIMOBILEDEVICE_BASE=$LibimobiledeviceBase" }
      Require (Wsl ($build + @('bash', $helper)) -Root -Live) 'Building libimobiledevice' | Out-Null
      Require (Wsl @('pkg-config', '--atleast-version=1.4', 'libimobiledevice-1.0')) 'Finding libimobiledevice 1.4 as the Linux user' | Out-Null
    }
    $imd = Require (Wsl @('pkg-config', '--modversion', 'libimobiledevice-1.0')) 'Checking libimobiledevice'
    Say "Linux packages installed. libimobiledevice: $imd."
    # Xcode runs "#!/bin/sh" script phases with macOS's /bin/sh, which is bash; Ubuntu's is dash, and CocoaPods'
    # scripts (every React Native app) stop at "set: Illegal option -o pipefail" (a Windows 11 PC, 13 Dec 2026).
    # This distro is Graftdeck's own, so its /bin/sh becomes bash (a dpkg diversion, which package updates keep).
    # (no double quotes: Native refuses them in arguments for wsl.exe)
    $sh = 'if [ $(readlink -f /bin/sh) != /usr/bin/bash ]; then dpkg-divert --local --rename --divert /usr/bin/sh.distrib --add /usr/bin/sh >/dev/null && ln -sf bash /usr/bin/sh; fi; sh -c ''set -o pipefail'''
    Require (Wsl @('sh', '-c', $sh) -Root) 'Making /bin/sh bash, as on a Mac' | Out-Null
  }
  # x86sim's pool devices share their identical memory pages through KSM, which the kernel keeps off until root turns
  # it on: three idle iPhones used 3,229 MB without it and 2,407 MB with it (a Windows 11 test PC, 13 Dec 2026). A
  # tmpfiles.d entry turns it on whenever WSL starts. The pages are shared between organizations too, so the person
  # installing chooses: -Ksm auto (the default) turns it on unless that file says an earlier choice
  # turned it off, -Ksm on turns it on in any case, -Ksm off (or -NoKsm) leaves it off or turns it off again. Engines
  # shows the state, the command for the other choice, and warns when more than one organization shares the devices.
  $ksmShared = 'Pool devices of every organization on this host share these pages, so code in one organization''s device could learn by timing what another''s holds.'
  if ($Ksm -eq 'off') {
    # turns off what an earlier run turned on: 2 unmerges the pages KSM already shares, and then run 0 in the file keeps
    # it off when WSL starts (written after the unmerge, so a failed one is tried again on the next run). A KSM that
    # this file did not turn on is left as it is.
    $ksmOff = '[ -w /sys/kernel/mm/ksm/run ] || exit 0; c=/etc/tmpfiles.d/graftdeck-ksm.conf; grep -q ''run - - - - 1'' $c 2>/dev/null || exit 0; echo 2 > /sys/kernel/mm/ksm/run && printf ''w /sys/kernel/mm/ksm/run - - - - 0\n'' > $c'
    Require (Wsl @('sh', '-c', $ksmOff) -Root) 'Turning off shared memory for pool devices (KSM)' | Out-Null
    Say 'Shared device memory (KSM) is off. It saves about a quarter of the pool iPhones'' memory; for a host that one organization uses, run the installer again with -Ksm on.'
  } elseif ($X86Sim -ne 'no') {
    # an operator who turned it off (run 0 in that file, as Engines says) keeps it off, unless -Ksm on
    $ksmKeep = if ($Ksm -eq 'on') { '' } else { 'if [ -e $c ] && ! grep -q ''run - - - - 1'' $c; then echo kept-off; exit 0; fi; ' }
    $ksmOn = '[ -w /sys/kernel/mm/ksm/run ] || { echo unavailable; exit 0; }; c=/etc/tmpfiles.d/graftdeck-ksm.conf; ' + $ksmKeep + 'printf ''w /sys/kernel/mm/ksm/pages_to_scan - - - - 100\nw /sys/kernel/mm/ksm/run - - - - 1\n'' > /etc/tmpfiles.d/graftdeck-ksm.conf && systemd-tmpfiles --create /etc/tmpfiles.d/graftdeck-ksm.conf && echo on'
    $ksmState = Require (Wsl @('sh', '-c', $ksmOn) -Root) 'Turning on shared memory for pool devices (KSM)'
    switch -Regex ($ksmState) {
      'kept-off' { Say 'Shared device memory (KSM) stays off, as an earlier choice set it. Run the installer with -Ksm on to turn it on.' }
      'unavailable' { Say 'This WSL kernel has no shared device memory (KSM).' }
      default { Say "Shared device memory (KSM) is on: three idle iPhones used about a quarter less memory. $ksmShared If organizations that do not trust each other will use this host, run the installer again with -Ksm off." }
    }
  }

  # Every iPhone's own processes (notifyd, syslogd and more) and each Android device take inotify instances, all counted
  # against one limit per user for the whole WSL kernel (128 by default). On a Windows 11 test PC (15 Dec 2026) the main
  # distro with two pool iPhones and an Android spare used 91, and another distro's user manager then failed to start
  # ("Failed to create control group inotify object: Too many open files"), so its graftdeck service never came up. A
  # sysctl.d entry raises the limit whenever WSL starts; a limit of 1024 or more is never lowered.
  $inotifyUp = 'c=/etc/sysctl.d/60-graftdeck-inotify.conf; n=$(cat /proc/sys/fs/inotify/max_user_instances); if [ $n -ge 1024 ]; then echo $n; exit 0; fi; printf ''fs.inotify.max_user_instances = 1024\n'' > $c && sysctl -q -p $c && cat /proc/sys/fs/inotify/max_user_instances'
  $inotifyLimit = (Require (Wsl @('sh', '-c', $inotifyUp) -Root) 'Raising the inotify instance limit for devices' | Out-String).Trim()
  Say "Devices may open up to $inotifyLimit inotify instances (the default 128 ran out with two iPhones and an Android device)."

  # Both Android engines need KVM inside WSL.
  $androidEngine = Resolve-Android
  if ($androidEngine -ne 'no') {
    $kvm = Wsl @('test', '-c', '/dev/kvm')
    if ($kvm.Code -ne 0) {
      $note = 'Android needs /dev/kvm in WSL (nested virtualization: Windows 11 and virtualization on in the firmware).'
      if ($Android -notin @('ask', 'auto') -or $androidEngine -eq 'emulator') { throw $note }
      Say "$note Android skipped."
      $androidEngine = 'no'
    } else {
      Describe-Android $androidEngine
      $helper = StageScript 'install-android.sh'
      $androidHostArgs = @('timeout', '--kill-after=15s', '1800s', 'bash', $helper, $user)
      if ($androidEngine -eq 'emulator') { $androidHostArgs += '--emulator' }
      Require (Wsl $androidHostArgs -Root -Live) 'Installing Android host prerequisites' | Out-Null
      # a running user manager keeps the groups it started with, and the service gets them from it (seen on a Windows 11 test PC,
      # 12 Dec 2026: /dev/kvm denied to the service until user@UID restarted)
      $fresh = Wsl @('sh', '-c', 'pid=$(systemctl show -p MainPID --value user@$1.service) && kvm=$(getent group kvm | cut -d: -f3) && grep ^Groups: /proc/$pid/status | grep -qw $kvm', 'sh', $uid) -Root
      if ($fresh.Code -ne 0) {
        Say "Restarting $user's service manager so services get the new groups."
        Require (Wsl @('systemctl', 'restart', "user@$uid.service") -Root) "Restarting $user's service manager" | Out-Null
        $readyBy = [DateTime]::UtcNow.AddSeconds(30)
        do {
          $manager = UserWsl @('timeout', '5s', 'systemctl', '--user', 'show-environment')
          if ($manager.Code -eq 0) { break }
          Start-Sleep -Seconds 1
        } while ([DateTime]::UtcNow -lt $readyBy)
        Require $manager "Connecting to $user's systemd manager" | Out-Null
        # The enabled service can start again when the user manager comes back.
        Pause-InstalledService
      }
    }
  }

  Step 4 'Start Graftdeck and verify this panel'
  if ($X86Sim -ne 'no') {
    $dropInDir = "$linuxHome/.config/systemd/user/graftdeck.service.d"
    $dropIn = "$dropInDir/80-graftdeck-appimage.conf"
    $fuse = Wsl @('sh', '-c', 'test -r /dev/fuse && test -w /dev/fuse && { command -v fusermount3 || command -v fusermount; }')
    if ($fuse.Code -ne 0) {
      $userEnv += 'APPIMAGE_EXTRACT_AND_RUN=1'
      Require (Wsl @('mkdir', '-p', '--', $dropInDir)) 'Preparing the AppImage service settings' | Out-Null
      Require (Wsl @('sh', '-c', 'printf ''[Service]\nEnvironment=APPIMAGE_EXTRACT_AND_RUN=1\n'' > $1', 'sh', $dropIn)) 'Setting up x86sim without FUSE' | Out-Null
      Say 'x86sim will unpack its AppImage because FUSE is unavailable in this distro.'
    } else {
      Require (Wsl @('rm', '-f', '--', $dropIn)) 'Clearing the AppImage extraction fallback' | Out-Null
    }
  }
  function Preferred-Port([int]$requested, [string]$listen, [int]$fallback) {
    if ($requested) { return $requested }
    if ($listen -match ':([0-9]+)$' -and [int]$Matches[1] -ge 1024 -and [int]$Matches[1] -le 65535) { return [int]$Matches[1] }
    return $fallback
  }
  $wanted = @(
    (Preferred-Port $PanelPort $existing.panel.listen 7390),
    (Preferred-Port $DevicePort $existing.panel.device_listen 7391),
    (Preferred-Port $ServePort $existing.backend.x86sim.serve.listen 7380)
  )
  $engineHost = @('--home', $graftHome, '--prefix', "$linuxHome/.local/bin", '--x86sim', $X86Sim)
  if ($IOS -eq 'none') { $engineHost += '--skip-ios-ready' }
  $readyArgs = @('--ready-timeout-seconds', "$ReadyTimeoutSeconds")
  $readyEnv = @("GRAFTDECK_READY_POLL_SECONDS=$ReadyPollSeconds", "GRAFTDECK_READY_PROBE_SECONDS=$ReadyProbeSeconds",
    "GRAFTDECK_READY_STALL_SECONDS=$ReadyStallSeconds")
  $argsSh = $engineHost + $readyArgs + @('--backend', 'x86sim', '--no-check', '--defer-pools')
  $poolArgs = @('--pool-reserve-mib', "$PoolReserveMiB", '--pool-ios-mib', "$PoolIOSMiB", '--pool-android-mib', "$PoolAndroidMiB")
  if ($Pools) { $poolArgs += @('--pools', $Pools) }
  if ($From) { $argsSh += @('--from', (WinToWsl $From)) }
  if ($Url) { $argsSh += @('--url', $Url) }
  if ($Repo) { $argsSh += @('--repo', $Repo, '--version', $Version) }
  if ($X86SimFrom) { $argsSh += @('--x86sim-from', (WinToWsl $X86SimFrom)) }
  if ($X86SimUrl) { $argsSh += @('--x86sim-url', $X86SimUrl) }
  if ($X86SimRepo) { $argsSh += @('--x86sim-repo', $X86SimRepo) }
  if ($X86SimVersion) { $argsSh += @('--x86sim-version', $X86SimVersion) }
  if ($X86SimDir) { $argsSh += @('--x86sim-dir', $X86SimDir) }

  try {
    # WSL's localhost forwarding keeps a Windows-side listener for a moment after the Linux one closed: a re-run
    # that had just stopped its own x86sim serve saw its port still taken and moved on (a Windows 11 test PC,
    # 12 Dec 2026). Wait up to 15 s for this install's own ports to be released on the Windows side.
    $own = @()
    if ($existing) {
      foreach ($address in @($existing.panel.listen, $existing.panel.device_listen, $existing.backend.x86sim.serve.listen)) {
        if ("$address" -match ':([0-9]+)$') { $own += [int]$Matches[1] }
      }
    }
    $releasedBy = [DateTime]::UtcNow.AddSeconds(15)
    while ($own.Count -gt 0 -and [DateTime]::UtcNow -lt $releasedBy) {
      $linux = (Wsl @('ss', '-H', '-ltn')).Out
      $held = [Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners() |
        Where-Object { $own -contains $_.Port -and $linux -notmatch ":$($_.Port)\s" }
      if (-not $held) { break }
      Start-Sleep -Seconds 1
    }
    $used = @{}
    # This install's own x86sim serve outlives the stopped service and keeps its port: that port stays this
    # install's (a re-run on a Windows 11 test PC, 12 Dec 2026, moved it to the next port, which nothing then opened)
    $ownServe = 0
    if ($existing -and "$($existing.backend.x86sim.serve.listen)" -match ':([0-9]+)$') { $ownServe = [int]$Matches[1] }
    $keep = @{}
    $listeners = Require (Wsl @('ss', '-H', '-ltnp')) 'Checking listening ports in the WSL network'
    foreach ($line in ($listeners -split '\r?\n')) {
      if ($line.TrimStart() -match '^\S+\s+\S+\s+\S+\s+\S+:([0-9]+)\s') {
        $port = [int]$Matches[1]
        if ($port -eq $ownServe -and $line -match 'users:\(\("x86sim') { $keep[$port] = $true }
        else { $used[$port] = $true }
      }
    }
    foreach ($listener in [Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners()) {
      if (-not $keep.ContainsKey($listener.Port)) { $used[$listener.Port] = $true }
    }
    $ports = foreach ($preferred in $wanted) {
      $port = $preferred
      while ($port -le 65535 -and $used.ContainsKey($port)) { $port++ }
      if ($port -gt 65535) { throw "No free port at or above $preferred. Choose a lower starting port." }
      $used[$port] = $true
      $port
    }
    $listen = "127.0.0.1:$($ports[0])"
    $deviceListen = "127.0.0.1:$($ports[1])"
    $serveListen = "127.0.0.1:$($ports[2])"
    $panelUrl = "http://$listen"
    $serveUrl = "http://$serveListen"
    $argsSh += @('--listen', $listen, '--device-listen', $deviceListen, '--x86sim-serve-port', $ports[2])
    $argsSh += @('--android', $androidEngine)
    if ($androidEngine -eq 'emulator') { $argsSh += '--accept-android-sdk-license' }
    if ($existing -and ($existing.panel.listen -ne $listen -or $existing.panel.device_listen -ne $deviceListen -or
        $existing.backend.x86sim.serve.listen -ne $serveListen -or $existing.backend.x86sim.serve.url -ne $serveUrl)) { $argsSh += '--update-ports' }
    Say "Panel $listen, live screens $deviceListen, x86sim $serveListen."
    $installLimit = if ($androidEngine -eq 'emulator') { '5400s' } else { '1800s' }
    Require (UserWsl (@('timeout', '--kill-after=15s', $installLimit, 'env', 'GRAFTDECK_ANDROID=0', "GRAFTDECK_X86SIM_PACKAGES=$Packages", 'bash', $installer) + $argsSh) -Live) 'Installing Graftdeck in WSL' | Out-Null
  } catch {
    if ($oldService.Code -eq 0 -and $oldService.Out -eq 'loaded') {
      $r = UserWsl @('timeout', '30s', 'systemctl', '--user', 'start', 'graftdeck.service')
      if ($r.Code -ne 0) { Write-Warning "Could not restart the Graftdeck service. $($r.Out)" }
    }
    throw
  }

  $config = (Require (Wsl ($graftdeck + 'config')) 'Reading the installed Graftdeck settings') | ConvertFrom-Json
  $tokenPath = $config.panel.token_file
  function Panel([string]$method, [string]$path) {
    # The per-install key proves identity even if the competing panel runs the same version. Keep it off the command line.
    $call = 'token=$(tr -d ''\r\n'' < $1) && test -n $token && printf ''Authorization: Bearer %s\n'' $token | curl -q --noproxy ''*'' --fail-with-body -sS --max-time 5 -H @- -H Origin:$2 -X $3 $2$4'
    Wsl @('sh', '-c', $call, 'sh', $tokenPath, $panelUrl, $method, $path)
  }
  function Confirm-Panel([bool]$Preparing) {
    $readyBy = [DateTime]::UtcNow.AddSeconds(90)
    $verification = @{ Code = 1; Out = 'The service has not opened its panel and live-screen ports.' }
    do {
      $servicePid = UserWsl @('systemctl', '--user', 'show', '-p', 'MainPID', '--value', 'graftdeck.service')
      $bound = Wsl @('ss', '-H', '-ltnp')
      if ($servicePid.Code -eq 0 -and $servicePid.Out -match '^[1-9][0-9]*$' -and $bound.Code -eq 0) {
        $own = $bound.Out -split '\r?\n' | Where-Object { $_ -match "pid=$($servicePid.Out)," }
        $panelSocket = $own | Where-Object { $_ -match "\s$([regex]::Escape($listen))\s" }
        $deviceSocket = $own | Where-Object { $_ -match "\s$([regex]::Escape($deviceListen))\s" }
        if ($panelSocket -and $deviceSocket) {
          $verification = Panel 'GET' '/api/config'
          if ($verification.Code -eq 0) { break }
        }
      }
      Start-Sleep -Seconds 2
    } while ([DateTime]::UtcNow -lt $readyBy)
    if ($verification.Code -ne 0) {
      $journal = UserWsl @('journalctl', '--user', '-u', 'graftdeck', '-n', '25', '--no-pager')
      if ($journal.Code -eq 0) { Say $journal.Out }
      else { Write-Warning "Could not read the service log. $($journal.Out)" }
      throw "This Graftdeck panel did not answer with its own local key at $panelUrl. $($verification.Out)"
    }
    $effective = ($verification.Out | ConvertFrom-Json).effective
    if ($effective.panel.listen -ne $listen -or $effective.panel.device_listen -ne $deviceListen -or
        $effective.backend.x86sim.serve.listen -ne $serveListen -or $effective.backend.x86sim.serve.url -ne $serveUrl) {
      throw 'The running service has different listen settings. Check for GRAFTDECK_* overrides in the Linux user service.'
    }
    if ($androidEngine -ne 'no' -and
        ($effective.backend.enabled -notcontains 'android' -or $effective.backend.android.engine -ne $androidEngine)) {
      throw "The running service did not enable Android ($androidEngine). Check for GRAFTDECK_* overrides in the Linux user service."
    }
    if ($Preparing -and ($effective.backend.x86sim.pool.size -or $effective.backend.android.pool.size -or $effective.session.warm_pool)) {
      throw 'The running service enabled a device pool during preparation. Check its systemd environment overrides.'
    }
    return [bool](($bound.Out -split '\r?\n') | Where-Object { $_ -match "\s$([regex]::Escape($serveListen))\s.*pid=[1-9]" })
  }
  $engineSocket = Confirm-Panel $true
  Say "Verified this Graftdeck panel at $panelUrl/."

  Step 5 'Prepare Xcode and the simulator input components'
  $engine = @($config.backend.x86sim.command)
  function Get-XcodeStatus {
    $probe = @('env', 'GRAFTDECK_ANDROID=0') + $readyEnv + @('bash', $installer, '--xcode-status') + $engineHost
    if ($Xcode) { $probe += @('--xcode', ([IO.Path]::GetFileName($Xcode))) }
    $r = UserWsl $probe
    if ($r.Code -ne 0) { Write-Warning "Could not check Xcode status (exit $($r.Code))."; return }
    return $r.Out | ConvertFrom-Json
  }
  $xcodeResult = 'x86sim installation and setup skipped.'
  $sdkBuilt = $false
  $appleParts = $false
  $extractedParts = $false
  if ($X86Sim -ne 'no') {
    $xcodeStatus = Get-XcodeStatus
    $skipXcode = $Xcode -and $xcodeStatus.matchesArchive -and -not $RebuildXcode
    if ($skipXcode) {
      $xcodeResult = "Xcode $($xcodeStatus.version) is already set up"
      Say $xcodeResult
    } elseif ($Xcode) {
      New-Item -ItemType Directory -Path $state -Force | Out-Null
      $log = Join-Path $state 'xcode-sdk.log'
      $archiveDir = ''
      try {
        $archiveDir = Require (Wsl @('mktemp', '-d', "--tmpdir=$graftHome", 'xcode.XXXXXXXX')) 'Creating a folder for the Xcode archive'
        $stagedXcode = "$archiveDir/$([IO.Path]::GetFileName($Xcode))"
        Say "Copying $Xcode into $Distro."
        Require (Wsl @('timeout', '--kill-after=15s', '1800s', 'cp', '--', (WinToWsl $Xcode), $stagedXcode)) 'Copying the Xcode archive' | Out-Null
        Say 'Building the Xcode SDK. This took 7 to 10 minutes on the test machine.'
        $limit = @('timeout', '--kill-after=15s', "${XcodeTimeoutSeconds}s")
        $sdk = UserWsl ($limit + $engine + @('dev', 'setup', 'sdk', '--xip', $stagedXcode)) -Live -Log $log
        if ($sdk.Code -eq 0) {
          $sdkBuilt = $true
          # Xcode projects build with Swift Build, project.yml projects need XcodeGen first: without them x86sim's build
          # stops with "Swift Build is not installed" or "XcodeGen is not installed" (a Windows 11 test PC, 12 Dec 2026: 4 s and 109 s)
          foreach ($tool in @('swiftbuild', 'xcodegen')) {
            Say "Setting up $tool for source builds."
            $r = UserWsl ($limit + $engine + @('dev', 'setup', $tool)) -Live -Log (Join-Path $state "xcode-$tool.log")
            if ($r.Code -ne 0) {
              Write-Warning "x86sim dev setup $tool failed (exit $($r.Code)); see $(Join-Path $state "xcode-$tool.log")"
            }
          }
        } else {
          Write-Warning "Xcode SDK setup failed (exit $($sdk.Code)). Last lines from $log"
          Get-Content -LiteralPath $log -Tail 12 | ForEach-Object { Say $_ }
          Say 'Extracting only the components needed to run simulators and built apps.'
          $parts = UserWsl ($limit + $engine + @('ctl', 'xip', 'applesim', $stagedXcode)) -Live
          $extractedParts = $parts.Code -eq 0
          if (-not $extractedParts) { Write-Warning "Xcode simulator extraction failed (exit $($parts.Code)). Retry from $iosPanelPage." }
        }
      } catch {
        Write-Warning "Could not process the Xcode archive. $($_.Exception.Message)"
      } finally {
        if ($archiveDir) {
          $r = Wsl @('rm', '-rf', '--', $archiveDir)
          if ($r.Code -ne 0) { Write-Warning "Could not remove the staged Xcode archive. $($r.Out)" }
        }
      }
      $xcodeStatus = Get-XcodeStatus
    }
    $appleParts = if ($null -eq $xcodeStatus.appleParts) { $extractedParts } else { $xcodeStatus.appleParts }
    if ($xcodeStatus.complete -and -not $skipXcode) {
      $xcodeResult = "Xcode $($xcodeStatus.version) is set up."
      if ($xcodeStatus.archiveVersion -and -not $xcodeStatus.matchesArchive) {
        $xcodeResult += " Check the version of the requested archive in $iosPanelPage."
      }
    } elseif (-not $xcodeStatus.complete) {
      if ($appleParts) {
        $xcodeResult = "Xcode simulator components are ready. Check the SDK, Swift Build and XcodeGen in $iosPanelPage before building from source."
      } else {
        $xcodeResult = "Check the Xcode toolchain in $iosPanelPage."
        if (-not $Xcode) { Say 'To install Xcode, download Xcode_<version>.xip from https://developer.apple.com/download/all/ and rerun with -Xcode PATH.' }
      }
    }
    # x86sim test needs XCTest's platform files from the SDK in its own folder (install.sh --xctest-platform): renewed
    # after a new SDK, otherwise copied only when missing. A failure leaves the rest of the installation alone.
    $xctestWhen = if ($sdkBuilt) { 'always' } elseif ($xcodeStatus.complete) { 'missing' } else { '' }
    if ($xctestWhen) {
      $xctest = UserWsl (@('env', 'GRAFTDECK_ANDROID=0') + $readyEnv + @('bash', $installer, '--xctest-platform', $xctestWhen) + $engineHost) -Live
      if ($xctest.Code -ne 0) {
        Write-Warning "App tests cannot run until the command above has run in $Distro (wsl -d $Distro)."
        $xcodeResult += ' XCTest platform files are not set up yet.'
      }
    }
    # XcodeGen finds its default build settings (SettingPresets) next to its binary, where x86sim's Linux build of it
    # leaves none: an app from a project.yml without PRODUCT_NAME then builds with no name and fails (a Windows 11 test
    # PC, 13 Dec 2026). install.sh runs the same line and Engines names it as the fix: it fetches them for the installed
    # XcodeGen, checked against the checksum Graftdeck knows for that version, and does nothing when they are there or
    # XcodeGen is not installed, so a rerun repairs an earlier setup. (no double quotes: Native refuses them in
    # arguments for wsl.exe)
    $presets = '( IFS=; set -f; r=${XDG_DATA_HOME:-$HOME/.local/share}/omarchy-apple-dev/xcodegen; v=$(readlink $r/current); v=${v#xcodegen-}; d=$r/xcodegen-$v; case $(printf %s ${v:-x} | tr -d 0-9.) in ?*) exit 0;; esac; [ -x $d/xcodegen ] && [ ! -f $d/SettingPresets/base.yml ] && [ ! -f $d/XcodeGen_XcodeGenKit.bundle/SettingPresets/base.yml ] || exit 0; case $v in 2.49.0) h=bba12aa09bb01d0a2e47741124071b7ec166a55a936c2aa56398f85f5fb7012d;; *) h=;; esac; h=${GRAFTDECK_XCODEGEN_PRESETS_SHA256:-$h}; case $h in ?*) ;; *) echo Graftdeck has no checksum for the default build settings of XcodeGen $v: update Graftdeck >&2; exit 1;; esac; t=$(mktemp -d $d/.SettingPresets.XXXXXX) || exit 1; curl -q -fsSL --proto =https --max-time 300 -o $t/src.tar.gz https://codeload.github.com/yonaskolb/XcodeGen/tar.gz/refs/tags/$v && tar -xzf $t/src.tar.gz -C $t XcodeGen-$v/SettingPresets && [ -f $t/XcodeGen-$v/SettingPresets/base.yml ] && { c=$(cd $t/XcodeGen-$v/SettingPresets && find . ! -type f ! -type d | grep -q . && echo links; find . -type f -exec sha256sum {} + | LC_ALL=C sort -k2 | sha256sum); [ ${c%% *} = $h ] || { echo The default build settings of XcodeGen $v do not match their checksum >&2; false; }; } && { [ ! -e $d/SettingPresets ] || mv $d/SettingPresets $t/old; } && mv $t/XcodeGen-$v/SettingPresets $d/SettingPresets && echo Added the default build settings of XcodeGen $v to $d/SettingPresets; s=$?; rm -rf $t; exit $s )'
    $r = UserWsl @('sh', '-c', $presets) -Live
    if ($r.Code -ne 0) {
      Write-Warning "XcodeGen has no default build settings, so an app from a project.yml without PRODUCT_NAME builds with no name and fails. To fetch them, run in $Distro (wsl -d $Distro): $presets"
      $xcodeResult += ' XcodeGen has no default build settings yet.'
    }
  }

  Step 6 'Download an iOS runtime and the Android image'
  # Follows a panel job until it ends, printing its newest log line. A busy WSL can drop one call (seen on a Windows 11 test PC
  # while the iOS runtime unpacked, 12 Dec 2026: Wsl/Service/WSAETIMEDOUT); the job goes on in the panel, so only
  # several misses in a row end the wait.
  function Wait-PanelJob([string]$id, [string]$what, [string]$where, [string]$doneText) {
    $by = [DateTime]::UtcNow.AddSeconds($IOSWaitSeconds)
    $lastLine = ''
    $lastProgress = [DateTime]::UtcNow
    $misses = 0
    while ([DateTime]::UtcNow -lt $by) {
      $poll = Panel 'GET' "/api/jobs/$id"
      if ($poll.Code -ne 0) {
        $misses++
        if ($misses -ge 6) { $null = Require $poll "Checking the $what" }
        Start-Sleep -Seconds 10
        continue
      }
      $misses = 0
      $job = $poll.Out | ConvertFrom-Json
      $line = $job.log | Select-Object -Last 1
      if ($line -and $line -ne $lastLine) { Say $line; $lastLine = $line; $lastProgress = [DateTime]::UtcNow }
      if ($job.state -eq 'done') { Say $doneText; return $true }
      if ($job.state -eq 'failed') { throw "The $what failed. $($job.error)" }
      if (([DateTime]::UtcNow - $lastProgress).TotalMinutes -ge 10) {
        Say "The $what has reported no new progress for 10 minutes. Check $where in the panel for its current state."
        return $false
      }
      Start-Sleep -Seconds 5
    }
    Say "The $what is still running. Follow it in $where in the panel."
    return $false
  }
  function Install-AndroidImage {
    # the engine's own check says whether its image is there: the image fact is the image's path when it is
    $route = '/api/engines/android/overview'
    $by = [DateTime]::UtcNow.AddSeconds(120)
    do {
      $overview = (Require (Panel 'GET' $route) 'Checking the Android engine') | ConvertFrom-Json
      if (-not $overview.health.checking) { break }
      Start-Sleep -Seconds 3
    } while ([DateTime]::UtcNow -lt $by)
    $image = "$($overview.health.facts.'Android image')"
    if ($image.StartsWith('/')) { Say "The Android image is already in $image."; return $true }
    Say "Downloading the Android image ($($overview.image_build), about 3 GB). Watch $androidPanelPage in the panel."
    $job = (Require (Panel 'POST' '/api/engines/android/image/fetch') 'Starting the Android image download') | ConvertFrom-Json
    if ($job.id -notmatch '^j[0-9]+-[0-9]+$') { throw 'The panel did not return an Android image job.' }
    return Wait-PanelJob $job.id 'Android image download' $androidPanelPage 'The Android image is ready.'
  }
  function Install-IOS {
    $route = '/api/engines/x86sim/runtimes'
    $catalogueBy = [DateTime]::UtcNow.AddSeconds(120)
    do {
      $catalogue = (Require (Panel 'GET' $route) 'Getting the iOS runtime catalogue') | ConvertFrom-Json
      if (-not ($catalogue.checking -or $catalogue.catalog.checking)) { break }
      Start-Sleep -Seconds 3
    } while ([DateTime]::UtcNow -lt $catalogueBy)
    if ($catalogue.checking -or $catalogue.catalog.checking) { throw 'The runtime catalogue did not finish loading within two minutes.' }
    if ($catalogue.catalog.error) { throw $catalogue.catalog.error }
    if ($IOS -eq 'latest') {
      $stable = @($catalogue.catalog.value | Where-Object { -not $_.beta -and $_.name -match '^iOS\s+\d' -and $_.name -notmatch '\b(beta|RC|release candidate)\b' })
      $versionOf = { if ($_.name -match '^iOS\s+(\d+(?:\.\d+){0,3})') { $parts = ($Matches[1] -split '\.') + @(0, 0, 0); [version]($parts[0..3] -join '.') } }
      $newest = $stable | Sort-Object -Descending -Property @{ Expression = $versionOf } | Select-Object -First 1
      # A version can have two builds: the general one and a later one for newly released devices only (iOS 27.2:
      # 24B8117 and 24B91016s; the second could not create an iPhone 17 Pro on the test PC, 12 Dec 2026). Take the
      # general one: no trailing letter, then the lowest number.
      $selected = $stable | Where-Object { (& $versionOf) -eq ($newest | ForEach-Object $versionOf) } |
        Sort-Object -Property @{ Expression = { if ($_.build -cmatch '[a-z]$') { 1 } else { 0 } } }, @{ Expression = {
          if ($_.build -cmatch '^(\d+[A-Z])(\d+)') { $Matches[1] + $Matches[2].PadLeft(10, '0') } } } | Select-Object -First 1
    } else {
      $selected = $catalogue.catalog.value | Where-Object { $_.build -ceq $IOS -and $_.name -match '^iOS\s' } | Select-Object -First 1
    }
    if (-not $selected -or $selected.build -cnotmatch '^[0-9]{2}[A-Z][0-9A-Za-z]{2,10}$') {
      throw "The catalogue did not return the requested iOS runtime ($IOS)."
    }
    if ($selected.installed) { Say "$($selected.name) ($($selected.build)) is already installed."; return $true }
    Say "Downloading $($selected.name) ($($selected.build), $($selected.size)). Watch $iosPanelPage in the panel for progress."
    $job = (Require (Panel 'POST' "$route/$($selected.build)/fetch") 'Starting the iOS download') | ConvertFrom-Json
    if ($job.id -notmatch '^j[0-9]+-[0-9]+$') { throw 'The panel did not return an iOS download job.' }
    return Wait-PanelJob $job.id 'iOS download' $iosPanelPage "$($selected.name) is installed."
  }
  $androidReady = $androidEngine -eq 'emulator'
  if ($androidEngine -eq 'cuttlefish') {
    try { $androidReady = Install-AndroidImage }
    catch { Write-Warning "$($_.Exception.Message) Use $androidPanelPage in the panel to retry." }
  }
  $runtimeReady = $false
  if ($IOS -eq 'none' -or $X86Sim -eq 'no') { Say 'iOS download skipped.' }
  else {
    try { $runtimeReady = Install-IOS }
    catch { Write-Warning "$($_.Exception.Message) Use $iosPanelPage in the panel to retry." }
  }

  Step 7 'Finish x86sim Setup'
  $setupReady = $false
  if ($X86Sim -eq 'no') { Say 'x86sim Setup skipped.' }
  else {
    $setup = @('timeout', '--kill-after=10s', '120s') + $engine + @('aot', 'setup')
    $check = UserWsl ($setup + 'check')
    if ($check.Code -ne 0 -and $check.Out -match '\bDarling\b') {
      $rootless = UserWsl @('timeout', '10s', 'unshare', '--user', '--map-root-user', '/bin/true')
      if ($rootless.Code -eq 0) {
        Say 'Preparing the x86sim Darling environment as the Linux user.'
        $darling = UserWsl (@('timeout', '--kill-after=10s', '600s') + $engine + @('aot', 'setup', 'install-darling')) -Live
        if ($darling.Code -eq 0) { $check = UserWsl ($setup + 'check') }
        else { Write-Warning "Darling setup failed (exit $($darling.Code))." }
      }
    }
    if ($check.Code -eq 0) {
      $done = UserWsl ($setup + 'done')
      $setupReady = $done.Code -eq 0
      if ($setupReady) { Say 'x86sim Setup is marked done.' }
      else { Write-Warning "Could not mark x86sim Setup done. $($done.Out)" }
    } else { Write-Warning "x86sim Setup check still needs attention. $($check.Out)" }
    if (-not $setupReady) { Say "Open $serveUrl/ for x86sim Setup details." }
  }

  $iPhoneReady = $false
  if (($androidEngine -ne 'no' -and -not $androidReady) -or ($IOS -ne 'none' -and $X86Sim -ne 'no' -and -not $runtimeReady)) {
    Write-Warning 'Device pools remain paused. Rerun the installer after the runtime and image jobs finish.'
  } else {
    # The image or runtime job may keep running after a timeout, so only restart with pools once both are ready.
    if ($argsSh -contains '--update-ports') { $poolArgs += '--update-ports' }
    $finish = @('env', 'GRAFTDECK_ANDROID=0') + $readyEnv + @('bash', $installer, '--start-pools') + $engineHost + $readyArgs + $poolArgs
    # Keep the readiness output live. A stopped wait is nonfatal, so look for a confirmed ready iPhone.
    $poolLog = [IO.Path]::GetTempFileName()
    try {
      Require (UserWsl $finish -Live -Log $poolLog) 'Applying the device pool sizes and waiting for readiness' | Out-Null
      $iPhoneReady = Select-String -LiteralPath $poolLog -Pattern '^(Ready: [1-9][0-9]* iPhone\(s\) and |iPhone pool [1-9][0-9]*/[1-9][0-9]* ready\.$)' -Quiet
    } finally { Remove-Item -LiteralPath $poolLog -Force }
    $engineSocket = Confirm-Panel $false
  }

  if ($X86Sim -ne 'no' -and -not $engineSocket) {
    Write-Warning "x86sim did not open its expected live-screen port at $serveListen. Check $($config.backend.x86sim.serve.log_file) in WSL."
  }

  Step 8 'Set up Windows sign-in and open the panel'
  if (-not $NoAutostart) {
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $startup) | Out-Null
    $vbs = 'CreateObject("WScript.Shell").Run "wsl.exe -d ""' + $Distro + '"" --exec /bin/true", 0, False'
    Set-Content -LiteralPath $startup -Value $vbs -Encoding ASCII
    Say "Graftdeck starts when you sign in to Windows."
  } else {
    if (Test-Path -LiteralPath $startup) { Remove-Item -LiteralPath $startup -Force }
    Say 'Windows sign-in startup is disabled.'
  }
  Clear-Continuation
  $auth = (Require (Panel 'GET' '/api/auth/state') 'Checking whether the owner account is set up') | ConvertFrom-Json
  $openUrl = "$panelUrl/"
  $code = ''
  if ($auth.setup_needed) {
    $code = Require (Wsl @('cat', '--', $tokenPath)) 'Reading the first-visit setup code'
    $openUrl += '?setup=' + [uri]::EscapeDataString($code) + '#/setup'
  }
  $opened = $false
  if (-not $NoBrowser -and -not $env:SSH_CONNECTION -and -not $env:SSH_TTY -and [Environment]::UserInteractive) {
    try { Start-Process $openUrl; $opened = $true } catch { Write-Warning 'Windows could not open the browser.' }
  }
  Write-Host "`nGraftdeck is running at $panelUrl/" -ForegroundColor Green
  if ($transcribing) { Say "Log of this run: $installLog" }
  Say $xcodeResult
  if ($runtimeReady -and $appleParts -and $setupReady -and $engineSocket -and $iPhoneReady) { Say 'iOS is installed. Choose New simulator in the panel.' }
  elseif ($runtimeReady -and -not $appleParts) { Say "iOS is installed. Check Xcode simulator components in $iosPanelPage." }
  elseif ($runtimeReady -and -not $setupReady) { Say 'iOS is installed. Check x86sim Setup before starting a simulator.' }
  elseif ($runtimeReady -and -not $engineSocket) { Say 'iOS is installed. Check the x86sim live-screen service in Engines.' }
  elseif ($runtimeReady) { Say 'iPhone readiness is pending. See the readiness output above and check Engines in the panel.' }
  elseif ($IOS -eq 'none' -and $X86Sim -ne 'no') { Say "The iOS download was skipped. Choose an iOS runtime in $iosPanelPage." }
  elseif ($IOS -ne 'none' -and $X86Sim -ne 'no') { Say "Check the iOS runtime status in $iosPanelPage." }
  if ($androidReady) { Say 'Android is ready: choose New simulator > android in the panel.' }
  elseif ($androidEngine -ne 'no') { Say "Android is installed; fetch its image in $androidPanelPage." }
  if ($code) {
    if ($opened) { Say 'The browser opened with the setup code filled in. Create your owner account and team.' }
    else { Say "On your first visit, create the owner account and team with this setup code: $code" }
  }
  if ($env:SSH_CONNECTION -or $env:SSH_TTY) {
    Say "From a different computer, forward the panel and live-screen ports before opening the address: ssh -L $($ports[0]):$listen -L $($ports[1]):$deviceListen $env:USERNAME@$env:COMPUTERNAME"
  }
  $account = [Security.Principal.WindowsIdentity]::GetCurrent().Name.Replace("'", "''")
  Say 'If this Windows account never signs in, run this command in an administrator PowerShell and enter the password for the account that installed Graftdeck:'
  Write-Host ('  Register-ScheduledTask -TaskName ''{0}'' -Action (New-ScheduledTaskAction -Execute "$env:SystemRoot\System32\wsl.exe" -Argument ''-d "{1}" --exec /bin/true'') -Trigger (New-ScheduledTaskTrigger -AtStartup) -User ''{2}'' -Password (Get-Credential -UserName ''{2}'' -Message ''Enter the Graftdeck Windows account password'').GetNetworkCredential().Password -RunLevel Limited -Force' -f $entryName, $Distro, $account)
} finally {
  $r = Wsl @('rm', '-rf', '--', $temp)
  if ($r.Code -ne 0) { Write-Warning "Could not remove the installer temporary folder. $($r.Out)" }
}
} catch {
  $installError = $_
  throw
} finally {
  if ($transcribing) {
    try { Stop-Transcript | Out-Null } catch { }
    # PowerShell shows the error after this block, when the transcript has stopped: keep it in the log too.
    if ($installError) {
      try { [IO.File]::AppendAllText($installLog, "`r`nThe installer stopped: $($installError | Out-String)") } catch { }
    }
  }
}
} $settings
