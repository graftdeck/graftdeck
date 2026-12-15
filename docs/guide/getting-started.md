# Getting started

Graftdeck is a self-hosted device farm. It runs iOS simulators on `x86sim` (Linux or Windows WSL2) and Android virtual devices on Google's Android Emulator or Cuttlefish. You use devices from a web panel, and AI agents such as Claude Code and Codex drive the same live devices through Graftdeck's MCP server.

## Own PC vs server

Know which machine is the **engine machine** before you install:

- **Your own PC** (Windows 11/10 with WSL2, or an x86-64 Linux desktop): the engine and the browser are on the same computer. On Windows, Graftdeck creates a dedicated Ubuntu 24.04 WSL2 distro named `Graftdeck`. Your browser opens the panel at `http://127.0.0.1:7390/`.
- **A Linux server**: the engine and panel run on the server. You open the panel in a browser on your laptop or workstation over a private network, an SSH tunnel, or a reverse proxy. See [Running on a server](server.md).

Installs, Xcode `.xip` files, iOS runtimes, the Android SDK, and Android images always go on the **engine machine** (your Windows PC's WSL2 distro or the Linux server), not on a separate computer whose browser only shows the panel.

## Requirements

- **OS**: x86-64 Linux (Ubuntu 24.04 or later, Debian 13, or Fedora 39 or later; glibc 2.39+), or x86-64 Windows 11 / Windows 10 (version 2004 or later) with WSL2.
- **CPU**: x86-64 with 8 threads minimum (12 cores or more recommended).
- **Memory**: 16 GB minimum (32 GB recommended). Each ready or running iPhone or Android device needs about 3.5 GB of RAM, plus about 6 GB for the host.
- **Disk**: 60 GB free on an SSD minimum (100 GB or more on an NVMe SSD recommended).
- **Android**: read/write `/dev/kvm` on the engine machine (virtualization enabled in BIOS/UEFI, plus WSL2 nested virtualization on Windows 11). iOS on `x86sim` does not need KVM.

Full requirements are in [INSTALL.md](../INSTALL.md#requirements).

## 1. Install Graftdeck

Until the first stable release, use a release candidate's own installer (check the [releases page](https://github.com/graftdeck/graftdeck/releases) for the newest tag; `v0.9.0-rc.15` is shown below). Once stable releases exist, replace `download/v0.9.0-rc.15` with `latest/download`.

From `v0.9.0-rc.8` onward, both installers verify every downloaded file against `SHA256SUMS` and `SHA256SUMS.sig` using the Graftdeck release key. See [SECURITY.md](../../SECURITY.md#release-signatures) if you want to verify the installer script itself before running it.

### On Windows (own PC)

1. Optional for iOS: download `Xcode_<version>.xip` from [Apple Developer Downloads](https://developer.apple.com/download/all/) (free Apple ID) into your Windows `Downloads` folder. The installer picks the newest `Xcode_*.xip` there automatically. You can also add Xcode later; see [Installing Xcode](xcode.md).
2. Confirm Windows **OpenSSH Client** (`ssh-keygen.exe`, OpenSSH 8.1+) is installed. If missing, add it under Windows **Settings > System > Optional features**.
3. Open PowerShell and run:

```powershell
irm https://github.com/graftdeck/graftdeck/releases/download/v0.9.0-rc.15/install.ps1 | iex
```

4. If Windows needs to enable WSL2, approve the elevation prompt, restart Windows, and sign in again with the same account. Setup resumes automatically.
5. When asked about Android, choose whether to install it, then whether to accept Google's Android SDK License Agreement. Accepting installs Google's Android Emulator (Pixel devices with Google Play); declining installs Cuttlefish (pure AOSP). This question comes with v0.9.0-rc.9. See [Android](android.md).
6. Wait for the installer to finish. It fetches the newest stable iOS runtime (about 8 GB), sizes the ready-device pools from available memory, and prints the panel address and setup code.

### On Linux (own PC or server)

1. Confirm `ssh-keygen` (`openssh-client`) is installed.
2. On a remote server over SSH, start `tmux` or `screen` first so a dropped connection does not stop the install.
3. Download and run the installer:

```bash
curl -fsSLO https://github.com/graftdeck/graftdeck/releases/download/v0.9.0-rc.15/install.sh && bash install.sh
```

4. The Linux installer never runs `sudo`. If a step needs root (such as system packages or Cuttlefish prerequisites), run the exact command the installer prints.
5. When asked about Android, accept the Android SDK License Agreement for Google's Android Emulator or decline for Cuttlefish (from v0.9.0-rc.9). See [Android](android.md).
6. For iOS on Linux, finish x86sim Setup (Darling installation and host check) using the commands printed by the installer or [INSTALL.md](../INSTALL.md#5-finish-x86sims-setup).


## 2. Sign in for the first time

If Graftdeck runs on a remote server, set up a private network, SSH tunnel, or reverse proxy first. See [Running on a server](server.md).

1. Open the panel address printed by the installer (by default `http://127.0.0.1:7390/`).
2. Enter the setup code printed by the installer. It is also saved in `~/.graftdeck/panel.token` on the engine machine (inside the `Graftdeck` WSL distro on Windows).
3. Create the owner account and name your organization.

The setup code creates the first account only. After that, it works only as a local admin key on the engine machine.

Until the owner account exists there is no organization: the setup code already opens devices from scripts and agents on the engine machine, but uploads and tokens are refused with a message to create the first account.

## 3. Open your first device

1. For iOS, verify under **Platforms > iOS** that your Xcode SDK and an iOS 27 runtime are installed. If not, follow [Installing Xcode](xcode.md) and [iOS versions and runtimes](ios-versions.md).
2. For Android, verify under **Engines > Android** and **Platforms > Android** that the engine and system image are ready.
3. Select **Devices > New device**.
4. Pick a platform (iOS or Android), a device model, and a version.
5. Optionally attach an app: upload a zipped source project (such as [examples/HelloWorld](../../examples/HelloWorld/README.md) once the iOS SDK is ready), a zipped `.app`, an `.ipa`, or an `.apk`.
6. Start the device. A device from the ready pool opens in about a second; a cold boot takes longer.

## Next steps

- Running on a remote machine? Read [Running on a server](server.md).
- Need Xcode or another iOS version? Read [Installing Xcode](xcode.md) and [iOS versions and runtimes](ios-versions.md).
- Want to connect Claude Code or Codex? Read [Connecting AI agents](agents.md).

## Ask your agent

After connecting an agent to Graftdeck (see [Connecting AI agents](agents.md)), paste this prompt to verify your setup and open a first test device:

```text
Call the Graftdeck `status` tool with {} and report my role, the configured backends, and any unhealthy checks. Then list the available device models with `devices_models`, open a ready device on the default backend, wait until `session_wait` reports `ready`, take a `device_snapshot` to confirm the home screen is up, and close the session with `session_close`. Never print any tokens, setup codes, or passwords. If any step requires accepting a licence, stop and ask me first.
```

To have an agent help prepare a fresh Linux or Windows host before Graftdeck is connected:

```text
Help me install Graftdeck on this machine following docs/INSTALL.md and SECURITY.md (Release signatures). Check OS, RAM, free disk space, /dev/kvm (if I want Android), and OpenSSH (`ssh-keygen`). Show me the exact installer command before running anything. Verify downloaded release files against SHA256SUMS and SHA256SUMS.sig. Never print, echo, or paste the setup code, tokens, or passwords, and always stop and ask me before accepting any Apple or Android licence on my behalf.
```
