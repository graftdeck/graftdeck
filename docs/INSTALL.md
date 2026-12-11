# Installing Graftdeck

Graftdeck is one binary (`graftdeck`, Go, no dependencies) plus a backend that runs Apple's tools. The installer puts the
binary in place, writes a configuration, starts Graftdeck as a user service and prints the panel's address.

| Host | Backend | Command |
|---|---|---|
| x86-64 Linux (bare metal, a VPS with dedicated cores, a VM) | x86sim | `bash install.sh --from graftdeck-linux-amd64` |
| Windows 10 2004+ / 11 | x86sim in WSL2 (Ubuntu) | `powershell -ExecutionPolicy Bypass -File install.ps1 -From C:\path\graftdeck-linux-amd64` |
| arm64 Linux with pointer authentication (DGX Spark, Graviton bare metal) | xnulinux | `bash install.sh --from graftdeck-linux-arm64 --backend xnulinux` |
| Apple Silicon Mac | both, in Linux VMs (lab) | see "macOS" below |

`--url BASE` instead of `--from FILE` downloads `BASE/graftdeck-<os>-<arch>` and checks it against its `.sha256`.
Other options: `--prefix DIR` (default `~/.local/bin`), `--home DIR` (default `~/.graftdeck`), `--listen ADDR`
(default `127.0.0.1:7390`), `--device-listen ADDR` (the live-screen relay, default `127.0.0.1:7391`), `--no-service`,
`--dry-run` (prints every step, changes nothing).

The installer never runs sudo and installs no Apple software. Steps that need root (enabling linger so the service
outlives your login, x86sim's Darling layer in its system mode) are printed for you.

## After installing

1. Open the panel: the address the installer printed (`http://127.0.0.1:7390/?t=<token>`; the token is in
   `~/.graftdeck/panel.token`). From another machine, forward the port over SSH (`ssh -L 7390:127.0.0.1:7390 -L
   7391:127.0.0.1:7391 host`) rather than listening on a public address.
2. Backends page: the host check of each backend, with the command that fixes each warning. x86sim's own first-run
   setup (Darling, the iOS runtime from Apple's catalogue) is in its own panel, opened from there.
3. Xcode page: which Xcode each backend builds with. Each backend brings its own: x86sim's setup builds its SDK from an
   `Xcode_*.xip` you download from developer.apple.com with your Apple account (`x86sim dev setup sdk --xip`); xnulinux
   has Xcode installed in its macOS. Graftdeck lists .xip files in `~/.graftdeck/xcodes/` but does not prepare them yet.
4. Agents page: make a token for each agent and add Graftdeck's MCP to it (`docs/AGENTS.md`).
5. Settings page: every setting with its default; saving validates first and keeps the old file.

## Requirements (from the backends' own documentation)

- x86sim: x86-64 Linux with glibc 2.39+, kernel 6.11+ recommended, 16 GB RAM recommended (a session peaks near
  14 GB under FEX; about 6 GB idle), about 45 GB free disk while a runtime unpacks and about 27 GB per runtime. A GPU
  with Vulkan is optional (without it the phone draws on the CPU).
- xnulinux: arm64 Linux with pointer authentication, 4K pages and the kernel at EL1, at least 16 GB RAM (24 GB for the
  hosted macOS with a simulator and a build). The macOS system disk is made on a Mac (xnulinux's README).
- Windows: WSL2 with systemd (`install.ps1` turns it on). x86sim inside WSL2 has not been tested yet.

## macOS (lab)

On an Apple Silicon Mac Graftdeck runs natively and reaches its backends in Linux VMs: x86sim in an amd64 container
under FEX-Emu in an arm64 VM, xnulinux in another arm64 VM. `lab/graftdeck-mac.json` in the lab is that configuration
(`backend.x86sim.command` and `shell` go through `limactl shell`, `backend.xnulinux.ssh_options` through the VM's ssh
config). This path is for development and testing; it is slower than a native Linux host.

macOS asks for permission when a background service (the LaunchAgent) opens files in `~/Documents`, `~/Desktop` or
`~/Downloads`, and asks again for every new build of Graftdeck (a new binary is a new program to macOS). Until someone
answers, the service waits (seen 11 Dec: the panel did not start, its process blocked in `open()`). Keep
`GRAFTDECK_HOME`, the projects folder and the VMs outside those folders, or answer the dialog once per build.

## Licences

Graftdeck is open source and ships nothing of Apple's. Running Apple's SDK, simulator runtimes or macOS on hardware that is
not Apple's is outside Apple's licence terms; that is the user's decision and responsibility. x86sim (GPL-3.0) and
xnulinux are separate programs Graftdeck drives.
