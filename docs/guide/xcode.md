# Installing Xcode

Every iOS simulator on `x86sim` needs Apple's own simulator components (`SimulatorHID`, `CoreSimulatorBridge`) from your copy of Xcode. Without them, a simulator boots with no touch or keyboard input. The same Xcode provides the iOS SDK needed to build apps from source.

Graftdeck and `x86sim` never ship Apple software. You bring your own Xcode and handle Apple's licence terms yourself. See [Apple software and third-party terms](../INSTALL.md#licences).

## Where Xcode goes

Xcode (both the `.xip` archive and its unpacked SDK) always goes on the **engine machine**:

- **Your own PC (Windows)**: inside the `Graftdeck` WSL2 distro (or read from Windows via `/mnt/c/...`).
- **Your own PC (Linux)**: on that Linux machine.
- **A Linux server**: on the server, not on the laptop where you open the browser panel.

Make sure the engine machine has enough free disk space for both the `.xip` file and its unpacked copy.

## 1. Get Xcode

1. Go to [Apple Developer Downloads](https://developer.apple.com/download/all/) and sign in with a free Apple ID.
2. Download `Xcode_<version>.xip` (for example `Xcode_27.2.xip`).

Alternatively, you can let `x86sim` download Xcode directly on the engine machine using your Apple Account (see step 3 below). Graftdeck never sees your Apple credentials.

## 2. Place the `.xip` for installation

If you already have the `.xip` before running the installer:

### Own PC — Windows (WSL2)

1. Save `Xcode_<version>.xip` in the `Downloads` folder of the Windows user who runs `install.ps1`. The installer automatically picks the most recently modified `Xcode_*.xip` file there.
2. To pick a file in another folder:
   - Running `install.ps1` from a file: pass `-Xcode 'C:\path\Xcode_27.2.xip'`.
   - Running the one-line `irm ... | iex` command: set `$env:GRAFTDECK_XCODE = 'C:\path\Xcode_27.2.xip'` in PowerShell first.

### Own PC — Linux

1. Save `Xcode_<version>.xip` on the Linux machine.
2. Pass `--xcode /path/to/Xcode_27.2.xip` when running `install.sh`.

### Linux server

1. Copy `Xcode_<version>.xip` onto the server (for example with `scp`), then run `bash install.sh --xcode /path/to/Xcode_27.2.xip`.
2. Or install Graftdeck without `--xcode` first, then upload the `.xip` from your browser through **Platforms > iOS** (next section).

## 3. Install Xcode later from `Platforms > iOS`

Use this if you skipped Xcode during installation, or when you want to install Xcode on a server from your browser. You need an installation admin account.

1. Open **Platforms > iOS** in the panel.
2. Select **Change Xcode**.
3. Choose one of the four sources:
   - **Upload and install**: upload `Xcode_<version>.xip` from your browser. Uploads are resumable (default size limit: 20 GB). This works even when the `.xip` is on your laptop and Graftdeck runs on a remote server.
   - **Download URL**: paste a direct HTTPS link that works without signing in.
   - **Path on the engine machine**: enter a Linux path on the engine machine. On Windows WSL2, this can be a path inside the WSL distro or a Windows path under `/mnt/c/...` (for example `/mnt/c/Users/you/Downloads/Xcode_27.2.xip`).
   - **Download with an Apple Account**: sign in to your Apple Account on the engine machine (`x86sim account login`, or on x86sim's local browser page at `http://127.0.0.1:7380/`—forward port `7380` over SSH for a server). Then choose the Xcode version to download under **Platforms > iOS**. Graftdeck never sees your Apple ID or password.
4. Wait for the install job to finish. The first SDK build (`x86sim dev setup sdk`) takes about 7 to 14 minutes. The job also sets up Swift Build and XcodeGen for source builds and copies XCTest's platform files (`x86sim test fetch-platform ios`), so tests can run.
5. Check **Engines > x86sim** to confirm that Apple's simulator parts, the iOS SDK, and the XCTest platform files all pass.


## 4. Install a newer Xcode

### From the panel

1. Open **Platforms > iOS > Change Xcode**.
2. Upload the newer `Xcode_<version>.xip`, point to its path or URL on the engine machine, or download it with your engine-machine Apple Account.
3. Wait for the SDK build job to complete.

### From the installer

1. Rerun the installer with the new file:
   - Windows: `-Xcode 'C:\path\Xcode_<new>.xip'`
   - Linux: `--xcode /path/to/Xcode_<new>.xip`
2. Both installers skip an already complete matching Xcode version. To rebuild the same version from scratch, add `-RebuildXcode` (Windows) or `--rebuild-xcode` (Linux).
3. After the SDK finishes, the installers also refresh x86sim's XCTest platform files (`x86sim test fetch-platform ios`).

## Ask your agent

With an installation admin token connected to Graftdeck, paste this prompt to install an `.xip` that is already on the engine machine:

```text
Use the Graftdeck admin tools to install the Xcode .xip at <PATH_ON_ENGINE_MACHINE> on the x86sim engine and tell me when the iOS SDK is ready. Then check the x86sim engine status and report any remaining toolchain issues. Never ask for or print Apple credentials, tokens, or passwords, and stop and ask me before accepting any Apple licence on my behalf.
```

To check what Xcode version is active right now:

```text
Use the Graftdeck admin tools to list the Xcode installation on the x86sim engine and run a fresh backend health check. Report the active Xcode version, whether the iOS SDK and simulator parts are ready, and any fix commands shown. Never print tokens or passwords, and ask me before accepting any licence on my behalf.
```
