# Running on a server

By default, Graftdeck listens only on loopback (`127.0.0.1:7390` for the panel and `127.0.0.1:7391` for the live-screen relay). When Graftdeck runs on a separate server, configure remote access before inviting teammates or connecting remote AI agents, because invite links and agent setup commands use the panel's address.

## What runs where

Compare running Graftdeck on a server with running it on your own PC:

| What | On your own PC | On a server |
| --- | --- | --- |
| Graftdeck panel and MCP server | Your PC (WSL2 distro on Windows, or local Linux) | The Linux server (or dedicated Windows PC's WSL2 distro) |
| `x86sim`, Android Emulator, Cuttlefish | Your PC | The server |
| Xcode `.xip`, iOS runtimes, Android SDK, images | Your PC | The server |
| Source builds and session logs | Your PC | The server |
| Web browser and AI agent CLI | Your PC | Your laptop or workstation |

When Graftdeck runs on a server, your laptop needs only a browser (and your AI agent CLI if you connect one). Installs, Xcode files, runtimes, and Android images always go on the **server**.

Over SSH on a Linux server, run `install.sh` inside `tmux` or `screen` so a dropped SSH connection does not stop the installation.

## Choose how to reach the panel

Pick one of the three methods below. All three are documented in [INSTALL.md](../INSTALL.md#3-reach-the-panel-from-other-machines).

### Option 1: Private network (NetBird, Tailscale, WireGuard)

Use this when every user and agent shares a private mesh VPN with the server.

1. Find the server's private-network IP address (for example `100.64.0.5`).
2. If you are installing now, pass that address for both ports:

```bash
bash install.sh --listen 100.64.0.5:7390 --device-listen 100.64.0.5:7391
```

3. Allow TCP ports `7390` and `7391` in the server's firewall from that private network only.
4. If Graftdeck is already installed:
   1. Open **Settings** in the panel (or edit `graftdeck.json` on the server).
   2. Set `panel.listen` and `panel.device_listen` to the private-network IP and ports.
   3. Set `panel.public_url` (for example `http://100.64.0.5:7390`) and `panel.device_public_url` (for example `http://100.64.0.5:7391`).
   4. Restart Graftdeck (`systemctl --user restart graftdeck` on Linux).

### Option 2: SSH tunnel

Use this for quick single-user access without changing Graftdeck settings or opening firewall ports.

1. Leave Graftdeck listening on `127.0.0.1` on the server.
2. From your computer, forward both the panel port and the live-screen relay port:

```bash
ssh -L 7390:127.0.0.1:7390 -L 7391:127.0.0.1:7391 user@server
```

   If the server is a Windows PC running WSL2, use the panel and relay ports printed by `install.ps1`.
3. Open `http://127.0.0.1:7390/` in your local browser.

To reach x86sim's local Setup page (for installing Darling or signing in to an Apple Account on the engine machine), also forward port `7380`:

```bash
ssh -L 7380:127.0.0.1:7380 user@server
```

Then open `http://127.0.0.1:7380/` in your local browser.

### Option 3: Reverse proxy with TLS

Use this for teams, remote AI agents, and GitHub Actions OIDC sign-in.

1. Point two HTTPS hostnames at your reverse proxy (for example `https://deck.example.com` for the panel and `https://screen.deck.example.com` for the live-screen relay).
2. Configure your reverse proxy:
   - Forward the panel hostname to `127.0.0.1:7390`.
   - Forward the device relay hostname to `127.0.0.1:7391`, including WebSocket upgrades and the live-screen viewer path (`panel.device_viewer_path`, default `/graftdeck`).
   - If you use `graftdeck adb` through the proxy, forward HTTP/1.1 `Upgrade` headers (`Upgrade: graftdeck-adb`) on the panel route. Caddy's `reverse_proxy` passes upgrades automatically. In nginx, add:

```nginx
proxy_http_version 1.1;
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection "upgrade";
```

3. Open **Settings** in the panel and set `panel.public_url` and `panel.device_public_url` to those HTTPS addresses.
4. If you route the Android live-screen viewer separately (by default served under `/android-live/` on the panel), set `backend.android.live_screen_url` as well.
5. Restart Graftdeck from the panel or with `systemctl --user restart graftdeck`.

## Security notes for servers

- Do not expose x86sim's raw port (`7380`) to browsers on the same hostname as the panel, because browsers send cookies to every port on the same host. Keep `backend.x86sim.serve.url` on loopback or a private authenticated link.
- Source builds run under the engine host's OS account. For teams that do not trust each other, read [Security](../INSTALL.md#security) and [Shared device memory (KSM)](../INSTALL.md#shared-device-memory-ksm).

## Ask your agent

With an installation admin token connected to Graftdeck, paste this prompt to review or update the server's panel addresses:

```text
Use the Graftdeck admin tools to read the current `panel.listen`, `panel.device_listen`, `panel.public_url`, and `panel.device_public_url` settings and tell me what they are. Then prepare the change to set `panel.public_url` to "<PANEL_URL>" and `panel.device_public_url` to "<DEVICE_URL>" (and update the listen addresses only if I ask). Show me the exact change and wait for my confirmation before saving and restarting Graftdeck. Never print tokens or passwords, and ask me before accepting any licence on my behalf.
```
