# Graftdeck product plan

Started 11 Dec 2026 from Okan's review: the panel is hard to understand, there are no accounts, adding an Xcode is
unclear, the engines' own panels are reached unevenly, and installing takes work. Goal: a product anyone can install
with one command and use at once, alone or with friends, team members and AI agents, built on widely used standards.

This file is the working plan and its status. Each slice ends with tests, a run on this Mac and a local commit.

## The walkthrough that defines "done"

1. Open the panel for the first time: a setup page asks for the setup code (printed by the installer, also in
   `panel.token`) and creates the owner account and the first organization.
2. Sign in with e-mail and password. Sign out. A wrong password is refused and slowed down.
3. Members: invite a friend with a link (role, expiry). The friend opens the link, creates an account, lands in the
   organization with that role. The owner changes the role, removes the member.
4. Home: two big actions. **Run an app**: pick the app (upload a folder/zip, an .app/.ipa, a git URL, or a path on the
   server), the device and the iOS version, press Run, see the live screen. **Open a simulator**: pick a device, see it.
5. A developer sees and controls their own sessions; a viewer only watches; admins see all of the organization's.
6. Xcode: the page lists the Xcode each engine builds with and the library folder; **Add Xcode** uploads an .xip from
   the browser (resumable), takes a URL or a server path, then **Install on engine** runs as a job with its log.
7. Simulator runtimes: list, download, delete per engine. Device models listed.
8. Engines: each engine's own console opens full page (admin only): x86sim's hub; for xnulinux the hosted macOS
   screen, the service state and its log.
9. Agents: connect with one command per client (Claude Code, Codex, Gemini CLI, any MCP client); a token belongs to
   an organization and a role; standard MCP sign-in (OAuth 2.1) lets a client log in through the browser.
10. Install: one command on Linux (systemd), Windows (WSL2) and macOS; a container image with compose; `graftdeck
    update` with checksum check and rollback; backup and restore.

## Decisions

- **Accounts in Graftdeck itself** (no external service needed): e-mail + password, PBKDF2-HMAC-SHA256 with 600 000
  iterations (OWASP), server-side sessions in an HttpOnly cookie, Origin check on every change, login throttling.
  Optional later: OpenID Connect sign-in (Google, Microsoft, Keycloak, Authentik), trusted proxy headers (NetBird,
  Tailscale, Cloudflare Access, oauth2-proxy), TOTP.
- **Organizations and roles**: an instance has users and organizations; a user can be in several. Roles per
  organization: owner, admin, developer, viewer. Instance admins manage engines, Xcode, runtimes, settings, updates
  and users. Everything else (sessions, projects, tokens, members, audit) belongs to an organization.
- **Deny by default**: every API route declares the permission it needs; a test fails on any route without one.
- **Storage**: one JSON document per kind under the Graftdeck home (0600, atomic writes, file lock), no database
  server; a backup is a copy of the home folder without caches.
- **The setup code** (`panel.token`) creates the first owner only; afterwards it is a local admin key for the CLI on
  the same machine (header only, never a browser login link).
- **Tokens**: personal tokens (act as the user) and agent tokens (an organization's service account with a role).
  Shown once, stored as SHA-256.
- **MCP**: stdio and Streamable HTTP; HTTP accepts tokens and the MCP authorization flow (OAuth 2.1 with PKCE,
  protected-resource and authorization-server metadata, dynamic client registration).
- **Engines' consoles** are admin tools: they give engine-wide control (all devices, pre-translation, GPU, Apple
  Account). Everyday work never needs them; Graftdeck shows what users need natively.
- **Only built things get a button.** No UI for features that are not implemented.
- Standard library only (no new Go modules); no licence file until Okan decides.

## Status

| # | Slice | State (11 Dec 2026, evening) |
|---|---|---|
| 1 | Accounts: setup, login, organizations, members, invites, roles, sessions owned by users, audit log | done (b1f7507) |
| 2 | Home: Run an app / Open a simulator, uploads (zip, .app/.ipa), git URL, live screen | done; on x86sim (11 Dec 19:24–19:32) Run an app from the panel booted, built, installed and launched HelloWorld with its live screen; a viewer got a watch-only link (engine role view) and was refused driving; a developer uploaded the built HelloWorld.app (zip) and it installed without a build (install 82 s, launch 19 s); earlier 3 boots ran out of time while another simulator ran; git source tested on fakes only |
| 3 | Xcode library: add (.xip upload, URL, server path), install on engine as a job; runtimes; device models | done (da6d2fd); real Xcode install and runtime download not run on the lab engine |
| 4 | Engine consoles full page (admin): x86sim hub, xnulinux screen + service + log | done (7dc375c); xnulinux input works since 7ab1843 (the earlier try only looked for the pointer's image, which is not in the screen dump) |
| 5 | Tokens per organization, MCP sign-in (OAuth 2.1), per-client connect commands, real client tests | done (7dc375c); Claude Code and Codex tested with tokens; Gemini not signed in here; browser sign-in tested by tests only |
| 6 | Fast start: warm simulators (x86sim pool) | not started: one running simulator already saturates the lab's 6-vCPU engine VM; failed boots now log the engine load and the reaper releases devices a failed session left |
| 7 | Install and maintenance: release script with SHA256SUMS, one-line installers, container + compose, update and rollback, backup, diagnose, retention | release, update/rollback, backup/restore, retention done (8c38f36); container not built |
| 8 | Standards: versioned API with OpenAPI, problem+json errors, Prometheus metrics, security headers | security headers done (7ab1843: content security policy, nosniff, no framing); the rest not started |
| 9 | Panel rebuilt after [UI.md](UI.md): Simulators, Apps, Agents, Team, Xcode & iOS, Engines, Settings; phone layout; own device viewer; apps library; crash-after-launch check; progress and thumbnails; pre-translation state; macOS mouse and keyboard | done (7ab1843); on the lab engines (11 Dec, 21:38–22:05): Hello World from Apps on a new simulator (device 459 s, install 79 s, launch 24 s), its screen in the own viewer, Rotate and Home pressed, Run again (install skipped, launch 6 s), full screen; macOS driven from the page (Finder opened by a click, text typed). A second device does not boot beside a running one on this 15.9 GB engine VM (a booting device took 8.5 to 10.9 GB): x86sim stops the boot, and Graftdeck now reports that within 90 s |

## Not verifiable on this Mac

Native x86-64 Linux host, Windows/WSL2, published releases and update downloads, a public domain with TLS, macOS
upgrades of an xnulinux host. These are built and tested as far as this Mac allows and listed as untested.
