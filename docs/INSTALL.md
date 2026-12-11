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

1. **Open the panel** at the address the installer printed and **create the owner account** with the setup code it
   printed (also in `~/.graftdeck/panel.token`; `http://<panel>/?setup=<code>#/setup` fills it in). The setup code works
   for the first account only; afterwards it is a local admin key for `Authorization: Bearer` clients on the machine.
2. **Engines** page: each engine's host check with the command that fixes each warning, and its own console (x86sim's
   first-run setup, Darling and the iOS runtime, is in its console).
3. **Xcode** page: which Xcode each engine builds with. To change it, add an `Xcode_<version>.xip` (downloaded from
   developer.apple.com with your Apple account) to the Xcode library by upload, link or a path on the machine, then
   "Install on <engine>". An engine with its own Apple Account (x86sim) can download Xcode itself once you signed in on
   its machine (`x86sim account login`). Simulator runtimes download and delete there too.
4. Open a **New simulator** with your app (Simulators), **connect an agent** (Agents), **invite people** (Team).

## Security

Each engine is one trust boundary. Anyone who can run builds on an engine can reach every other team’s work
on it. This applies to both x86sim and xnulinux. The default SSH user for xnulinux is root. Give teams that
must not see each other’s work separate engines.

On a native install, x86sim runs under the same OS account as Graftdeck by default. Anyone who can run a build can
read Graftdeck’s state, including its keys. For a team you do not fully trust, run the engine under its own OS
account. Set both `backend.x86sim.command` and `backend.x86sim.shell` to run as that account and keep Graftdeck’s
state private to the service account.

Use a panel hostname on which browsers cannot reach the engine’s raw port, or block browser access to that port
entirely. Browsers send cookies to every port on the same host.

Graftdeck sends the engine’s main key to `backend.x86sim.serve.url`. Keep that address on loopback or reach it over
a private, authenticated link.

## A server (VPS) or a desktop you share

Pick an **x86-64 Linux** host for x86sim: dedicated vCPUs, 16 GB RAM or more (about 2.5–3 GB per simulator running at
once), 60 GB+ disk, Ubuntu 24.04+ (glibc 2.39), kernel 6.11+ recommended; no KVM or nested virtualization is needed
(x86sim translates, it does not virtualize). xnulinux needs ARM64 hardware with special kernel settings: not a typical
VPS.

```bash
# on the server
bash install.sh --url https://<where releases are>        # or --from graftdeck-linux-amd64
```

Then make the panel reachable for the people who use it, one of:

| Way | Settings |
|---|---|
| SSH tunnel (just you) | `ssh -L 7390:127.0.0.1:7390 -L 7391:127.0.0.1:7391 user@server`; nothing to change |
| A private network: NetBird, Tailscale, ZeroTier, a LAN | `panel.listen` and `panel.device_listen` on the private address (e.g. `100.x.y.z:7390` / `:7391`), `panel.public_url` and `panel.device_public_url` to the same addresses |
| A reverse proxy with TLS (Caddy, nginx, Traefik) | proxy `https://deck.example.com` to `127.0.0.1:7390` and `https://screen.deck.example.com` to `127.0.0.1:7391`; set `panel.public_url` and `panel.device_public_url` to those https addresses (cookies become Secure) |

The live screen of a simulator is Graftdeck's own viewer, which the device relay serves under `panel.device_viewer_path`
(default `/graftdeck`) on the relay's address. Behind a proxy that path must reach the relay like the rest of it. Set
the key to `""` to show x86sim's own device page instead (for example if a future x86sim no longer ships the script
the viewer loads).

Invitation links and MCP sign-in use the address the panel was opened at. Then invite people from Team › Invite: each
chooses their own password; you pick their role and can remove them at any time.

## Updates, backups, a forgotten password

```bash
graftdeck update --check            # is there a newer release at update.url?
graftdeck update                    # install it (checksum verified); the previous binary stays as graftdeck.prev
graftdeck update --rollback         # back to the previous one
graftdeck backup                    # accounts, configuration, setup key, sessions, audit; not Xcode files or uploads
graftdeck restore FILE.tar.gz       # with Graftdeck stopped
graftdeck users list | reset EMAIL | admin EMAIL on | enable EMAIL
```

Restart the service after an update (`systemctl --user restart graftdeck`, on macOS
`launchctl kickstart -k gui/$(id -u)/dev.graftdeck.serve`). Uploads and git checkouts older than `uploads.keep_days`
(14) are removed unless a live session uses them.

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
