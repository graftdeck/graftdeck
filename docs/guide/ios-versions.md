# iOS versions and runtimes

This guide explains which Apple OS versions work on `x86sim`, how to add or remove runtimes, and how the ready pool behaves when you have more than one iOS version installed.

## Which iOS versions work

`x86sim` runs only the **27 family** of Apple operating systems:

- iOS 27
- iPadOS 27
- tvOS 27
- watchOS 27
- visionOS 27

**Older versions such as iOS 18 are not supported.** This is a limit of the `x86sim` engine, not a Graftdeck configuration option. On a test machine, the runtime catalogue listed iOS 27.0 through 27.3 only.

Note on Apple platforms: iPhone, iPad, and Apple TV sessions have been tested with real apps on Graftdeck; Apple Watch and Vision Pro builds are covered by automated tests only.

## Where runtimes live

Simulator runtimes are downloaded and unpacked on the **engine machine**:

- **Your own PC (Windows)**: inside the `Graftdeck` WSL2 distro.
- **Your own PC (Linux)**: on that Linux machine.
- **A Linux server**: on the server, not on the computer whose browser shows the panel.

Plan disk space on the engine machine:

- Download size: about 8 GB per runtime.
- Free space needed while unpacking: about 45 GB.
- Disk used after unpacking: about 27 GB per runtime.

Runtimes come from Apple's public catalogue. You do not need an Apple Account to download them.

## Add a runtime from `Platforms > iOS`

During a Windows install, `install.ps1` downloads the newest stable iOS runtime automatically (unless you pass `-IOS BUILD` or `-IOS none`). To add another runtime—or to fetch the first runtime on Linux—use the panel with an installation admin account:

1. Open **Platforms > iOS** in the panel.
2. Review the runtime catalogue. Already installed runtimes are marked.
3. Choose the 27-family runtime build you want and start the download.
4. Wait for the download and unpack job to finish.
5. Open **Engines > x86sim** to follow pre-translation (AOT) if `x86sim` starts translating the new runtime.
6. To free disk space later, return to **Platforms > iOS** to check and delete a runtime you no longer need.

## Ready pool vs cold starts

Graftdeck's iOS ready pool (`backend.x86sim.pool.size`) keeps booted simulators of **one** model and **one** iOS version waiting.

- **Pool version and model**: a new session opens in under a second (`0.64–0.89 s` measured on the WSL2 test PC with x86sim 0.23.0).
- **Any other installed iOS version or model**: Graftdeck starts a cold simulator for that session instead. Cold boots take about 2 to 4 minutes (`110–220 s` measured on the WSL2 test PC).

Each ready or running iPhone uses about 3.5 GB of RAM on the engine machine.

### Pick which version the ready pool keeps

1. By default, `backend.x86sim.pool.os` is empty (uses `x86sim`'s default runtime) and `backend.x86sim.pool.model` is empty (uses `session.default_device`, default `iPhone 17 Pro`).
2. To keep a different installed iOS 27.x version or model in the ready pool, set `backend.x86sim.pool.os` and `backend.x86sim.pool.model` in the configuration (`graftdeck.json` on the engine machine, or ask an agent with an admin token to use `config_set`), then restart Graftdeck. The panel has no control for these two yet.
3. To change how many ready iPhones to keep, adjust the pool size under **Engines** (or `backend.x86sim.pool.size` in the configuration) and restart Graftdeck.


## Ask your agent

With an installation admin token connected to Graftdeck, paste this prompt to see what runtimes are installed and add another iOS 27 build:

```text
Use the Graftdeck admin tools to list the installed and available iOS runtimes on the x86sim engine. Tell me which iOS 27 builds are installed and which are available, then wait for me to pick a build before downloading it. Never print tokens or passwords, and ask me before accepting any licence on my behalf.
```

To open a session on a specific installed iOS version (accepting a cold boot if it differs from the ready pool):

```text
Open an iOS session on Graftdeck using runtime "<IOS_VERSION_OR_BUILD>" and device "iPhone 17 Pro". Wait with `session_wait` until it reports `ready` (call `session_wait` again if it is still `preparing` during a cold boot), then tell me the session ID and state. Never print tokens or passwords, and ask me before accepting any licence on my behalf.
```
