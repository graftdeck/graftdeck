# Installing Graftdeck

Graftdeck is a self-hosted control panel and MCP server over x86sim (which runs Apple's iOS simulator on x86-64 Linux), Google's Android Emulator, AOSP's Cuttlefish and the experimental xnulinux engine. Graftdeck itself is one Go binary (`graftdeck`) with no dependencies.

The installer puts `graftdeck` and x86sim in place, writes a configuration, starts Graftdeck as a user service, and prints the panel address and a setup code. On Linux it can use `sudo` to install missing Android Emulator host prerequisites. It prints the other root steps for you. On Windows it installs into its own WSL distro and runs the root steps there itself.

## 1. Pick a host

Choose one of the supported hosts:

- **x86-64 Linux:** Ubuntu 24.04 or later, Debian 13, or Fedora 39 or later (glibc 2.39 or newer; kernel 6.11 or newer recommended). No KVM or nested virtualization is needed because x86sim translates rather than virtualizing.
- **Windows:** Windows 11, or Windows 10 version 2004 or later, with WSL2.
- **Android** (either host) also needs read/write `/dev/kvm`: virtualization on in the firmware, and on Windows the nested virtualization that Windows 11 gives WSL2.

See [Requirements](#requirements) for RAM and disk space. For arm64 Linux, see [xnulinux (experimental)](#xnulinux-experimental). For Apple Silicon Macs, see [macOS (lab)](#macos-lab).

## 2. Install

The commands below use the releases of [graftdeck/graftdeck](https://github.com/graftdeck/graftdeck); a fork uses its own `OWNER/NAME`. The `latest` links take the newest stable release.

The [releases page](https://github.com/graftdeck/graftdeck/releases) lists every version. You can also install from a checkout as in the README.

### Linux

From a release:

1. Download the installer:

```bash
curl -fsSLO https://github.com/graftdeck/graftdeck/releases/latest/download/install.sh
```

2. Run the installer:

```bash
bash install.sh
```

To install a specific release, pass `--repo` and `--version`:

```bash
bash install.sh --repo graftdeck/graftdeck --version vX.Y.Z
```

To install from a local git checkout or your own build instead:

```bash
bash scripts/install.sh --from graftdeck-linux-amd64
```

You can also pass `--url BASE` to download `BASE/graftdeck-<os>-<arch>` from a mirror of a release. Every download is
checked: `BASE/SHA256SUMS.sig` must be the Graftdeck release key's signature of `BASE/SHA256SUMS` (checked with
`ssh-keygen` from `openssh-client`; the installer names the package when it is missing), and `SHA256SUMS` must list
the binary's SHA-256. Releases v0.9.0-rc.1 to v0.9.0-rc.7 are not signed: install a newer release. `--from` installs
a local file as it is. [SECURITY.md](../SECURITY.md#release-signatures) shows how to check a release by hand.

Every run except `--dry-run` keeps a log of everything it prints in
`${XDG_STATE_HOME:-~/.local/state}/graftdeck/install-<yyyyMMdd-HHmmss>.log` (readable only by you: it holds the
first-visit setup code) and names it in its first line. Over SSH, a dropped connection can stop `install.sh`, so run it
inside `tmux` or `screen` there. The user service it writes (`~/.config/systemd/user/graftdeck.service`) raises the
open-file limit to 1048576 (`LimitNOFILE`; systemd caps it at the user manager's own hard limit), which large app
builds need. A rerun rewrites the unit and restarts the service.

### Windows

On x86-64 Windows 11 or Windows 10 (2004 or later), run this in PowerShell.

```powershell
irm https://github.com/graftdeck/graftdeck/releases/latest/download/install.ps1 | iex
```

The installer checks every script it downloads from the release (and `install.sh` checks the graftdeck binary) against
the release's signed `SHA256SUMS`, using Windows' own OpenSSH Client (`ssh-keygen.exe`, OpenSSH 8.1 or later; an
optional feature of Windows 10 and 11, usually already installed: the Windows 11 test PC had OpenSSH for Windows 9.5).
If it is missing, add **OpenSSH Client** in Settings › System › Optional features, or run
`Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0` in an administrator PowerShell.

If WSL2 needs to be enabled, approve the Windows elevation prompt, restart Windows, and sign in again with the same account. Setup resumes at sign-in. If WSL2 is already enabled, a standard Windows user can install over SSH too. A dropped SSH connection does not stop the installer; its log is `%LOCALAPPDATA%\graftdeck\install-<yyyyMMdd-HHmmss>.log`. Every run writes this transcript and prints its path in its first lines. The installer imports Ubuntu 24.04 as a dedicated distro named `Graftdeck`. Pass `-Distro NAME` to install into a distro of your choice.

Download your own `Xcode_<version>.xip` from [Apple Developer Downloads](https://developer.apple.com/download/all/) with a free Apple ID. The installer picks the most recently modified `Xcode_*.xip` from Downloads. To choose a different file, set `$env:GRAFTDECK_XCODE = 'C:\path with spaces\Xcode_27.2.xip'` before running the one-line command. You can also rerun the installer after downloading Xcode, or use **Platforms › iOS** in the panel. If the SDK build fails, the installer prints the end of its log and tries extracting the Apple components for simulator input and built apps. Source builds require the full SDK. You handle any Apple licence prompts yourself.
Both installers skip an already complete matching Xcode version. Use `-Xcode PATH -RebuildXcode` on Windows or `--xcode PATH --rebuild-xcode` on x86-64 Linux to rebuild it.
After the Xcode step, both installers copy Xcode's XCTest files for the iPhone simulator into x86sim's own `sdks/` folder (`x86sim test fetch-platform ios`), where `x86sim test` looks for them. Without them every test run stops with "no XCTest frameworks for iPhoneSimulator". They copy again after a new SDK and otherwise only when the files are missing. If the copy fails, the installer goes on and prints the command to run, for example `X86SIM_XCTEST_PLATFORMS=~/.swiftpm/swift-sdks/darwin.artifactbundle/Developer/Platforms x86sim test fetch-platform ios` (inside the distro on Windows).

**Android.** `-Android ask` (the default) asks whether to add Android. If you say yes, it summarizes and links to
Google's Android SDK License Agreement. Accept to install Google's Android Emulator with an Android 16 (API 36)
Google Play image and Pixel profiles. Decline to install Cuttlefish with its AOSP image. `-Android yes` goes directly
to the licence question in an interactive run. Without a prompt, `ask` skips Android, `yes` selects Cuttlefish and
the legacy `auto` selects Cuttlefish whenever WSL has KVM.

For SSH or automation, use `-Android emulator -AcceptAndroidSdkLicense` after reviewing the agreement, or choose
`-Android cuttlefish` or `-Android no`. The installer runs the root helper inside this PC's WSL distro and refreshes
the Linux user service manager if it needs the new `kvm` group. The SDK, images and devices live in that distro.
Any browser that can reach the panel can use the devices. See [Android Emulator](#android-emulator-optional-engine)
for the licence, SDK and switching instructions.

The installer fetches the newest stable iOS runtime (about 8 GB) by default. `-IOS BUILD` selects a specific iOS build, and `-IOS none` skips the download. Follow an ongoing download in **Platforms › iOS**. Once Setup, the runtime and the Apple components are ready, choose **Devices › New device** in the panel.

Use the panel address printed at the end. It normally starts at `http://127.0.0.1:7390/` and chooses another port if occupied. The installer also chooses free ports for the live-screen relay and x86sim. It opens the panel on the Windows desktop. Over SSH, forward the panel and relay ports shown by the installer. On the first visit, use the setup code to create your owner account and team.

A Startup entry starts the distro (and Graftdeck in it) when this Windows account signs in; this was not yet seen on a real sign-in. Use `-NoAutostart` to leave it out. On a machine where the installing Windows account never signs in, run the scheduled-task command printed by the installer from an administrator PowerShell and enter that account's password. `-NoKeepRunning` skips the idle-timeout changes in `%USERPROFILE%\.wslconfig`. The installer reads this PC's memory and free disk first: it stops when less than 25 GB is free where WSL keeps the distro (about 60 GB is recommended), and warns below 16 GB of memory. WSL2 gives Linux half of the PC's memory by default; on a PC with 24 GB or more, the installer sets `memory=` in `.wslconfig` to all but 8 GB unless a limit is already there. `-WslMemoryGB N` sets N GB, and `-WslMemoryGB 0` leaves `.wslconfig` memory alone. Applying those changes restarts WSL, which briefly stops all running distros for this Windows user.

**Running from a file.** Keep `install.ps1`, `install.sh`, `build-libimobiledevice.sh` and `install-android.sh` together, or use `-Repo OWNER/NAME` to get the shell scripts from a release. Pass Windows paths in quotes.

```powershell
powershell -ExecutionPolicy Bypass -File '.\install.ps1' -Repo graftdeck/graftdeck -Xcode 'C:\path with spaces\Xcode_27.2.xip'
powershell -ExecutionPolicy Bypass -File '.\scripts\install.ps1' -From '.\bin\graftdeck-linux-amd64'
```

Use `-NoPackages` if you manage the Linux dependencies yourself. `-Packages` replaces the apt package list. The default includes Swift's build prerequisites, narrow `libncurses6` and `libssl-dev`, and the converters x86sim's asset compiler runs: `librsvg2-bin` (`rsvg-convert`, SVG assets) and `libheif-examples` with `libheif-plugin-libde265` (`heif-convert` and its HEVC decoder, HEIC assets). When needed, the installer builds libimobiledevice 1.4 in the distro using the release helper.

**Shared device memory (KSM) is your choice.** KSM lets x86sim's pool devices share their identical memory pages: on
the Windows test PC, three idle iPhones used 3,229 MB without it and 2,407 MB with it ([Shared device
memory](#shared-device-memory-ksm) has the CPU cost). The pages are shared between the devices of every organization on
the host, so code in one organization's device could learn by timing what another's holds in memory. Turn it on for a
host that one organization (or several that trust each other) uses; leave it off when organizations that do not trust
each other share the host. KSM is a setting of WSL's kernel, so it applies to every distro of this Windows account.

| `-Ksm` | What the installer does |
| --- | --- |
| `auto` (default) | Turns KSM on, unless an earlier choice turned it off (the file below says `run 0`); it says which. |
| `on` | Turns KSM on, also after an earlier choice turned it off. |
| `off` (or `-NoKsm`) | Leaves KSM off, or turns off the KSM an earlier run turned on and unmerges the pages it shares. |

The installer writes `/etc/tmpfiles.d/graftdeck-ksm.conf` for systemd to apply when WSL starts; after `wsl --shutdown`
on the test PC, the restarted distro had KSM on at its setting (`run` 1, `pages_to_scan` 100) within a minute.
**Engines** shows whether KSM is on and how much is shared, with the command that turns it the other way, and warns when
more than one organization shares the devices while it is on.

**Inotify instances.** Every iPhone's own processes and each Android device take inotify instances, counted against
one limit per user for the whole WSL kernel (128 by default). On the test PC two pool iPhones and an Android spare used
91 of them, and a second distro's user manager then failed to start ("Too many open files"). The installer writes
`/etc/sysctl.d/60-graftdeck-inotify.conf` (`fs.inotify.max_user_instances = 1024`) and applies it; a limit of 1024 or
more is left as it is. On Linux the installer prints the same command when the limit is lower.

**Bootstrap settings.** Flags take precedence when running from a file. For `irm | iex`, set the corresponding PowerShell environment variable, for example `$env:GRAFTDECK_IOS = 'none'`. Use `1` or `0` for switches.

| Flags | Environment variables |
| --- | --- |
| `-Distro`, `-LinuxUser`, `-UbuntuImageBase` | `GRAFTDECK_DISTRO`, `GRAFTDECK_LINUX_USER`, `GRAFTDECK_UBUNTU_IMAGE_BASE` |
| `-From`, `-Url`, `-Repo`, `-Version` | `GRAFTDECK_FROM`, `GRAFTDECK_BASE_URL`, `GRAFTDECK_REPO`, `GRAFTDECK_VERSION` |
| `-X86Sim`, `-X86SimFrom`, `-X86SimUrl`, `-X86SimRepo`, `-X86SimVersion`, `-X86SimDir` | `GRAFTDECK_X86SIM`, `GRAFTDECK_X86SIM_FROM`, `GRAFTDECK_X86SIM_URL`, `GRAFTDECK_X86SIM_REPO`, `GRAFTDECK_X86SIM_VERSION`, `GRAFTDECK_X86SIM_DIR` |
| `-Xcode`, `-IOS`, `-IOSWaitSeconds`, `-XcodeTimeoutSeconds` | `GRAFTDECK_XCODE`, `GRAFTDECK_IOS`, `GRAFTDECK_IOS_WAIT_SECONDS`, `GRAFTDECK_XCODE_TIMEOUT_SECONDS` |
| `-Android` | `GRAFTDECK_ANDROID` (`emulator`, `cuttlefish`, `no`, `ask`, `yes` or `auto`) |
| `-Pools`, `-PoolReserveMiB`, `-PoolIOSMiB`, `-PoolAndroidMiB` | `GRAFTDECK_POOLS`, `GRAFTDECK_POOL_RESERVE_MIB`, `GRAFTDECK_POOL_IOS_MIB`, `GRAFTDECK_POOL_ANDROID_MIB` |
| `-WslMemoryGB` | `GRAFTDECK_WSL_MEMORY_GB` (`-1` automatic, `0` leave `.wslconfig` memory alone, or a number of GB) |
| `-ReadyTimeoutSeconds`, `-ReadyPollSeconds`, `-ReadyProbeSeconds`, `-ReadyStallSeconds` | `GRAFTDECK_READY_TIMEOUT_SECONDS`, `GRAFTDECK_READY_POLL_SECONDS`, `GRAFTDECK_READY_PROBE_SECONDS`, `GRAFTDECK_READY_STALL_SECONDS` |
| `-PanelPort`, `-DevicePort`, `-ServePort` | `GRAFTDECK_PANEL_PORT`, `GRAFTDECK_DEVICE_PORT`, `GRAFTDECK_SERVE_PORT` |
| `-Packages`, `-LibimobiledeviceBase`, `-NoPackages` | `GRAFTDECK_X86SIM_PACKAGES`, `GRAFTDECK_LIBIMOBILEDEVICE_BASE`, `GRAFTDECK_NO_PACKAGES` |
| `-NoKeepRunning`, `-NoAutostart`, `-NoBrowser`, `-DryRun`, `-Uninstall` | `GRAFTDECK_NO_KEEP_RUNNING`, `GRAFTDECK_NO_AUTOSTART`, `GRAFTDECK_NO_BROWSER`, `GRAFTDECK_DRY_RUN`, `GRAFTDECK_UNINSTALL` |
| `-Ksm`, `-NoKsm` | `GRAFTDECK_KSM` (`auto`, `on` or `off`), `GRAFTDECK_NO_KSM` |

**Uninstall.** Run `install.ps1 -Uninstall` (add `-Distro NAME` if you changed it) and type the distro name to confirm. It unregisters the distro, permanently deleting its Linux files, and removes the Startup and RunOnce entries. The installer leaves `.wslconfig` in place. If you manually registered an administrator startup task, remove that task in Windows Task Scheduler as well.

### Installer options

The Linux installer (`install.sh`) accepts these x86sim options:

- `--x86sim auto|yes|no`: `auto` (default) installs x86sim on x86-64 Linux when none is found; `yes` reinstalls it; `no` skips it.
- `--x86sim-repo OWNER/NAME`: GitHub repository for x86sim releases (default `x86sim/x86sim`).
- `--x86sim-version latest|vX.Y.Z`: x86sim release tag (default: the release this Graftdeck is pinned to,
  `X86SIM_TESTED` in install.sh, now v0.23.0, run on the Windows test PC on 29 Dec 2026). `latest` takes the newest,
  which may not have been tested.
- `--x86sim-url BASE`: mirror folder holding `SHA256SUMS` and the AppImage.
- `--x86sim-from FILE`: local x86sim AppImage file.
- `--x86sim-dir DIR`: install directory (default `~/.local/share/graftdeck/x86sim`).

The installer checks downloads against `SHA256SUMS`, installs the AppImage to `DIR/x86sim.AppImage` (a version-less name so x86sim updates itself in place), links it at `PREFIX/x86sim`, and writes `backend.x86sim.command` and `shell_bin` into the configuration. Its host checks only warn.

Other `install.sh` options:

- `--prefix DIR`: binary install directory (default `~/.local/bin`).
- `--home DIR`: Graftdeck home directory (default `~/.graftdeck`).
- `--backend auto|x86sim|xnulinux|none`: engine backend selection.
- `--listen ADDR`: panel listen address (default `127.0.0.1:7390`).
- `--device-listen ADDR`: live-screen relay listen address (default `127.0.0.1:7391`).
- `--x86sim-serve-port PORT`: loopback port for x86sim serve (default `7380`). `--update-ports` applies the listen settings to an existing x86sim configuration and saves the previous file as `.bak`.
- `--android emulator|cuttlefish|no`: select an Android engine or skip Android setup (the Linux default).
  Bare `--android`, `--android yes` and `GRAFTDECK_ANDROID=1` ask for SDK licence consent on a local terminal
  and select Cuttlefish when a prompt is unavailable.
- `--accept-android-sdk-license`: record consent for `--android emulator` after you review the agreement.
  The flag is required for that choice over SSH, in CI and in dry runs. Windows uses `-AcceptAndroidSdkLicense`.
- `--pools auto|off|ios=N,android=M` (or `GRAFTDECK_POOLS`): choose the ready-device pool sizes.
- `--pool-reserve-mib`, `--pool-ios-mib`, `--pool-android-mib`: override the memory budget used for auto sizing. They have the same environment variables as the Windows equivalents above.
- `--ready-timeout-seconds` (or `GRAFTDECK_READY_TIMEOUT_SECONDS`): wait up to this many seconds for AOT and pools. Use `0` to skip the wait.
- `--no-service`: skip installing the user service.
- `--dry-run`: print every step without making changes.

If you use `--home` with a path other than `~/.graftdeck`, the maintenance commands the installer prints include `GRAFTDECK_HOME` and `GRAFTDECK_CONFIG`. Use those commands as printed.

### Ready devices at the end of installation

On x86-64 Linux and Windows, automatic sizing reads `MemTotal` from `/proc/meminfo` on the engine host, inside WSL on
Windows. The default budget reserves 6 GiB for the host and builds and allows 3.5 GiB per iPhone and 3.5 GiB per Android
spare. With both engines enabled, the installer tries two iPhones and one Android device, then one of each, then one
iPhone. If even that exceeds the budget, both pools stay off. With one engine enabled, it can keep up to two
iPhones or one Android spare, as memory permits. Two iPhones let a second session use a ready phone while the first
undergoes an erase, which took 1.5–1.8 minutes on the Windows test host.
Set `GRAFTDECK_POOL_MEMINFO_PATH` in the Linux environment if the engine host exposes `MemTotal` in a different file.

Plain reruns preserve saved pool sizes. When switching to the Emulator, the installer sizes a previously disabled
Android pool again. Pass `--pools auto` (Windows `-Pools auto`) to recalculate both sizes,
`off` to disable both, or quote a value such as `'ios=2,android=1'` to set them explicitly. After installation, edit
`backend.x86sim.pool.size` and `backend.android.pool.size` in Settings and restart Graftdeck. Cuttlefish's pool also
checks available memory in use, and its size must fit within `backend.android.max_instances`.

After the service starts, the installer waits for x86sim to report all AOT chunks current and for the configured
pools to report free, ready devices. It starts pre-translation if needed. At completion it prints the number of
iPhones and Android devices waiting. The default deadline is 25 minutes. If preparation stalls or reaches the
deadline, installation still succeeds and the installer lists what is pending. Follow it under **Engines** in the
panel. On Linux, finish x86sim Setup and install your Apple runtime and Xcode components as described below. On
Windows, `-IOS none` skips the AOT check and automatic iOS sizing.

Run `bash install.sh --wait-ready` on the Linux engine host to repeat the check against the running service. The waiter
uses the local setup key and needs a loopback or wildcard panel listen address. Its poll, individual probe and stall
intervals default to 5, 15 and 600 seconds. Change them with `GRAFTDECK_READY_POLL_SECONDS`,
`GRAFTDECK_READY_PROBE_SECONDS` and `GRAFTDECK_READY_STALL_SECONDS`. Linux installers use Python 3 for these setup steps.

## 3. Reach the panel from other machines

Do this before inviting people or connecting remote agents. Invitation and agent links use the panel's address.

By default, Graftdeck listens on loopback only (`127.0.0.1:7390` for the panel and `127.0.0.1:7391` for the live-screen relay). Choose one way to reach it from other machines:

### Private network (NetBird, Tailscale, WireGuard)

Install with the machine's private-network address for both ports, for example:

```bash
bash install.sh --listen 100.64.0.5:7390 --device-listen 100.64.0.5:7391
```

Allow ports `7390` and `7391` from that private network only. If Graftdeck is already installed, set `panel.listen`, `panel.device_listen`, `panel.public_url`, and `panel.device_public_url` to those addresses and restart the service.

### SSH tunnel

Keep Graftdeck on loopback and forward both ports from your computer:

```bash
ssh -L 7390:127.0.0.1:7390 -L 7391:127.0.0.1:7391 user@machine
```

Then open `http://127.0.0.1:7390/` in your browser. No Graftdeck settings need to change.

### Reverse proxy with TLS

Proxy your panel URL (for example `https://deck.example.com`) to `127.0.0.1:7390` and your device relay URL (for example `https://screen.deck.example.com`) to `127.0.0.1:7391`.

1. Open **Settings** in the panel and set `panel.public_url` and `panel.device_public_url` to those HTTPS addresses.
2. Restart the Graftdeck service.

The device relay serves Graftdeck's live-screen viewer under `panel.device_viewer_path` (default `/graftdeck`). Route that path and WebSocket traffic to the relay. Set `panel.device_viewer_path` to `""` to show x86sim's own device page instead.

`graftdeck adb` opens its tunnel with `POST /api/sessions/{id}/adb` and `Upgrade: graftdeck-adb` over HTTP/1.1, so the
proxy must pass that upgrade on to the panel as it passes WebSocket upgrades. Caddy's `reverse_proxy` passes any
upgrade; with nginx forward the headers yourself (`proxy_http_version 1.1; proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection "upgrade";`) for the panel's location. Checked behind nginx 1.24 on the Windows test PC (15 Dec
2026) with those headers, `proxy_buffering off` and a long `proxy_read_timeout`: the panel, MCP, a session opened over MCP,
`graftdeck adb` (then `adb shell`) and the live-screen link all worked through the proxy. The setup key is refused
through a proxy ("works only from the machine Graftdeck runs on"): use a personal or agent token there.

## 4. Sign in the first time

1. Open the panel address printed by the installer (by default `http://127.0.0.1:7390/`).
2. Enter the setup code printed by the installer. The code is also saved in the `panel.token` file inside your Graftdeck home (default `~/.graftdeck/panel.token`).
3. Create the owner account and name your team.

The setup code works for the first account only. After that, it acts as a local admin key for `Authorization: Bearer` clients on the machine.

## 5. Finish x86sim's Setup

x86sim's Setup checks the computer, makes Darling usable, and downloads an iOS runtime from Apple (about 8 GB).

### Using a browser

x86sim installs Darling and signs in to an Apple Account only from a browser on its own machine.

- On the Linux host, open `http://127.0.0.1:7380/`. On Windows, use the x86sim port printed by the installer.
- From another computer, forward port `7380` over SSH first:

```bash
ssh -L 7380:127.0.0.1:7380 user@machine
```

Then open `http://127.0.0.1:7380/` in your local browser.

On Ubuntu, where unprivileged user namespaces are blocked, the Darling step asks for your password once.

### Using a terminal on the machine

1. Run the host check:

```bash
x86sim aot setup check
```

2. Install Darling:

```bash
x86sim aot setup install-darling
```

Then download iOS on x86sim's page (Setup, "Get iOS") or from the panel's **Platforms › iOS** page. Simulator runtimes come
from Apple's public catalogue; no Apple Account is needed for them.

### If the AppImage cannot mount (no FUSE)

Install `fuse3`:

```bash
sudo apt install fuse3
```

Alternatively, run x86sim with `APPIMAGE_EXTRACT_AND_RUN=1`. To apply that setting to the Graftdeck user service:

1. Open the systemd override for the service:

```bash
systemctl --user edit graftdeck
```

2. Add these lines and save:

```ini
[Service]
Environment=APPIMAGE_EXTRACT_AND_RUN=1
```

3. Restart the service:

```bash
systemctl --user restart graftdeck
```

### If port 7380 is already in use

Open **Settings** in the panel, change `backend.x86sim.serve.listen` and `backend.x86sim.serve.url` together to an unused port, and restart Graftdeck.

## 6. Install Xcode (every simulator needs it)

x86sim takes Apple's own simulator parts (SimulatorHID, CoreSimulatorBridge) from your Xcode: without them a device
boots with no touch or keyboard input, and the engine check fails ("Apple's simulator parts"). The same Xcode gives the
SDK for building from source. Graftdeck and x86sim never ship it: you bring your own copy.

1. Download your own `Xcode_<version>.xip` file from `developer.apple.com`.
2. Make sure the host has free disk space for both the `.xip` file and its unpacked copy.
3. In the panel, go to **Platforms › iOS › Change Xcode › Upload and install** and upload the `.xip` file.

The same dialog offers two alternatives:

- A direct download link that works without signing in.
- A path on the server: a Linux path (on Windows, a file inside WSL or under `/mnt/c/...`).

You can also manage simulator runtimes from **Platforms › iOS**. After signing in to your Apple Account on x86sim's browser page, x86sim can download Xcode itself.

Installing Xcode through the panel builds the SDK (`x86sim dev setup sdk`, 7–14 minutes the first time) and then sets
up Swift Build and XcodeGen, which Xcode projects and `project.yml` projects need.

### Building from source on Ubuntu 24.04

x86sim builds its `xtool` helper with your system's libimobiledevice, and that build needs version 1.4 or newer;
Ubuntu 24.04 (also the default under WSL2) offers 1.3.0. `scripts/build-libimobiledevice.sh` builds 1.4.0 and the
libraries it needs into `/usr/local` from their release tarballs (pinned SHA-256, about 30 s): `install.ps1` runs it,
`install.sh` prints the `sudo bash` command. Do not install Ubuntu's `libimobiledevice-dev`: its 1.3.0 headers break the
xtool build. The SDK step also needs a few packages beyond Swift's own list (`libncurses6`, `libssl-dev`,
`liblzma-dev`, `python3-venv`), and apps with SVG or HEIC assets need `librsvg2-bin` and `libheif-plugin-libde265`:
without them asset catalogs fail with "rsvg-convert exited 127" or "heif-convert exited 1: ... Unsupported codec"
(RevenueCat's RevenueCatUI has both kinds). The installers' package lists have them all. With these, `examples/HelloWorld` was
built from source and ran on Windows 11 under WSL2 (12 Dec 2026).

Ubuntu 26.04 is not usable yet: x86sim 0.12.9 installs Swift's Ubuntu 24.04 toolchain, which needs `libxml2.so.2` and
Python 3.12 that 26.04 no longer has (reported to x86sim).

### React Native, Expo and Flutter apps

Install these tools on the x86sim engine host, inside Ubuntu under WSL2 on Windows. **Engines › x86sim** shows the
optional checks for React Native and Expo apps and for Flutter apps.

- **React Native and Expo** need Node.js 22 or newer and `npm` on `PATH`. Use the version your app's `package.json`
  requires (for example, Node.js 22.11 or newer). x86sim's `xcbuild` uses `ninja` for CocoaPods workspaces, and
  `x86sim dev setup` installs CocoaPods. Both installers include `ninja-build` in their default packages.
- **Flutter** needs `flutter` on `PATH` or `FLUTTER` set to the executable, plus `llvm-strip`, `llvm-otool`,
  `llvm-install-name-tool`, `llvm-ar` and `rsync` on `PATH`. It also needs `llvm-lipo` when the iOS SDK lacks `lipo`.
  Flutter plugins that ship only a podspec also use CocoaPods. [x86sim's build guide][x86sim-build-apps]

Two more things a Mac has and Ubuntu does not (found building a fresh React Native 0.89 app and a Flutter 3.50 app,
13 Dec 2026):

- **`/bin/sh` must be bash.** Xcode runs `#!/bin/sh` script phases with macOS's `/bin/sh`, which is bash; Ubuntu's is
  dash, and CocoaPods' scripts (every React Native app) stop at `set: Illegal option -o pipefail`. The Windows installer
  makes its own distro's `/bin/sh` bash. On a Linux host of your own:
  `sudo dpkg-divert --local --rename --divert /usr/bin/sh.distrib --add /usr/bin/sh && sudo ln -sf bash /usr/bin/sh`
  (this changes the shell of every `/bin/sh` script on that host).
- **Flutter's iOS engine files.** Flutter on Linux downloads them only when asked: run `flutter precache --ios` once
  (a build without them stops at "No xcframework found").
- **React Native and Expo Debug builds load their JavaScript from Metro**, which Graftdeck starts for the session's
  app (one app's Metro at a time on an engine, on port 8081).

On Ubuntu 24.04, install the packages and link the LLVM tools that ship with `-18` names so x86sim can call them.

```bash
sudo apt install ninja-build llvm rsync xz-utils
mkdir -p "$HOME/.local/bin"
for tool in llvm-otool llvm-install-name-tool llvm-lipo; do
  ln -s "/usr/bin/$tool-18" "$HOME/.local/bin/$tool"
done
```

Download the latest Node.js 22 Linux x64 `.tar.xz` archive and extract it into `~/.local` with
`tar -xf /path/to/node-archive.tar.xz --strip-components=1 -C "$HOME/.local"` to put `node` and `npm` in `~/.local/bin`.
[Node.js 22 downloads][node-22-downloads]

Download the stable Flutter SDK for Linux x64 and extract it with `tar -xf /path/to/flutter-archive.tar.xz -C "$HOME/.local"`.
[Flutter SDK archive][flutter-sdk-archive]

For a Graftdeck systemd user service, check its `PATH` with `systemctl --user cat graftdeck`. If needed, use
`systemctl --user edit graftdeck` to set `Environment="PATH=..."` under `[Service]`, prepending the absolute paths
to `~/.local/bin` and `~/.local/flutter/bin` to the existing value. Restart with `systemctl --user restart graftdeck`.
If you run Graftdeck from a shell, prepend those directories to `PATH` in that shell before starting it.

[x86sim-build-apps]: https://github.com/x86sim/x86sim/blob/main/docs/BUILDING-APPS.md#what-a-project-can-be
[node-22-downloads]: https://nodejs.org/en/download/archive/v22
[flutter-sdk-archive]: https://docs.flutter.dev/install/archive

### iOS ready devices

Set `backend.x86sim.pool.size` to the number of booted iPhones to keep ready (default 0) and restart Graftdeck. Keep
`backend.x86sim.pool.name` reserved for this installation. Leave it empty to derive a name from `paths.home`. With
`backend.x86sim.pool.os` empty, a new pool uses the newest installed iOS runtime that x86sim accepts for the model
(an older one when x86sim refuses the newer), and keeps that build for its refills; set it to pin a version. A pool
whose first start failed and left no device is made again on the next refill.
Graftdeck records a fresh marker and the template folder inode after startup. The engine command and shell must
see the same folder. An older record, a missing marker or a replacement folder blocks leasing and maintenance.
Check engine access first. To re-adopt, drain pooled sessions, stop Graftdeck and inspect `x86sim pool status --pool NAME --json`.
Keep an unrelated pool intact and configure a new, unused name. To keep the name, first retire the old pool
yourself after verifying ownership and preserving anything you need. Once the engine reports an empty pool,
move `.x86sim-pool-NAME.owner` out of `paths.sessions` and restart Graftdeck to create a fresh pool.
Graftdeck never adopts an existing populated pool automatically.

A ready iPhone 17 Pro used about 3.4 GB of memory on the WSL2 test host. Its ext4 filesystem made full copies of the
template because it had no reflink support. The default reset is `apps` (about 3 s: the apps added during the lease
are removed and the phone goes home), used only while the installation has exactly one organization at both take and
release; otherwise, and from the local CLI, Graftdeck uses `erase` (a new clone of the template, 1.5–1.8 min on the
test host). `apps` and `restart` can leave Safari data, accounts and settings for the same team's next session; set
`erase` to start every session from a clean phone. A phone that had a weaker reset is
erased before it can be handed to a different organization.

#### Shared device memory (KSM)

x86sim's pool devices ask the kernel to share the memory pages they have in common (KSM), and the kernel does so once
root turns KSM on. Whether it is on is the operator's choice (the Windows installer's `-Ksm`, [Windows](#windows)). The
Windows installer turns it on unless told otherwise; the Linux installer never runs sudo, so it leaves KSM off and prints
the command that turns it on:

```bash
printf 'w /sys/kernel/mm/ksm/pages_to_scan - - - - 100\nw /sys/kernel/mm/ksm/run - - - - 1\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && sudo systemd-tmpfiles --create /etc/tmpfiles.d/graftdeck-ksm.conf
```

Measured on the Windows test PC with three idle iPhone 17 Pro, 13 Dec 2026, with KSM scanning 1,000 pages at a time:

| | KSM off | KSM on, after 4 minutes | after 7 minutes |
| --- | ---: | ---: | ---: |
| The three devices' memory | 3,229 MB | 2,415 MB | 2,407 MB |
| Pages the kernel merged | 0 | 842 MB | 787 MB |
| Host CPU (60 s average) | 0.33 cores | 0.46 cores (merging) | 0.33 cores |

Graftdeck scans 100 pages at a time (x86sim's own rate once its devices are up). Google's Android Emulator offers its
guest memory to KSM too, and while KSM merged at 1,000 pages, cold launches of an app in an Emulator device on the same
host took 1.7–3.7 s instead of 1.4–2.2 s. At 100 pages they took 1.4–2.3 s, also while KSM merged (1.5–2.1 s in minutes 7 to 14, as the shared memory grew
from 51 to 740 MB). KSM then merges more slowly:
with two idle iPhones and one Emulator device it shared nothing for the first 7 minutes, then 255 MB after 8, 405 MB
after 10 and 616 MB after 11 minutes. A pool's devices wait much longer than that between sessions.

iPhone sessions from the pool, timed in their own timeline (three each; Settings and Safari opened in each session):

| | Ready | Settings opens | Safari opens |
| --- | ---: | ---: | ---: |
| KSM off | 583–664 ms | 697–717 ms | 733–867 ms |
| KSM on, merging done (577 MB shared) | 588–595 ms | 694–740 ms | 756–916 ms |
| KSM on, still merging (1.1–1.3 GB left to scan) | 592–684 ms | 719–949 ms | 1,007–1,721 ms |

So KSM leaves the time to a ready iPhone alone; an app's first launch can take longer while KSM is still merging.

**Engines › x86sim › Check host** shows whether KSM is on and how much memory the kernel shares (the devices' and the
Android Emulator's: its QEMU offers its guest memory too). Merged pages are
shared between the devices of every organization, and a write to a shared page takes longer than a write to a page of
one's own. Code in one organization's device can therefore time what another organization's device holds in memory.
With more than one organization, or none confirmed, Engines shows a warning and the command that turns KSM off and
keeps it off, also when the installer runs again:

```bash
printf 'w /sys/kernel/mm/ksm/run - - - - 0\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && echo 2 | sudo tee /sys/kernel/mm/ksm/run
```

#### Faster device copies on XFS (optional)

x86sim makes every pool device from a template folder. On ext4 it copies the folder; on XFS or btrfs it clones it with
reflinks ("clones: full copy" in `x86sim pool status` means ext4). On the Windows test PC (13 Dec 2026), copying the
1.8 GB iPhone template took 9.2 s on ext4; on an XFS file system the reflink clone took 0.87–0.90 s and used 8 MB of
disk instead of 1.8 GB. That shortens filling and resetting pool devices by those seconds and saves the disk of each
device, not memory. On native Linux, put `~/.local/share/x86sim/var` on an XFS (`mkfs.xfs -m reflink=1`) or btrfs
file system. On WSL2 that needs an extra virtual disk mounted into the distro, which was not tried with Graftdeck.

## 6b. Android (Cuttlefish)

The android engine runs AOSP's Cuttlefish virtual device with KVM on the same host.

x86sim and Android source builds reuse a project directory scoped to the organization. The engine shell needs
`python3` for incremental sync. A concurrent session gets its own copy. Housekeeping expires idle project copies
after seven days by default. The session timeline shows workspace reuse and records when a rerun skips installation
because the app on that session's device has the same fingerprint.

1. **System parts, once, as root:** `sudo bash scripts/install-android.sh "$USER"` (the Windows installer does this
   itself). It adds Google's apt repository for Cuttlefish with its key trusted for that repository only, installs
   `cuttlefish-base`, `cuttlefish-user` and `adb`, and adds you to `kvm`, `cvdnetwork` and `render`. Log in again
   afterwards (WSL: `wsl --shutdown`) so your session and Graftdeck's service get the groups. The repository key must
   have the pinned fingerprint `35BAA0B33E9EB396F59CA838C0BA5CE6DC6315A3` (Google's Artifact Registry signer); for a
   mirror, `GRAFTDECK_CUTTLEFISH_APT` and `GRAFTDECK_CUTTLEFISH_KEY` set the addresses, and a different key needs its
   fingerprints in `GRAFTDECK_CUTTLEFISH_KEY_FPR`.
2. **Enable the engine:** `install.sh --android cuttlefish`, or select Cuttlefish in **Engines › Android**.
3. **Fetch the image** (from Google's ci.android.com; when it downloads, Google states that using the Android Virtual
   Device means agreeing to the [Google Terms of Service](https://policies.google.com/terms)). If you enabled Android
   manually, use **Platforms › Android · Cuttlefish › Fetch or update**, or `graftdeck android-image fetch` (about 3 GB; the
   build is `backend.android.build`, an AOSP phone by default).
4. **Run an app:** **New device**, platform Android, pick a model (a screen size: Phone, Tablet, Phone (Full HD),
   Foldable (open)), upload an `.apk`. Every Android device runs the one fetched image; New device shows its release.

**Engines › android** checks each part and names the fix: `cvd`, `adb`, `/dev/kvm` access, the image. The live screen
is the device's own H.264 stream decoded by the browser (WebCodecs: current Chrome, Edge, Firefox and Safari), with
screenshots as the fallback. Settings are under `backend.android` in [config/graftdeck.example.json](../config/graftdeck.example.json):
for example `max_instances` (8), `cpus` (2), `memory_mb` (4096), `crosvm_sandbox` (`auto`: off in WSL2, where it
cannot start), `systemd_scope` (`auto`: each device in its own systemd scope, so it outlives a restart of Graftdeck)
and `keep_awake` (no lock screen, screen kept on). Run one Graftdeck with Android per WSL machine: all WSL distros
share one network, so two would compete for the same ADB ports.

**Session capacity.** `session.room_wait` defaults to `"10m"`. An open waits in arrival order for an Android
device or a live session slot. x86sim handles the iPhone queue on its engine host. Set `"0"` to refuse an open
when there is no room. Queued opens stay in `preparing`, and stopping one removes it from the queue.
`session.max_concurrent` can cap live sessions across the installation; its default `0` sets no cap of its own,
so the engines' room decides how many agents work at once (x86sim's memory and load checks for iPhones, the
automatic capacity below for Android). Each organization can also have its own `live_sessions` limit. Before
v0.9.0-rc.9 the default was `2`, which held every installation to two sessions at once whatever its size.

**Android capacity.** `backend.android.capacity` defaults to `"auto"` for Cuttlefish and the Emulator. A cold
start needs the engine host's `/proc/meminfo` `MemAvailable` to cover `panel.pool_memory.android_mib` (the existing
per-device estimate, default `3584` MiB) plus `backend.android.reserve_mib` (default `2048` MiB). The one-minute load
average must be below twice the engine host's CPU count. Android and iOS on the same host use the same memory.
`"fixed"` uses only `max_instances` for session capacity. The hard ceiling defaults to `8` in either mode. A ready
pool device can be leased directly, or Graftdeck can evict a spare to make room for a different device.

**Android ready devices.** Set `backend.android.pool.size` to `1` or more and restart Graftdeck to keep booted
spares of `pool.model` (the default model when empty). Each spare uses a `max_instances` slot. Graftdeck checks
every `pool.check_every` (30s by default) and fills when the host can still keep `pool.reserve_mb` (3072 MiB by
default) after allocating the device. Released devices are destroyed and the pool boots fresh ones, or with snapshot
reset (below) they come back from a snapshot. Before
updating the image, set the pool size to zero, restart to drain free spares, and close Android sessions.

**Snapshot reset (Cuttlefish).** With `pool.size` above 0, a pool device is not destroyed when its session ends
(`backend.android.snapshot_reset`, `"on"` by default; `"off"` destroys it and boots a new one as before). Each instance slot keeps one snapshot of its device at the home screen,
taken after its first cold boot; Graftdeck stops a released device, restores it from that snapshot, sets its clock to
the host's (adb root, `date -u @<host time>`, adb unroot: a userdebug image, as the default one is) and returns it to
the pool. If the pool already has or is making its next device, the released one is only stopped (parked) and the pool
restores it when it next needs one. On the Windows test PC (13 Dec 2026, Cuttlefish 1.57.15, Android 17) a restore
gave a ready device in 12.6–16.0 s, against 39–41 s and about two busy cores for a cold boot; six sessions in a row
needed no cold boot. A snapshot is about the device's memory on disk (4.1 GB for 4096 MB) and is taken again when the
image, model or start settings change. Pool devices then start with `--snapshot_compatible --enable_virtiofs=false
--enable_usb=false --gpu_mode=guest_swiftshader`. Any problem falls back to removing the device and booting a new one,
logged as `android.snapshot.fallback` with its reason. A session that finds no ready device gets a parked one back
from its snapshot. The live screen and touch worked on a restored device. Nothing of the session is left: on the test PC
an app the session had built and installed, files it left in shared storage and in `/data/local/tmp`, and a global
setting it changed were gone after the restore, adbd ran as its own user and the clock was within 1 s of the host's. Once a release
begins, the session's calls and live links no longer reach the device, which keeps its ID for the next session. To update the image, set `pool.size` to 0 and restart first;
that also removes stopped pool devices.

The Android image fetch also installs and verifies the Apache-2.0 [scrcpy device server](https://github.com/Genymobile/scrcpy/tree/v5.1), pinned to 5.1.
The default file is `<paths.home>/android/scrcpy/scrcpy-server-v5.1`. In `backend.android.scrcpy`, `auto` uses a
verified file when available, `off` selects screenrecord and adb, and `on` reports a failed server download as a fetch
error. A server startup failure uses screenrecord and adb. Set `video_bit_rate` to `0` to inherit the live bit rate.
`scrcpy.audio` (`on` by default) asks the server for the device's sound as Opus: the live view's **Sound** button plays
it, for watch links too, in a page on HTTPS or on this machine (the browser decodes Opus with WebCodecs). scrcpy
captures sound on Android 11 and later; a device that cannot share it says so and its video goes on. `off` leaves the
sound out.
`backend.android.live_streams_per_device` defaults to 3, leaving a fourth concurrent video slot available to the
other device with the default two-instance configuration. `scrcpy.video_bytes_per_second` and
`scrcpy.video_burst_bytes` both default to 16 MiB in their respective units. The burst accommodates key frames.
Incoming packets and reconstructed frames each have this allowance, shared across reconnects. An over-budget
video feed ends and the viewer reconnects. `backend.android.max_codec_config_bytes` caps cached H.264 parameter
sets at 64 KiB by default. Fallback paste sends up to `backend.android.max_paste_steps` ADB commands (64 by default)
and checks access before each one. `backend.android.live_grant_recheck` controls how often streams and input
notice revocations by another process (default 250 ms).

Building an Android app from source needs an Android SDK and the project's build tools on the engine host.
Accept the relevant licences (`sdkmanager --licenses`) and set `backend.android.sdk_dir` to that SDK.

### Android Emulator (optional engine)

Google's Emulator is the installers' first choice when you add Android. It provides Google apps and the Play Store
with Pixel 7, Pixel Fold and Pixel Tablet profiles. Cuttlefish runs an AOSP image without Google apps. Both engines
need read/write `/dev/kvm` on the engine host, either the Linux server or the Windows PC's WSL2 distro.

The [Android SDK License Agreement](https://developer.android.com/studio/terms) grants limited use of the SDK for
development on compatible Android devices and restricts redistribution. The installer links to the agreement
before asking for consent. After a yes answer or an explicit acceptance flag, it installs Google's SDK command-line
tools, asks sdkmanager which licences the Emulator, platform-tools and the Google Play system image need, and installs
them, accepting only Google's Android SDK licence (`android-sdk-license`). It never runs `sdkmanager --licenses`, which
would accept every pending licence, such as the Google TV, XR and preview licences. If a configured image asks for
another licence, the installer stops and names it so you can review and accept it yourself. From Google's
command-line tools 24.0, `sdkmanager` is a front for Google's Android CLI, which installs packages and accepts their
licences without asking; when an SDK has only those, the installer adds the pinned command-line tools 22.0 beside them
(`cmdline-tools/22.0`), and Graftdeck installs images only with tools that ask. On Ubuntu 24.04 the host helper installs
`openjdk-17-jre-headless` for sdkmanager. If Linux needs new KVM group membership, log out and back in and rerun
the installer. On a Linux host without unattended sudo, run `sudo bash install-android.sh "$USER" --emulator`
first. The SDK defaults to `~/Android/Sdk` under the Graftdeck account, and Graftdeck creates its own AVDs as needed.
The installer selects the Emulator in the same settings as **Engines › Android** and starts the ready-device pool
when the memory budget and pool options allow it.

Maestro and Appium can discover these AVDs through the local ADB server. Graftdeck uses the `adb emu avd path`
console command to verify ownership.

For a manual setup, install the [SDK command-line tools](https://developer.android.com/tools/sdkmanager) and run
these commands under the Graftdeck service account. Adjust the SDK path and image package for your host.

```sh
export ANDROID_SDK_ROOT="$HOME/Android/Sdk"
sdkmanager --sdk_root="$ANDROID_SDK_ROOT" --licenses
sdkmanager --sdk_root="$ANDROID_SDK_ROOT" --install "emulator" "platform-tools" "system-images;android-36;google_apis_playstore;x86_64"
```

Enable `android` in `backend.enabled` and set `backend.android.engine` to `emulator`. For example,
merge these fields into `backend.android` in your configuration.

```json
{
  "engine": "emulator",
  "emulator": {
    "sdk_root": "~/Android/Sdk",
    "system_image": "system-images;android-36;google_apis_playstore;x86_64",
    "gpu": "lavapipe",
    "console_port_base": 5554,
    "profiles": {
      "Phone": {"device_name": "pixel_7", "width": 1080, "height": 2400, "density": 420},
      "Phone (Full HD)": {"device_name": "pixel_7", "width": 1080, "height": 2400, "density": 420},
      "Foldable (open)": {"device_name": "pixel_fold", "width": 2208, "height": 1840, "density": 420},
      "Tablet": {"device_name": "pixel_tablet", "width": 1600, "height": 1000, "density": 240}
    }
  }
}
```

- With an empty `sdk_root`, Graftdeck uses `backend.android.sdk_dir` when set, then `ANDROID_SDK_ROOT`, then
  `ANDROID_HOME`, then `~/Android/Sdk`. Graftdeck writes its own AVDs under `<paths.home>/android/avd` by default.
  Use a dedicated directory owned by the service account on a filesystem that supports hard links.
  Drain old Emulator sessions before upgrading. Graftdeck preserves older reservations and AVDs with
  missing or mismatched ownership records for manual reconciliation.
  Give every entry in `backend.android.models` a matching Emulator profile.
- `system_image` sets the default for new sessions and the image used by the ready pool. Other installed
  `system-images;android-NN;<tag>;x86_64` packages in the same SDK appear in **New device › Android version**
  automatically and boot on demand.
- Each slot uses console port `console_port_base + 2 × (slot - 1)` and the next port for ADB.
  Set `instance_base`, `max_instances`, and `console_port_base` so the range leaves room for other
  emulators on the host. With the defaults, the serials run from `emulator-5554` through `emulator-5568`, with
  ADB on the next port. Cuttlefish's default eight ADB ports are `6520`–`6527`.
- `emulator.boot_timeout` bounds Android boot. `boot_poll` and `probe_timeout` control ADB
  polling. `stop_grace` gives the console time to stop before Graftdeck kills a lingering scope.
  With `systemd_scope: "auto"`, the scope belongs to the service account's user manager. A scoped
  AVD stays reserved until the manager confirms the scope is gone, even after a launcher failure.
  Startup diagnostics are capped by `log_max_bytes` in `<avd_home>/.graftdeck/<device-id>/startup.log`.
  `extra_args` supports `-verbose`, `-no-skin`, `-feature -Vulkan`, and `-netdelay` or
  `-netspeed` with a value. Graftdeck controls device storage and port flags.
- `isolate_host_loopback` (default `true`) starts each Emulator in its own rootless network namespace with pasta
  (the `passt` package; `install.sh` installs it). With the Emulator's user networking, `10.0.2.2` is the host's
  loopback: without isolation an app under test reaches the host's adb server (and through it every device on the
  host) and other sessions' forwarded ports. Isolated, only the device's console and ADB ports are forwarded in, the
  guest uses the host's upstream DNS servers (not a loopback resolver) and has Internet access, and a development
  server on the host is reached with `adb reverse` (for example `adb reverse tcp:8081 tcp:8081` for Metro). An
  isolated Emulator does not start without pasta; `false` restores the old networking. The setting applies to devices
  started after a restart; ready spares started under the other setting are replaced.
- On **WSL2**, enable nested virtualization in WSL Settings or set `nestedVirtualization=true`
  under `[wsl2]` in `%UserProfile%\.wslconfig`. After changing it, run `wsl --shutdown` from
  PowerShell and reopen the distro. Check that the service account can open `/dev/kvm` read/write.
  Run `"$ANDROID_SDK_ROOT/emulator/emulator" -accel-check` in the distro. A software renderer works without host GPU passthrough: the default `gpu` is `lavapipe`
  (Mesa's CPU Vulkan, the Emulator's default software renderer since 36.4.9, which deprecated
  `swiftshader_indirect`); set `host` on a host with working accelerated graphics. Each reservation owns a writable
  AVD, and every launch starts from clean user data with snapshots disabled. Google documents
  snapshot reliability issues with software rendering.
  [WSL settings](https://learn.microsoft.com/en-us/windows/wsl/wsl-config) ·
  [Graphics and KVM](https://developer.android.com/studio/run/emulator-acceleration) ·
  [Snapshot requirements](https://developer.android.com/studio/run/emulator-snapshots)

Restart Graftdeck and open **Platforms › Android · Emulator** to see the SDK and system-image checks
with commands you can run yourself. Installation admins can also start **Install** and **Remove** jobs for Android
images there or use `android_image_list`, `android_image_install` and `android_image_remove` through MCP.
The default image and images in use by a session are protected from removal. If an install job reports a licence
requirement, review the [Android SDK License Agreement](https://developer.android.com/studio/terms) and accept it
yourself by rerunning the installer or running `sdkmanager --sdk_root="$ANDROID_SDK_ROOT" --licenses` as the
Graftdeck service account on the engine host. Then retry the job. For KVM and other host checks, use **Engines › android** or run
`graftdeck doctor`. For Gradle source builds, also install the SDK platforms and build-tools your project
specifies, then set `backend.android.sdk_dir`. APK uploads work with the Emulator packages above.

To verify or download the scrcpy server, use **Platforms › Android · Emulator › Verify or fetch scrcpy server**
or run `graftdeck android-image fetch`. The job also prints the manual SDK instructions.
A failed server download returns an error even in `auto` mode.
To install it manually with the example scrcpy settings, download the
[scrcpy v5.1 device server](https://github.com/Genymobile/scrcpy/releases/download/v5.1/scrcpy-server-v5.1)
and verify it before copying it to the default state path.

```sh
printf '%s  %s\n' '7adb82c9634e015df3b34d7eef44a2a0fde4cd2a5d302a886e438e47f15c1739' scrcpy-server-v5.1 | sha256sum -c - &&
  install -D -m 600 scrcpy-server-v5.1 "$HOME/.graftdeck/android/scrcpy/scrcpy-server-v5.1"
```

Before switching engines, set `pool.size` to zero, restart to drain the old engine's spares,
and close its Android sessions. Select `emulator`, `cuttlefish` or `physical` and restart again. When switching to
`emulator` or `cuttlefish`, the switch in **Engines** sets `pool.size` back to one when the memory estimate
(`panel.pool_memory`) has room for a ready device; edit it if you want another size. When switching to Cuttlefish,
follow the Cuttlefish setup above if its image is missing. To switch from Cuttlefish to the Emulator, you can also
rerun the installer and accept the SDK licence after draining the old engine.

### Maestro flows (optional)

`session_test {flow}` runs [Maestro](https://maestro.dev) flows on Android sessions. Install Maestro on the engine host
(it needs Java 17, which Android source builds use too) from its release, checking the checksum GitHub lists for it:

```bash
curl -fsSLO https://github.com/mobile-dev-inc/maestro/releases/download/cli-2.13.0/maestro.zip
sha256sum maestro.zip   # ccc536679ed35e3a84b7e9e5c364f2371204c291fb331fec8c00e3e496dda5ff for 2.13.0
mkdir -p ~/.local/share/maestro-2.13.0 && unzip -q maestro.zip -d ~/.local/share/maestro-2.13.0
```

Then set `backend.android.maestro` to `~/.local/share/maestro-2.13.0/maestro/bin/maestro` and restart. A flow's
`runScript`, `evalScript` and `http` steps run JavaScript in Maestro on the engine host, and `runFlow` and `addMedia`
read files there, so flows run only where `backend.android.source_builds` permits Gradle. Graftdeck turns off Maestro's
analytics and update check for every run (`MAESTRO_CLI_NO_ANALYTICS`, `MAESTRO_DISABLE_UPDATE_CHECK`). Tried with
Maestro 2.13.0 on Cuttlefish (Android SDK 37) on the Windows test PC, 14 Dec 2026.

### Physical Android phones (experimental)

Graftdeck can lease real Android phones attached to the engine host: over USB, or paired over Wi-Fi with
`adb pair` and `adb connect`. A phone cannot be reset like a virtual device, since its accounts, files and other
apps stay on it, so each phone belongs to one organization and only that organization's sessions get it.

**Requirements**: Android's platform-tools (`adb`) on the engine host; on each phone, Developer options with USB
debugging (or Wireless debugging) on, and this computer allowed ("Always allow from this computer"). On Linux, a
udev rule for the phone and the service user in `plugdev` (otherwise adb lists it as "no permissions"). Keep the
phone unlocked with its screen on while sessions use it: Graftdeck does not change a phone's lock screen.

**Configuration** (`graftdeck.json`; the organization ID is under **Settings › Organization**):

```json
"android": {
  "engine": "physical",
  "models": {"Pixel 8": "", "Galaxy S24": ""},
  "default_model": "Pixel 8",
  "pool": {"size": 0},
  "phones": [
    {"serial": "35221FDH2000AB", "model": "Pixel 8", "organization": "o_1a2b3c4d5e6f"},
    {"serial": "192.168.1.20:5555", "serialno": "R5CT1234567", "model": "Galaxy S24", "organization": "o_6f5e4d3c2b1a"}
  ]
}
```

`serial` is what `adb devices` lists. For a Wi-Fi phone also set `serialno` to its `adb -s <serial> shell getprop
ro.serialno`: Graftdeck checks it on every connection, so an address that moved to another phone is refused.

List each phone once, under one adb serial: a phone listed under both its USB serial and its Wi-Fi address (the
same `ro.serialno`, which defaults to `serial`) is refused at startup, as it would be leased twice. To move a phone
from USB to Wi-Fi, change its entry with no session on it. A lease written by an earlier
build without the phone's `serialno` puts only that phone in quarantine: **Engines** shows it, it is not leased
again, and its release is retried once its identity can be checked (or delete its record with no session on it).

**What a session does to a phone**: it installs and runs apps, takes screenshots, drives input and the live screen.
When it closes, Graftdeck uninstalls the apps the session installed (an app that was on the phone before is left,
in the version the session installed), deletes the scrcpy server it put on the phone and frees the phone. If the
phone is unreachable then, it stays out of use and **Engines** shows "releasing" until the release is retried with
the phone back. Graftdeck never reboots, resets, powers or unlocks a phone, and keeps no pool of phones.

**Engines** lists every phone with its state and what to do: unauthorized (accept the USB debugging prompt),
offline, no permissions, not attached or not connected.

Not yet verified on real phones: everything here was tested against a fake adb.

## 7. Run a first app

To verify the setup with the sample app in this repository ([examples/HelloWorld](../examples/HelloWorld/README.md)).
It is a source project, so it needs the SDK from step 6:

1. Zip the `examples/HelloWorld` folder.
2. In the panel, open **Devices › New device**, choose **Upload**, and upload the zip file.
3. Choose a device and an iOS version, then wait for the simulator to boot. The screen shows `"Hello, World!"`.

You can also upload a zipped `.app` bundle or an `.ipa` file on the same screen.

## 8. Invite people and connect agents

- **Invite people:** open **Team > Invite** and send the invite link. Each person chooses their own password. You pick their role and can remove them at any time.
- **Connect agents:** open **Agents > Connect an agent**. The dialog gives you the connection command in both Bash and PowerShell forms.

## Security

Each engine is one trust boundary. Anyone who can run builds on an engine can reach every other team's work on it. This applies to both x86sim and xnulinux. The default SSH user for xnulinux is `root`. Give teams that must not see each other's work separate engines.

On a native install, x86sim runs under the same OS account as Graftdeck by default. Anyone who can run a build can read Graftdeck's state, including its keys. For a team you do not fully trust, run the engine under its own OS account. Set both `backend.x86sim.command` and `backend.x86sim.shell` to run as that account and keep Graftdeck's state private to the service account.

Android source projects run their own Gradle wrapper as the Android host account. With the local Emulator this is Graftdeck's account, which can read service keys and other teams' AVDs. Private directory permissions and Gradle SDK settings cannot isolate builds under the same account. Builds also share the account's Gradle home: downloaded dependencies and Gradle's build cache, which Graftdeck turns on (`--build-cache`) so a project built before rebuilds from cached task outputs. Use separate installations and OS accounts for teams that do not trust each other.

`backend.android.source_builds` applies to all three Android engines (Cuttlefish, Emulator and physical phones). The default `single-team` permits Gradle only when Graftdeck can confirm exactly one organization at build time. Use `off` to disable it, or `on` only if you trust every contributor with the host account. Prebuilt APKs work in all three modes. Drain builds and clean the host before adding an untrusted team.

Use a panel hostname on which browsers cannot reach the engine's raw port, or block browser access to that port entirely. Browsers send cookies to every port on the same host.

Graftdeck sends the engine's main key to `backend.x86sim.serve.url`. Keep that address on loopback or reach it over a private, authenticated link.

**Secrets for agents.** Values are encrypted with AES-256-GCM under `<home>/secrets.key` (made on first start, mode
0600) and stored in `<home>/secrets.json`. Graftdeck refuses a key file that other users can read and never replaces a
damaged one: without it the stored secrets cannot be read. Anyone who can read both files (the service account, an
engine running under the same account, a backup) can read the secrets. A typed value reaches the device as input: on
Android over adb `input text` (briefly visible in the engine host's process list) when scrcpy is not running; the
engine's own logs are outside Graftdeck's control. An app can show the value on screen or in its log (exports mask
stored values and the old values of replaced or deleted ones; live app logs and a field the app copies the value into show what
the app shows).

A secret's value is 8 to 4096 bytes, not counting spaces at either end. Exports mask stored values
wherever an app's log repeats them, and shorter text cannot be masked without hiding ordinary log text,
so a short PIN is not stored. When a secret is replaced or deleted, its old value stays in
`secrets.json`, sealed under the same key, so that exports still mask it in logs written before.
Graftdeck keeps an organization's last 200 old values. `secrets.key` and `secrets.json` must be regular
files in Graftdeck's home: Graftdeck refuses symbolic links there, so copy a key from a mounted secret
rather than linking it.

**CI sign-in (GitHub Actions OIDC).** The panel fetches GitHub's signing keys from
`https://token.actions.githubusercontent.com/.well-known/jwks` (cached for an hour, refetched at most once a minute for
an unknown key id), so the panel host needs outbound HTTPS to it. A token must carry this installation's audience:
`panel.public_url`, or `agents.ci_audience` when set. GitHub Enterprise Server issuers are not accepted.

## Upgrading

- **Sign in again on HTTPS.** The browser session cookie now uses the secure `__Host-` prefix. If the panel reports conflicting cookies on HTTP, clear site cookies for the panel and its parent domain, then sign in again.
- **Rotate old agent tokens.** On first opening the account database, Graftdeck gives previously non-expiring agent tokens a deadline of `agents.legacy_ttl` (default `720h`, or 30 days). The `tokens.expiry` warning records the count and UTC deadline. Replace these credentials in CI and MCP clients before that date. Restarts keep the deadline.
- **Check the link address** on Agents and in the Invite dialog. An explicit `panel.public_url` wins for invitations, password resets, MCP sign-in and agent uploads. Set it to the address remote clients can reach. With it unset, the panel uses a matching request address on its own port, including a wildcard listener's actual destination IP. A local panel with no public URL accepts `localhost`, `127.0.0.1` and `[::1]` as frame ancestors on that port. Set `panel.device_public_url` for a proxied relay, including its path prefix. The proxy must also route the engine's WebSocket traffic to the relay.
- **Live screens renew automatically.** Control links last `panel.control_ttl` (15 minutes by default). Watch-only frames and shares use `backend.x86sim.serve.link_ttl` (2 hours). The panel keeps the current screen while the next connects. The bundled viewer signals when video is live. An engine's own page switches when it finishes loading.
- **Builds no longer receive `.git` by default.** If version stamping runs Git during a build, set `"sync_git": true` inside `session` and restart. This sends Git metadata to both kinds of build host for all projects. Enable it only for trusted sources and engines. Redacting a cloned origin leaves other settings, credentials, hooks and history in server folders and uploaded repositories. A shallow clone still has limited history.
- **Browser test tools (CORS).** `panel.webdriver_cors_origins` lists exact origins (such as
  `["https://inspector.appiumpro.com"]`) whose pages may call the WebDriver gateway (`/wd/hub` and the Appium 2+ root
  routes) with a token in `Authorization`. Empty by default; never `*`; the panel's API and MCP send no CORS headers,
  and a panel cookie alone never authorizes such a request. Restart Graftdeck after changing it.
- **Git sources must be on public addresses.** A session's app from an https repository is cloned only when every
  address of its host is public; loopback, private, link-local, CGNAT and other reserved addresses are refused (the
  error names the class). For an internal git server, list its host name or network in `uploads.git_allowed_hosts`
  (for example `["git.internal.example", "10.20.0.0/16"]`). Clones are pinned to the checked address (Git 2.37 or
  newer), do not follow redirects and ignore proxy variables and the server's Git configuration. Certificates are
  checked against the system's trust store: `GIT_SSL_*` variables (such as `GIT_SSL_NO_VERIFY` or `GIT_SSL_CAINFO`) are
  ignored, so add an internal certificate authority to the system store.
- **Check source limits.** Panel and restricted MCP projects must resolve inside `paths.projects`. Move externally linked repositories inside that folder or use a Git source. Only installation admins can use outside paths in MCP, including local stdio with `GRAFTDECK_MCP_ADMIN=1`. Dangling internal archive links are allowed. Directories, symlinks and skipped metadata count toward `uploads.max_files`. The tar byte budget includes headers and padding. Increase `uploads.max_unpacked_mb` for archives close to that limit. Git has a separate `uploads.checkout_bytes` budget (8 GiB, including `.git` and temporary packs). `uploads.max_clones` defaults to two per serving process across all teams. A busy request waits up to five seconds for a slot before asking you to retry.
- **Recover pending releases locally.** Graftdeck retries `release_pending` sessions and keeps their slots reserved. If the engine has been removed, first verify that the device is gone and its links are invalid. Only then run the command below with the exact `pending_device` from the session record. This records your confirmation and frees the slot without contacting the engine.

```bash
graftdeck down SESSION --confirm-released DEVICE_ID
```

- **Repair unreadable sessions.** A session directory with an unreadable record can block new sessions. The installation admin sees its name in the admission error. Restore the record from a backup or, after checking for a live device, move the incomplete directory outside `paths.sessions`. Hidden staging directories are ignored.

## Updates, backups, a forgotten password

If you installed with `--home` other than `~/.graftdeck`, include the `GRAFTDECK_HOME` and `GRAFTDECK_CONFIG` variables printed by the installer when you run these commands. On Windows, run them inside the WSL distro.

### Updates

Check whether a newer release is available at `update.url`:

```bash
graftdeck update --check
```

Install the update (signature and checksum verified; the previous binary stays as `graftdeck.prev`):

```bash
graftdeck update
```

Install an equal or older version:

```bash
graftdeck update --force
```

Roll back to the previous binary:

```bash
graftdeck update --rollback
```

`graftdeck update` installs a release only when its `SHA256SUMS.sig` is the Graftdeck release key's signature of its
`SHA256SUMS` and that file lists the binary's and `VERSION`'s SHA-256. Releases v0.9.0-rc.1 to v0.9.0-rc.7 have no
signature: from those versions `graftdeck update` (their own, older code) still updates onto a signed release, checking
only the binary's checksum, but a current binary refuses to install them. To install files you checked yourself (or
your own `scripts/release.sh` build), put them in a folder and pass `--url file:///PATH/TO/FOLDER`; a folder without
`SHA256SUMS.sig` is installed with a warning, checked against its `SHA256SUMS` only.

A `--from` install has no update address until you set `update.url`. Use a moving latest-release address whose `VERSION`, binary, and checksum advance together.

The installers set `update.url` to the newest stable release, which skips release candidates; a v0.9.0 release
candidate moves on to v0.9.0 with a plain `graftdeck update`. To try a release candidate, name its release:

```bash
graftdeck update --url https://github.com/graftdeck/graftdeck/releases/download/vX.Y.Z-rc.N
```

Restart the service after an update.

On Linux:

```bash
systemctl --user restart graftdeck
```

On macOS:

```bash
launchctl kickstart -k gui/$(id -u)/dev.graftdeck.serve
```

`graftdeck update` leaves x86sim as it is. To move an existing installation to the x86sim release this Graftdeck was
tested with, stop the service and run the release's `install.sh` again with `--x86sim yes` (on Windows inside the WSL
distro); `x86sim update` takes x86sim's newest instead. Each version unpacks beside the older one, and iOS is
pre-translated again once: a minute or more, during which no pool iPhone is ready.

### Backups and restore

Create a backup archive:

```bash
graftdeck backup
```

Create a smaller backup that skips screenshots and recordings:

```bash
graftdeck backup --small
```

Restore from a backup archive (stop the Graftdeck service first):

```bash
graftdeck restore FILE.tar.gz
```

Overwrite existing files during restore:

```bash
graftdeck restore --force FILE.tar.gz
```

The backup contains regular files under `paths.home`, including the account database, audit log, and any configuration, setup key, sessions, and logs stored there. The command names configured recovery paths it omits, such as a configuration or session directory outside home. Back those up separately, and restore them at the paths your configuration expects before restarting.

The archive excludes symlinks, lock files, the Xcode library, caches, uploads, and git checkouts. x86sim's runtimes and SDK live on the engine and are outside this recovery boundary. Uploads and git checkouts older than `uploads.keep_days` (14) are removed unless a live session uses them.

The backup holds `secrets.key` and `secrets.json`: treat it like the key itself.
### Users and a forgotten password

List users:

```bash
graftdeck users list
```

Reset a user's password:

```bash
graftdeck users reset EMAIL
```

Grant admin rights to a user:

```bash
graftdeck users admin EMAIL on
```

Re-enable a disabled user:

```bash
graftdeck users enable EMAIL
```

### Prometheus metrics

`GET /metrics` gives Prometheus text metrics when `panel.metrics` allows it: `off` (the default), `local` (requests
from this machine that no proxy passed on, for a Prometheus on the same host) or `token` (a bearer token of an
installation admin). It reports `graftdeck_build_info`, `graftdeck_sessions{state,backend}` for live sessions,
`graftdeck_pool_devices{backend,state}` (ready, booting, leased), `graftdeck_engine_healthy{backend}`,
`graftdeck_uptime_seconds`, `go_memstats_alloc_bytes` and `go_goroutines`; no organization, session or user is a
label. Checked on the Windows test PC on 14 Dec 2026 with `local`: the host's own request was answered, one carrying
`X-Forwarded-For` got 403.

## Requirements

- **x86sim (x86-64 Linux):** Ubuntu 24.04 or later, Debian 13, or Fedora 39 or later (glibc 2.39 or newer), kernel 6.11 or newer recommended, dedicated vCPUs, 16 GB RAM or more recommended (about 6 GB idle, 2.5–3 GB per running simulator; a session peaks near 14 GB under FEX), 60 GB or more free disk space (about 45 GB free while a runtime unpacks and about 27 GB per runtime, plus room for an Xcode `.xip` and its unpacked copy if building from source). A GPU with Vulkan is optional; without one, the simulator draws on the CPU. No KVM or nested virtualization is needed.
- **Windows:** Windows 11, or Windows 10 version 2004 or later, with WSL2 and systemd (`install.ps1` turns systemd on).
- **Android (Cuttlefish):** x86-64 Linux or WSL2 with read/write `/dev/kvm`, Debian or Ubuntu, 4 GB RAM and 2 CPUs per device (configurable), about 3 GB of disk for the image.
- **Android (Google's Emulator):** x86-64 Linux or WSL2 with read/write `/dev/kvm`, a Java 17 or newer runtime for
  sdkmanager, and licensed Android SDK tools and a system image (about 3.5 GB RAM per running device).
- **Android (physical phones, experimental):** `adb` on the engine host, USB or paired Wi-Fi phones with USB/Wireless debugging authorized (udev rule and `plugdev` group on Linux), each assigned to one organization.
- **xnulinux (experimental):** arm64 Linux with pointer authentication (PAC), 4K pages, and the kernel at EL1; at least 16 GB RAM (24 GB for the hosted macOS with a simulator and a build); a macOS system disk made on a Mac.
- **xnulinux on vmapple (experimental):** bare-metal arm64 Linux 6.4+ at EL2 with read/write `/dev/kvm`, pointer authentication, a 16 KiB stage 1 granule, NVIDIA's Vulkan driver, about 100 GiB free disk, and `vmapple-cli` with its patched QEMU, Reims, metal2vulkan and OpenAVB ROM.

## xnulinux (experimental)

xnulinux runs macOS on arm64 Linux. It requires:

- An arm64 Linux host with pointer authentication (PAC), 4K pages, and the kernel running at EL1.
- At least 16 GB RAM (24 GB with a simulator and a build).
- A kernel module and a reboot for its memory carve-out.
- A macOS system disk made on a Mac.

Installing Graftdeck with `--backend xnulinux` only checks the host and points to this section:

```bash
bash install.sh --from graftdeck-linux-arm64 --backend xnulinux
```

The engine itself (its kernel module, the memory carve-out and reboot, the kernel collection and the macOS disk) is
set up by following xnulinux's own README. Graftdeck drives it once it runs (`backend.xnulinux`: the hosted macOS over
SSH and its Linux host).

**Slim simulators.** A hosted macOS with 8 GB does not keep a stock simulator alive through a build: in the lab
(4 CPUs, 8 GB, 13 Dec 2026) jetsam ended processes for lack of memory and CoreSimulator died during an install, at a load
average of 744. [simslim](https://github.com/MobAI-App/simslim) (MIT) turns a simulator's background services off.
Slim, the same HelloWorld built in 15–19 s, installed and launched with no jetsam event, and the simulator used
632–716 MB. Build simslim on a Mac (`go build ./cmd/simslim` in its source; it runs on macOS only), copy it into the
hosted macOS and set `backend.xnulinux.simslim` to its path there, for example `"/var/root/simslim"`. Each new
simulator then boots slim (simslim needs about 15 s more on a first boot); leave the setting empty for stock simulators.
An app that needs one of the services turned off (iCloud, push, Siri and others; `simslim profiles` lists them) needs
a stock simulator.

### vmapple (experimental)

Instead of xnulinux's kernel module, the hosted macOS can run as QEMU's `vmapple` machine under KVM, booted by
[vmapple-cli](https://github.com/Lakr233/vmapple-cli) (MIT), with no Mac and no root. Its author has tested it only
on NVIDIA DGX Spark.

**Requirements** (from vmapple-cli's README and host-compatibility notes): bare-metal arm64 Linux 6.4 or later at
EL2 with `/dev/kvm` writable by the Graftdeck user; a CPU with pointer authentication and a 16 KiB stage 1 granule
(`vmapple-cli probe` checks it; the host's own page size does not matter); NVIDIA's Vulkan driver; about 100 GiB of
disk for a restore. vmapple-cli also needs its patched QEMU, Reims, metal2vulkan and the OpenAVB ROM (see its
README). The Linux host must keep the guest running after the SSH connection that started it ends (logind's
`KillUserProcesses=no`, Ubuntu's default, or `loginctl enable-linger <user>`).

**Set up the VM** on the Linux host with vmapple-cli, then make macOS reachable over SSH with a key, as for
xnulinux: `vmapple-cli create`, `restore` (or `pull`), `account`, a first `boot`, Remote Login on in macOS with the
Graftdeck key in the user's `authorized_keys`, Xcode and a simulator runtime installed. Stop it with
`vmapple-cli stop`.

**Configure** `backend.xnulinux`:

```json
"xnulinux": {
  "host": "192.168.64.5", "user": "admin", "key_file": "/home/me/.ssh/graftdeck_macos",
  "linux_host": "spark",
  "host_mode": "vmapple",
  "vmapple": {"cli": "~/.local/bin/vmapple-cli", "vm_dir": "~/vms/sonoma",
              "qemu": "/opt/hmacos/qemu/build/qemu-system-aarch64", "rom": "/opt/OpenAVB/OpenAVB.bin",
              "cpus": 4, "memory_gib": 8, "boot_timeout": "10m", "stop_timeout": "2m"}
}
```

Graftdeck boots the guest with the first session that needs it (`vmapple-cli boot`, detached, its output in
`<vm_dir>/graftdeck-boot.log`) and waits up to `boot_timeout` for macOS to answer over SSH. An admin stops it from
**Engines › xnulinux › macOS** (`Stop macOS`) or with `POST /api/backends/xnulinux/hosted/stop` once no session is open
(`vmapple-cli stop`). From that check until the guest has
stopped, Graftdeck opens no session on xnulinux (409: try again when it has stopped), and a second stop gets 409 too. Graftdeck never kills QEMU
or the boot: vmapple-cli counts that as a failed boot, and after a few the guest starts in recovery. A guest that
does not answer in time is left running and reported.

**Engines** shows `vmapple-cli doctor` and `vmapple-cli probe` line by line with fixes, and whether the guest is
stopped, starting or running. `install.sh --backend xnulinux` also says whether this host can run vmapple.

Not yet verified on a vmapple-capable host: tested against a fake vmapple-cli. The hosted page's quick frame and
its mouse and keyboard input work only with the xnulinux module; with vmapple it shows `vmapple-cli screenshot`.

macOS itself is licensed for Apple hardware only.

xnulinux will remain experimental until it has:

- A repeatable install on more than one kind of host.
- A published guide for creating the macOS system disk.
- The same end-to-end tests as x86sim.

## macOS (lab)

This setup is unsupported and is for development and testing only. It is slower than a native Linux host.

On an Apple Silicon Mac, Graftdeck runs natively and reaches its backends in Linux VMs:

- x86sim in an amd64 container under FEX-Emu in an arm64 VM.
- xnulinux in another arm64 VM.

`lab/graftdeck-mac.json` holds this configuration (`backend.x86sim.command` and `backend.x86sim.shell` go through `limactl shell`, and `backend.xnulinux.ssh_options` goes through the VM's SSH config).

macOS asks for permission when a background service (the LaunchAgent) opens files in `~/Documents`, `~/Desktop`, or `~/Downloads`, and asks again for every new build of Graftdeck because macOS treats a new binary as a new program. Until someone answers the dialog, the service waits and the panel does not start. Keep `GRAFTDECK_HOME`, the projects folder, and the VMs outside those folders, or answer the dialog once per build.

## Licences

Graftdeck is open source under the [Apache License 2.0](../LICENSE) and ships nothing from Apple.

x86sim is licensed under GPL-3.0-or-later, and xnulinux is a separate program that Graftdeck drives.

Apple's licence terms allow Apple's SDKs, simulator runtimes, and macOS only on Apple-branded computers. Running them on hardware that is not Apple's is outside Apple's licence terms and is the user's decision and responsibility.
