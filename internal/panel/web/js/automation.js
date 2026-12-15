"use strict";
// Automation: connect Appium / W3C WebDriver suites to Graftdeck, watch or end running WebDriver sessions,
// inspect recent test runs, and review capabilities, commands, device tools and examples.

const AUTO_POLL_MS = 5000;
const AUTO_RUNS_LIMIT = 30;
const AUTO_REPO_BLOB = "https://github.com/graftdeck/graftdeck/blob/main/";

const AUTO_CLIENTS = [
  {id: "python", label: "Python", tabId: "autoTabPython"},
  {id: "java", label: "Java", tabId: "autoTabJava"},
  {id: "wdio", label: "WebdriverIO", tabId: "autoTabWdio"},
  {id: "robot", label: "Robot Framework", tabId: "autoTabRobot"},
  {id: "inspector", label: "Appium Inspector", tabId: "autoTabInspector"},
  {id: "curl", label: "curl", tabId: "autoTabCurl"},
];

const AUTO_ENGINE_LABELS = {
  x86sim: "x86sim",
  emulator: "Android Emulator",
  cuttlefish: "Cuttlefish",
  physical: "Physical phone",
};

const AUTO_KIND_LABELS = {
  xctest: "XCTest",
  instrumentation: "Instrumentation",
  maestro: "Maestro",
};

const AUTO_RUN_STATUS = {
  passed: ["passed", "ok"],
  failed: ["failed", "bad"],
  error: ["error", "bad"],
  running: ["running", "info"],
};

const AUTO_DEVICE_TOOLS = [
  {
    name: "Inspect",
    where: "Device page › Inspect tab",
    text: "Inspect the live UI tree, copy verified Appium, XCUITest, Espresso, UiAutomator or Maestro locators, and export recorded actions as a test.",
  },
  {
    name: "Biometrics",
    where: "Device page › Biometrics menu",
    text: "Enroll and trigger Face ID, Touch ID or Optic ID on iOS (x86sim) and fingerprint prompts on Google's Android Emulator.",
  },
  {
    name: "NFC",
    where: "Android device page › NFC button",
    text: "Present virtual NDEF tags and send card-emulation APDUs without hardware (Cuttlefish for tag I/O and APDUs; Emulator for tag intents).",
  },
];

// ---------- formatting & origin helpers ----------

function autoOrigin(info) {
  if (typeof location !== "undefined" && location && location.origin && location.origin !== "null") {
    return String(location.origin).replace(/\/+$/, "");
  }
  const fallback = S.me?.panel_url || info?.urls?.appium_2_plus || String(info?.urls?.appium_1 || "").replace(/\/wd\/hub\/?$/, "");
  return (fallback ? String(fallback) : "http://127.0.0.1:7390").replace(/\/+$/, "");
}

function autoParseOrigin(origin) {
  const clean = String(origin || "http://127.0.0.1:7390").replace(/\/+$/, "");
  try {
    const u = new URL(clean);
    const protocol = u.protocol.replace(":", "");
    const ssl = u.protocol === "https:";
    const port = u.port ? Number(u.port) : (ssl ? 443 : 80);
    return {origin: clean, protocol, hostname: u.hostname, port, host: u.host, ssl, wdUrl: `${clean}/wd/hub`};
  } catch (e) {
    return {origin: clean, protocol: "http", hostname: "127.0.0.1", port: 7390, host: "127.0.0.1:7390", ssl: false, wdUrl: `${clean}/wd/hub`};
  }
}

function autoPlatformLabel(p) {
  return String(p || "").toLowerCase() === "android" ? "Android" : "iOS";
}

function autoEngineLabel(engine) {
  const e = String(engine || "").toLowerCase();
  return AUTO_ENGINE_LABELS[e] || (engine ? String(engine) : "");
}

function autoPlatformDisabledReason(platform, platInfo) {
  if (platInfo && (platInfo.reason || platInfo.note || platInfo.error)) {
    return String(platInfo.reason || platInfo.note || platInfo.error);
  }
  return platform === "android"
    ? "No Android engine is enabled on this Graftdeck."
    : "No iOS engine is enabled on this Graftdeck.";
}

function autoAppMatchesPlatform(app, platform) {
  if (!app || app.error) return false;
  const p = String(app.platform || "").toLowerCase();
  if (platform === "android") return p === "android" || (!p && app.kind === "project");
  return p === "ios" || p === "simulator" || (!p && app.kind === "project");
}

function autoSessionMatchesPlatform(sess, platform) {
  if (!sess || sess.state !== "ready" || sess.can_drive === false) return false;
  const isAndroid = String(sess.backend || sess.platform || "").toLowerCase() === "android";
  return platform === "android" ? isAndroid : !isAndroid;
}

function autoDefaultBundleForProject(project) {
  return /^HelloAgent(\/|$)/i.test(String(project || "").trim()) ? "dev.graftdeck.helloagent" : "";
}

function autoFormatIdle(ts, nowMs = Date.now()) {
  if (!ts || String(ts).startsWith("0001")) return {text: "—", title: ""};
  const exp = Date.parse(ts);
  if (!Number.isFinite(exp)) return {text: "—", title: ""};
  const leftMs = exp - nowMs;
  let text;
  if (leftMs <= 0) text = "expiring";
  else if (leftMs < 60000) text = `in ${Math.max(1, Math.ceil(leftMs / 1000))} s`;
  else if (leftMs < 3600000) text = `in ${Math.max(1, Math.round(leftMs / 60000))} min`;
  else text = `in ${Math.max(1, Math.round(leftMs / 3600000))} h`;
  return {text, title: dt(ts)};
}

function autoShellSingleQuote(s) {
  return `'${String(s ?? "").replace(/'/g, "'\\''")}'`;
}

function autoRunChip(status) {
  const key = String(status || "").toLowerCase();
  const [label, cls] = AUTO_RUN_STATUS[key] || [status || "unknown", ""];
  return `<span class="chip ${cls}"><span class="dot"></span>${esc(label)}</span>`;
}

function autoSafeRepoUrl(repoPath) {
  const clean = String(repoPath || "").trim();
  if (!/^[A-Za-z0-9_.-]+(?:\/[A-Za-z0-9_.-]+)*$/.test(clean)) return "";
  if (clean.split("/").some(seg => seg === "." || seg === "..")) return "";
  return AUTO_REPO_BLOB + clean.split("/").map(encodeURIComponent).join("/");
}

// ---------- capability & snippet builders ----------

function autoBuildCapabilities({platform = "ios", source = "app", appId = "", project = "", sessionId = "", bundleId = "", appActivity = ""} = {}) {
  const isAndroid = platform === "android";
  const caps = {
    platformName: isAndroid ? "Android" : "iOS",
    "appium:automationName": isAndroid ? "UiAutomator2" : "XCUITest",
  };
  if (source === "project") {
    caps["graftdeck:project"] = String(project || "").trim() || (isAndroid ? "HelloAgent/android" : "HelloAgent/ios");
  } else if (source === "session") {
    caps["graftdeck:session"] = String(sessionId || "").trim() || "<SESSION_ID>";
  } else {
    caps["appium:app"] = String(appId || "").trim() || "<UPLOAD_ID>";
  }
  const cleanBundle = String(bundleId || "").trim();
  if (cleanBundle) {
    if (isAndroid) {
      caps["appium:appPackage"] = cleanBundle;
      if (appActivity) caps["appium:appActivity"] = appActivity;
    } else {
      caps["appium:bundleId"] = cleanBundle;
    }
  }
  caps["appium:newCommandTimeout"] = 300;
  return caps;
}

function autoBuildSnippet(client, {origin, platform = "ios", source = "app", appId = "", project = "", sessionId = "", bundleId = "", appActivity = ""} = {}) {
  const u = autoParseOrigin(origin);
  const isAndroid = platform === "android";
  const caps = autoBuildCapabilities({platform, source, appId, project, sessionId, bundleId, appActivity});
  const q = v => JSON.stringify(String(v));

  if (client === "java") {
    const driverCls = isAndroid ? "AndroidDriver" : "IOSDriver";
    const optsCls = isAndroid ? "UiAutomator2Options" : "XCUITestOptions";
    const pkg = isAndroid ? "android" : "ios";
    const lines = [
      "import io.appium.java_client.AppiumClientConfig;",
      `import io.appium.java_client.${pkg}.${driverCls};`,
      `import io.appium.java_client.${pkg}.options.${optsCls};`,
      "import java.net.URI;",
      "import java.time.Duration;",
      "",
      `String url = ${q(u.wdUrl)};`,
      'String token = System.getenv("GRAFTDECK_TOKEN");',
      "",
      `${optsCls} options = new ${optsCls}()`,
      `    .setPlatformName(${q(caps.platformName)})`,
      `    .setAutomationName(${q(caps["appium:automationName"])})`,
    ];
    if (caps["appium:app"]) lines.push(`    .setApp(${q(caps["appium:app"])})`);
    if (caps["appium:bundleId"]) lines.push(`    .setBundleId(${q(caps["appium:bundleId"])})`);
    if (caps["appium:appPackage"]) lines.push(`    .setAppPackage(${q(caps["appium:appPackage"])})`);
    if (caps["appium:appActivity"]) lines.push(`    .setAppActivity(${q(caps["appium:appActivity"])})`);
    lines.push("    .setNewCommandTimeout(Duration.ofSeconds(300));");
    if (caps["graftdeck:project"]) lines.push(`options.setCapability("graftdeck:project", ${q(caps["graftdeck:project"])});`);
    if (caps["graftdeck:session"]) lines.push(`options.setCapability("graftdeck:session", ${q(caps["graftdeck:session"])});`);
    lines.push(
      "",
      "AppiumClientConfig clientConfig = AppiumClientConfig.defaultConfig()",
      "    .baseUri(URI.create(url))",
      "    .readTimeout(Duration.ofMinutes(5))",
      "    .withFilter(next -> request -> {",
      '        request.setHeader("Authorization", "Bearer " + token);',
      "        return next.execute(request);",
      "    });",
      "",
      `${driverCls} driver = new ${driverCls}(clientConfig, options);`,
      "try {",
      '    System.out.println("Watch live: " + driver.getCapabilities().getCapability("graftdeck:sessionUrl"));',
      "} finally {",
      "    driver.quit();",
      "}",
    );
    return {
      code: lines.join("\n"),
      note: "Uses io.appium:java-client and reads GRAFTDECK_TOKEN from the environment.",
      meta: null,
    };
  }

  if (client === "wdio") {
    const capLines = Object.entries(caps).map(([k, v]) => {
      const key = /^[A-Za-z_$][A-Za-z0-9_$]*$/.test(k) ? k : JSON.stringify(k);
      return `      ${key}: ${JSON.stringify(v)},`;
    });
    const code = [
      "// wdio.conf.js",
      "export const config = {",
      `  protocol: ${q(u.protocol)},`,
      `  hostname: ${q(u.hostname)},`,
      `  port: ${u.port},`,
      '  path: "/wd/hub",',
      "  headers: { Authorization: `Bearer ${process.env.GRAFTDECK_TOKEN}` },",
      '  specs: ["./test/**/*.spec.js"],',
      "  maxInstances: 1,",
      "  connectionRetryTimeout: 300000,",
      "  capabilities: [",
      "    {",
      ...capLines,
      "    },",
      "  ],",
      '  framework: "mocha",',
      '  reporters: ["spec"],',
      '  mochaOpts: { ui: "bdd", timeout: 300000 },',
      "};",
    ].join("\n");
    return {
      code,
      note: "WebdriverIO 9 config. Keep the token in headers: WebdriverIO's user/key only reach session creation.",
      meta: null,
    };
  }

  if (client === "robot") {
    const capLines = Object.entries(caps).map(([k, v]) => `    ...    ${k}=${String(v).replace(/\r?\n/g, " ")}`);
    const code = [
      "*** Settings ***",
      "Library    AppiumLibrary",
      "",
      "*** Variables ***",
      `\${PANEL_HOST}    ${u.host}`,
      "",
      "*** Test Cases ***",
      "Run App Check",
      "    Open Application",
      `    ...    ${u.protocol}://graftdeck:%{GRAFTDECK_TOKEN}@\${PANEL_HOST}/wd/hub`,
      ...capLines,
      "    [Teardown]    Close Application",
    ].join("\n");
    return {
      code,
      note: "Robot Framework AppiumLibrary reads %{GRAFTDECK_TOKEN} from your environment.",
      meta: null,
    };
  }

  if (client === "inspector") {
    return {
      code: JSON.stringify(caps, null, 2),
      note: "Paste the JSON into Appium Inspector's Desired Capabilities box and replace <GRAFTDECK_TOKEN> in the header. For quick checks without installing Appium Inspector, use any live device's Inspect tab.",
      meta: [
        ["Remote Host", u.hostname],
        ["Remote Port", String(u.port)],
        ["Remote Path", "/wd/hub (or /)"],
        ["SSL", u.ssl ? "On (HTTPS)" : "Off (HTTP)"],
        ["Custom Header", "Authorization: Bearer <GRAFTDECK_TOKEN>"],
      ],
    };
  }

  if (client === "curl") {
    const payload = JSON.stringify({capabilities: {alwaysMatch: caps}}, null, 2);
    const code = [
      `curl -sS -X POST ${autoShellSingleQuote(`${u.wdUrl}/session`)} \\`,
      '  -H "Authorization: Bearer $GRAFTDECK_TOKEN" \\',
      '  -H "Content-Type: application/json" \\',
      `  -d ${autoShellSingleQuote(payload)}`,
    ].join("\n");
    return {
      code,
      note: `Opens a WebDriver session using $GRAFTDECK_TOKEN. End it with DELETE ${u.wdUrl}/session/$SESSION_ID when done.`,
      meta: null,
    };
  }

  // Default: Python (Appium-Python-Client 5)
  const optsCls = isAndroid ? "UiAutomator2Options" : "XCUITestOptions";
  const optsMod = isAndroid ? "appium.options.android" : "appium.options.ios";
  const lines = [
    "import os",
    "from appium import webdriver",
    `from ${optsMod} import ${optsCls}`,
    "from appium.webdriver.client_config import AppiumClientConfig",
    "",
    `url = ${q(u.wdUrl)}`,
    'token = os.environ["GRAFTDECK_TOKEN"]',
    "",
    `options = ${optsCls}()`,
    `options.platform_name = ${q(caps.platformName)}`,
    `options.automation_name = ${q(caps["appium:automationName"])}`,
  ];
  if (caps["appium:app"]) lines.push(`options.app = ${q(caps["appium:app"])}`);
  if (caps["graftdeck:project"]) lines.push(`options.set_capability("graftdeck:project", ${q(caps["graftdeck:project"])})`);
  if (caps["graftdeck:session"]) lines.push(`options.set_capability("graftdeck:session", ${q(caps["graftdeck:session"])})`);
  if (caps["appium:bundleId"]) lines.push(`options.bundle_id = ${q(caps["appium:bundleId"])}`);
  if (caps["appium:appPackage"]) lines.push(`options.app_package = ${q(caps["appium:appPackage"])}`);
  if (caps["appium:appActivity"]) lines.push(`options.app_activity = ${q(caps["appium:appActivity"])}`);
  lines.push(
    "options.new_command_timeout = 300",
    "",
    "client_config = AppiumClientConfig(",
    "    remote_server_addr=url,",
    '    username="graftdeck",',
    "    password=token,",
    "    timeout=300,",
    ")",
    "",
    "driver = webdriver.Remote(command_executor=url, options=options, client_config=client_config)",
    "try:",
    '    print("Watch live:", driver.capabilities.get("graftdeck:sessionUrl"))',
    "finally:",
    "    driver.quit()",
  );
  return {
    code: lines.join("\n"),
    note: "Uses Appium-Python-Client 5 and reads GRAFTDECK_TOKEN from your environment. Appium 2+ clients can also connect to " + u.origin + ".",
    meta: null,
  };
}

// ---------- section HTML renderers ----------

function autoRenderCapabilitiesHTML(info) {
  const servers = info?.servers || {};
  const caps = Array.isArray(info?.capabilities) ? info.capabilities : [];
  const cmds = info?.commands || {};
  const iosCmds = Array.isArray(cmds.ios) ? cmds.ios : [];
  const androidCmds = Array.isArray(cmds.android) ? cmds.android : [];
  const translated = Array.isArray(cmds.translated) ? cmds.translated : [];
  const unsupported = cmds.unsupported && typeof cmds.unsupported === "object" ? Object.entries(cmds.unsupported).sort((a, b) => a[0].localeCompare(b[0])) : [];
  const bioEntries = cmds.biometric && typeof cmds.biometric === "object" ? Object.entries(cmds.biometric).sort((a, b) => a[0].localeCompare(b[0])) : [];
  const routes = Array.isArray(cmds.routes) ? cmds.routes : [];

  const serverRow = (label, srv) => {
    if (!srv || (!srv.server && !srv.version)) return "";
    return `<div class="row" style="--cols:110px minmax(0,1fr) auto"><div class="main"><b>${esc(label)}</b></div>
      <div class="c">${esc(srv.server || "")}<span class="only-s">${srv.version ? " · " + esc(srv.version) : ""}</span></div>
      <div class="act">${srv.version ? tag(srv.version, "plain") : ""}</div></div>`;
  };
  const serversHTML = (servers.ios || servers.android)
    ? `<div class="list" id="autoServers" style="margin-bottom:14px">${serverRow("iOS", servers.ios)}${serverRow("Android", servers.android)}</div>`
    : "";

  const capsHTML = caps.length
    ? `<div class="card" id="autoCapabilities" style="margin-bottom:14px">
        <div class="chead"><h3>Session capabilities</h3><span class="sub">Passed when opening a WebDriver session</span></div>
        <div class="list">
          <div class="row head" style="--cols:minmax(180px,1fr) 90px minmax(0,2fr)"><div>Capability</div><div>Required</div><div>What it does</div></div>
          ${caps.map(c => {
            const notes = c.notes || c.meaning || "";
            return `<div class="row" style="--cols:minmax(180px,1fr) 90px minmax(0,2fr)">
              <div class="main"><div class="t"><code class="trunc">${esc(c.name)}</code><span class="s only-s">${c.required ? "Required · " : ""}${esc(notes)}</span></div></div>
              <div class="c">${c.required ? tag("Required", "info") : '<span class="faint">Optional</span>'}</div>
              <div class="c">${esc(notes)}</div>
            </div>`;
          }).join("")}
        </div>
      </div>`
    : "";

  const cmdBlock = (title, list, bioPrefix) => {
    const bio = bioEntries.filter(([k]) => k.toLowerCase().startsWith(bioPrefix));
    return `<div class="card">
      <div class="chead"><h3>${esc(title)}</h3><span class="sub">${list.length} Appium command${list.length === 1 ? "" : "s"}</span></div>
      <div class="cbody">
        ${list.length ? `<div class="auto-cmd-tags">${list.map(n => `<code>${esc(n)}</code>`).join("")}</div>` : '<p class="muted small">None listed.</p>'}
        ${bio.length ? `<h4 class="auto-subhead">Biometrics</h4><ul class="auto-plain-list">${bio.map(([k, v]) => `<li><code>${esc(k)}</code> — ${esc(v)}</li>`).join("")}</ul>` : ""}
      </div>
    </div>`;
  };

  const translatedCard = `<div class="card">
    <div class="chead"><h3>Translated by the gateway</h3></div>
    <div class="cbody">
      ${cmds.pass_through ? `<p class="muted small" style="margin-bottom:10px">${esc(cmds.pass_through)}</p>` : ""}
      ${translated.length ? `<ul class="auto-plain-list">${translated.map(t => `<li>${esc(t)}</li>`).join("")}</ul>` : '<p class="muted small">No translations listed.</p>'}
      ${cmds.contexts ? `<p class="muted small" style="margin-top:10px"><b>Contexts:</b> ${esc(cmds.contexts)}</p>` : ""}
    </div>
  </div>`;

  const refusedCard = `<div class="card">
    <div class="chead"><h3>Refused commands</h3><span class="sub">Answered as W3C unsupported operation</span></div>
    <div class="cbody">
      ${unsupported.length
        ? `<ul class="auto-plain-list">${unsupported.map(([k, v]) => `<li><code>${esc(k)}</code> — ${esc(v)}</li>`).join("")}</ul>`
        : '<p class="muted small">None listed.</p>'}
    </div>
  </div>`;

  const routesHTML = routes.length
    ? `<details class="auto-routes" id="autoRoutes"><summary>Gateway HTTP routes (${routes.length})</summary>
        <div class="list">
          ${routes.map(r => `<div class="row" style="--cols:70px minmax(0,1.5fr) minmax(0,1fr);min-height:38px;padding:6px 14px">
            <div class="main"><code>${esc(r.method)}</code></div>
            <div class="c"><code>${esc(r.path)}</code></div>
            <div class="c"><code>${esc(r.command)}</code></div>
          </div>`).join("")}
        </div>
      </details>`
    : "";

  const toolsHTML = `<div class="grid g3 auto-tools" id="autoDeviceTools">${AUTO_DEVICE_TOOLS.map(t =>
    `<div class="card auto-tool-card"><h3>${esc(t.name)}</h3><div class="auto-tool-where">${esc(t.where)}</div><p class="muted small">${esc(t.text)}</p></div>`).join("")}</div>`;

  const guideFoot = `<div class="auto-guide-foot small muted">
    <a href="#/docs/automation" id="autoGuideLink">Read the full automation guide</a>
    <a href="#/devices">Open Devices</a>
    <a href="#/agents">Manage tokens on Agents</a>
  </div>`;

  return `${serversHTML}${capsHTML}
    <div class="auto-cap-grid" id="autoCommands">
      ${cmdBlock("Served on iOS", iosCmds, "ios:")}
      ${cmdBlock("Served on Android", androidCmds, "android:")}
      ${translatedCard}
      ${refusedCard}
    </div>
    ${routesHTML}
    <h3 class="auto-subhead" style="margin-top:18px">Per-device automation tools</h3>
    ${toolsHTML}
    ${guideFoot}`;
}

function autoRenderExamplesHTML(examples) {
  const rows = Array.isArray(examples) ? examples : [];
  if (!rows.length) {
    return `<div class="list">${empty("No examples listed.", 'See <a href="#/docs/automation">the automation guide</a> for starter scripts.').replace('class="empty"', 'class="empty small"')}</div>`;
  }
  return `<div class="list">${rows.map(ex => {
    const repoUrl = autoSafeRepoUrl(ex.path);
    const pathEl = ex.path
      ? (repoUrl
          ? `<a href="${esc(repoUrl)}" target="_blank" rel="noopener noreferrer"><code>${esc(ex.path)}</code></a>`
          : `<code>${esc(ex.path)}</code>`)
      : "";
    return `<div class="row" style="--cols:minmax(0,1.2fr) minmax(0,2fr)">
      <div class="main"><div class="t"><b>${esc(ex.name || ex.path || "Example")}</b>${pathEl ? `<span class="s">${pathEl}</span>` : ""}${ex.what ? `<span class="s only-s">${esc(ex.what)}</span>` : ""}</div></div>
      <div class="c">${esc(ex.what || "")}</div>
    </div>`;
  }).join("")}</div>`;
}

// ---------- page ----------

page("automation", {title: "Automation", perm: "view", render() {
  const root = $("#page");
  root.innerHTML = `<div class="page" id="autoPage">
    ${phead("Automation", {
      sub: "Run Appium and W3C WebDriver suites against Graftdeck devices",
      actions: `<a class="btn sm" href="#/docs/automation" id="autoGuideTop">${ic("book")}<span class="lbl">Guide</span></a>`,
    })}
    <div id="autoGatewayBanner" class="banner warn" role="status" hidden></div>
    <div id="autoErr" class="banner bad" role="alert" hidden></div>

    <section class="auto-section" id="autoConnectSection" aria-labelledby="autoConnectTitle">
      <div class="shead"><h2 id="autoConnectTitle">Connect a test</h2></div>
      <p class="auto-sub">Pick a platform, app source, and client to get a ready snippet. Snippets read your token from <code>GRAFTDECK_TOKEN</code>.</p>
      <div class="card" id="autoConnectCard">${skel(3)}</div>
    </section>

    <section class="auto-section" id="autoSessionsSection" aria-labelledby="autoSessionsTitle">
      <div class="shead">
        <h2 id="autoSessionsTitle">Running now</h2>
        <span class="faint small" id="autoPollHint">Refreshes every 5 s</span>
        <span class="sp"></span>
        <button class="btn sm" type="button" id="autoSessionsRefresh" aria-label="Refresh running WebDriver sessions">${ic("refresh")}Refresh</button>
      </div>
      <div id="autoSessions">${skel(2)}</div>
    </section>

    <section class="auto-section" id="autoRunsSection" aria-labelledby="autoRunsTitle">
      <div class="shead">
        <h2 id="autoRunsTitle">Recent test runs</h2>
        <span class="sp"></span>
        <button class="btn sm" type="button" id="autoRunsRefresh" aria-label="Refresh recent test runs">${ic("refresh")}Refresh</button>
      </div>
      <div id="autoRuns">${skel(2)}</div>
    </section>

    <section class="auto-section" id="autoCapabilitiesSection" aria-labelledby="autoCapabilitiesTitle">
      <div class="shead"><h2 id="autoCapabilitiesTitle">What works</h2></div>
      <p class="auto-sub">Capabilities and Appium commands supported by this gateway, plus the tools on each device page.</p>
      <div id="autoWhatWorks">${skel(3)}</div>
    </section>

    <section class="auto-section" id="autoExamplesSection" aria-labelledby="autoExamplesTitle">
      <div class="shead"><h2 id="autoExamplesTitle">Examples</h2></div>
      <p class="auto-sub">Working starter projects in the Graftdeck repository.</p>
      <div id="autoExamples">${skel(2)}</div>
    </section>
  </div>`;

  const state = {
    info: null,
    apps: [],
    projects: [],
    liveSessions: [],
    platform: "ios",
    source: "app",
    client: "python",
    appId: "",
    project: "",
    sessionId: "",
    creatingToken: false,
    tokenOnce: null,
    tokenError: "",
    ending: new Set(),
    sessionsData: null,
  };

  let disposed = false;
  let pollTimer = null;
  let pollAuthBlocked = false;
  let sessionsSeq = 0;
  let runsSeq = 0;

  const alive = () => !disposed && root.isConnected !== false;
  const isDocHidden = () => Boolean(typeof document !== "undefined" && (document.hidden || document.visibilityState === "hidden"));

  const stopPoll = () => {
    if (pollTimer !== null) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  };

  const schedulePoll = () => {
    stopPoll();
    if (!alive() || pollAuthBlocked || isDocHidden()) return;
    pollTimer = setTimeout(async () => {
      pollTimer = null;
      if (!alive() || pollAuthBlocked || isDocHidden()) return;
      await loadSessions({silent: true});
      schedulePoll();
    }, AUTO_POLL_MS);
  };

  const onVisibility = () => {
    if (!alive() || pollAuthBlocked) return;
    if (isDocHidden()) {
      stopPoll();
    } else {
      loadSessions({silent: true}).finally(schedulePoll);
    }
  };

  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("visibilitychange", onVisibility);
  }
  onLeave(() => {
    disposed = true;
    stopPoll();
    state.tokenOnce = null;
    const tokEl = $("#autoTokenOnce", root);
    if (tokEl) tokEl.innerHTML = "";
    if (typeof document !== "undefined" && typeof document.removeEventListener === "function") {
      document.removeEventListener("visibilitychange", onVisibility);
    }
  });

  // ---------- Connect a test ----------

  function matchingApps() {
    return state.apps.filter(a => autoAppMatchesPlatform(a, state.platform));
  }

  function matchingLiveSessions() {
    return state.liveSessions.filter(s => autoSessionMatchesPlatform(s, state.platform));
  }

  function syncSelectionsForPlatform() {
    const apps = matchingApps();
    if (apps.length) {
      if (!apps.some(a => a.id === state.appId)) state.appId = apps[0].id;
    } else {
      if (state.apps.some(a => a.id === state.appId)) state.appId = "";
    }

    const otherPlat = state.platform === "android" ? "ios" : "android";
    const otherRe = new RegExp(`/${otherPlat}$`, "i");
    const swapped = state.project && otherRe.test(state.project)
      ? state.project.replace(otherRe, `/${state.platform}`)
      : "";
    if (state.projects.length) {
      if (swapped && state.projects.includes(swapped)) {
        state.project = swapped;
      } else if (!state.projects.includes(state.project)) {
        const platMatch = state.projects.find(p => p.toLowerCase().includes(state.platform));
        state.project = platMatch || state.projects[0];
      }
    } else if (!state.project || swapped) {
      state.project = swapped || (state.platform === "android" ? "HelloAgent/android" : "HelloAgent/ios");
    }

    const live = matchingLiveSessions();
    if (live.length) {
      if (!live.some(s => s.id === state.sessionId)) state.sessionId = live[0].id;
    } else {
      if (state.liveSessions.some(s => s.id === state.sessionId)) state.sessionId = "";
    }
  }

  function currentBundleInfo() {
    let bundleId = "";
    if (state.source === "app") {
      const app = matchingApps().find(a => a.id === state.appId);
      bundleId = app?.bundle_id || "";
    } else if (state.source === "project") {
      bundleId = autoDefaultBundleForProject(state.project || (state.platform === "android" ? "HelloAgent/android" : "HelloAgent/ios"));
    } else if (state.source === "session") {
      const sess = matchingLiveSessions().find(s => s.id === state.sessionId);
      bundleId = sess?.stats?.app || "";
    }
    const appActivity = state.platform === "android" && bundleId === "dev.graftdeck.helloagent" ? ".MainActivity" : "";
    return {bundleId, appActivity};
  }

  function renderSnippetOnly() {
    const panel = $("#autoSnippetPanel", root);
    if (!panel) return;
    const origin = autoOrigin(state.info);
    const {bundleId, appActivity} = currentBundleInfo();
    const snippet = autoBuildSnippet(state.client, {
      origin,
      platform: state.platform,
      source: state.source,
      appId: state.appId,
      project: state.project,
      sessionId: state.sessionId,
      bundleId,
      appActivity,
    });
    const metaHTML = snippet.meta
      ? `<div class="auto-inspector-meta"><dl class="kv">${snippet.meta.map(([k, v]) => `<dt>${esc(k)}</dt><dd><code>${esc(v)}</code></dd>`).join("")}</dl></div>`
      : "";
    panel.innerHTML = `${metaHTML}
      <div class="auto-code">
        <pre id="autoSnippetCode"><code>${esc(snippet.code)}</code></pre>
        <button class="btn sm auto-copy-btn" type="button" id="autoCopySnippet" data-copy="${esc(snippet.code)}" title="Copy" aria-label="Copy snippet">${ic("copy")}</button>
      </div>
      <p class="muted small auto-snippet-note">${esc(snippet.note)}</p>`;
  }

  function renderTokenArea() {
    const wrap = $("#autoTokenBox", root);
    if (!wrap) return;
    const canAgent = can("tokens");
    const canUse = can("use");
    const canCreate = canAgent || canUse;
    const kindHint = canAgent
      ? 'Creates an agent token (developer role, 30 days, label "tests").'
      : 'Creates a personal token (30 days, label "tests").';
    const tokenOnceHTML = state.tokenOnce
      ? `<div class="auto-token-once" id="autoTokenOnce" role="status" aria-live="polite">
          <div class="auto-token-once-head">
            <b>Token created — shown once</b>
            <span class="chip ok">30 days · tests</span>
            <button class="btn sm ghost" type="button" id="autoTokenDismiss">Hide</button>
          </div>
          <p class="muted small">Copy this token now. Once hidden or after leaving this page, it cannot be shown again. Revoke it anytime under <a href="#/agents">Agents</a>.</p>
          ${copyable(state.tokenOnce)}
          ${copyable(`export GRAFTDECK_TOKEN=${autoShellSingleQuote(state.tokenOnce)}`)}
        </div>`
      : "";
    const errHTML = state.tokenError
      ? `<div class="banner bad" id="autoTokenErr" role="alert">${ic("warn")}<span>${esc(state.tokenError)}</span></div>`
      : "";

    wrap.innerHTML = `<div class="auto-token-head">
        <div class="auto-token-info">
          <b>Authentication token</b>
          <div class="muted small">${canCreate ? esc(kindHint) : "Running tests requires a developer or admin token."}</div>
        </div>
        ${canCreate ? `<button class="btn primary sm" type="button" id="autoCreateToken"${state.creatingToken ? " disabled" : ""}>${state.creatingToken ? '<span class="spin"></span>' : ic("key")}Create a token for tests</button>` : ""}
      </div>
      ${errHTML}
      ${tokenOnceHTML}`;

    const createBtn = $("#autoCreateToken", wrap);
    if (createBtn) {
      createBtn.onclick = async () => {
        if (state.creatingToken) return;
        state.creatingToken = true;
        state.tokenError = "";
        renderTokenArea();
        const body = can("tokens")
          ? {kind: "agent", label: "tests", role: "developer", ttl_days: 30}
          : {kind: "personal", label: "tests", role: "", ttl_days: 30};
        try {
          const r = await api("/api/tokens", {method: "POST", body});
          if (!alive()) return;
          state.tokenOnce = r && r.token ? String(r.token) : "";
          if (!state.tokenOnce) state.tokenError = "Server did not return a token.";
        } catch (e) {
          if (!alive()) return;
          state.tokenError = e.message || String(e);
        } finally {
          state.creatingToken = false;
          if (alive()) renderTokenArea();
        }
      };
    }
    const dismissBtn = $("#autoTokenDismiss", wrap);
    if (dismissBtn) {
      dismissBtn.onclick = () => {
        state.tokenOnce = null;
        renderTokenArea();
      };
    }
  }

  function renderSourceControl() {
    const wrap = $("#autoSourceInputWrap", root);
    if (!wrap) return;
    const platLabel = autoPlatformLabel(state.platform);
    if (state.source === "app") {
      const apps = matchingApps();
      if (apps.length) {
        wrap.innerHTML = `<label class="field"><span>Uploaded ${esc(platLabel)} app (<code>appium:app</code>)</span>
          <select class="input" id="autoAppSelect" aria-label="Uploaded app">${apps.map(a =>
            `<option value="${esc(a.id)}"${a.id === state.appId ? " selected" : ""}>${esc(a.title || a.name)}${a.bundle_id ? " (" + esc(a.bundle_id) + ")" : ""}</option>`).join("")}</select>
        </label>`;
        const sel = $("#autoAppSelect", wrap);
        if (sel) sel.onchange = () => { state.appId = sel.value; renderSnippetOnly(); };
      } else {
        const uploadLink = can("use") ? ' <a href="#/apps">Upload one on Apps</a>.' : "";
        wrap.innerHTML = `<label class="field"><span>Upload ID (<code>appium:app</code>)</span>
          <input class="input" id="autoAppInput" type="text" value="${esc(state.appId)}" placeholder="Paste an upload ID from Apps" aria-label="Upload ID">
          <div class="hint">No uploaded ${esc(platLabel)} app found.${uploadLink}</div>
        </label>`;
        const inp = $("#autoAppInput", wrap);
        if (inp) {
          inp.oninput = () => { state.appId = inp.value; renderSnippetOnly(); };
          inp.onchange = () => { state.appId = inp.value; renderSnippetOnly(); };
        }
      }
    } else if (state.source === "project") {
      if (state.projects.length) {
        wrap.innerHTML = `<label class="field"><span>Project folder (<code>graftdeck:project</code>)</span>
          <select class="input" id="autoProjectSelect" aria-label="Server project">${state.projects.map(p =>
            `<option value="${esc(p)}"${p === state.project ? " selected" : ""}>${esc(p)}</option>`).join("")}</select>
        </label>`;
        const sel = $("#autoProjectSelect", wrap);
        if (sel) sel.onchange = () => { state.project = sel.value; renderSnippetOnly(); };
      } else {
        const placeholder = state.platform === "android" ? "HelloAgent/android" : "HelloAgent/ios";
        wrap.innerHTML = `<label class="field"><span>Project folder (<code>graftdeck:project</code>)</span>
          <input class="input" id="autoProjectInput" type="text" value="${esc(state.project)}" placeholder="${esc(placeholder)}" aria-label="Server project folder">
          <div class="hint">A folder inside the server's configured projects directory.</div>
        </label>`;
        const inp = $("#autoProjectInput", wrap);
        if (inp) {
          inp.oninput = () => { state.project = inp.value; renderSnippetOnly(); };
          inp.onchange = () => { state.project = inp.value; renderSnippetOnly(); };
        }
      }
    } else {
      const live = matchingLiveSessions();
      if (live.length) {
        wrap.innerHTML = `<label class="field"><span>Running ${esc(platLabel)} session (<code>graftdeck:session</code>)</span>
          <select class="input" id="autoSessionSelect" aria-label="Running session">${live.map(s =>
            `<option value="${esc(s.id)}"${s.id === state.sessionId ? " selected" : ""}>${esc(s.device || "Device")} · ${esc(s.id)}</option>`).join("")}</select>
          <div class="hint">Attaching drives this open device and leaves it open when your test finishes.</div>
        </label>`;
        const sel = $("#autoSessionSelect", wrap);
        if (sel) sel.onchange = () => { state.sessionId = sel.value; renderSnippetOnly(); };
      } else {
        wrap.innerHTML = `<label class="field"><span>Session ID (<code>graftdeck:session</code>)</span>
          <input class="input" id="autoSessionInput" type="text" value="${esc(state.sessionId)}" placeholder="Paste a running session ID" aria-label="Running session ID">
          <div class="hint">No open ${esc(platLabel)} device you can drive. <a href="#/devices">Open one on Devices</a>.</div>
        </label>`;
        const inp = $("#autoSessionInput", wrap);
        if (inp) {
          inp.oninput = () => { state.sessionId = inp.value; renderSnippetOnly(); };
          inp.onchange = () => { state.sessionId = inp.value; renderSnippetOnly(); };
        }
      }
    }
  }

  function renderConnect() {
    const card = $("#autoConnectCard", root);
    if (!card) return;
    syncSelectionsForPlatform();
    const u = autoParseOrigin(autoOrigin(state.info));
    const platforms = state.info?.platforms || {};
    const iosInfo = platforms.ios || {enabled: true, engine: ""};
    const androidInfo = platforms.android || {enabled: true, engine: ""};
    const iosEnabled = iosInfo.enabled !== false;
    const androidEnabled = androidInfo.enabled !== false;

    const platCard = (id, inputId, label, pInfo, enabled) => {
      const eng = autoEngineLabel(pInfo.engine);
      const why = enabled ? (eng ? `Engine: ${eng}` : "Enabled") : autoPlatformDisabledReason(id, pInfo);
      return `<label class="choice"${enabled ? "" : ' aria-disabled="true"'}>
        <input type="radio" name="autoPlatform" id="${esc(inputId)}" value="${esc(id)}"${state.platform === id ? " checked" : ""}${enabled ? "" : " disabled"}>
        <b>${esc(label)}${enabled ? "" : ' <span class="chip">Disabled</span>'}</b>
        <span class="auto-choice-sub">${esc(why)}</span>
      </label>`;
    };

    const srcCard = (val, inputId, title, desc) => `<label class="choice">
      <input type="radio" name="autoSource" id="${esc(inputId)}" value="${esc(val)}"${state.source === val ? " checked" : ""}>
      <b>${esc(title)}</b>
      <span class="auto-choice-sub">${esc(desc)}</span>
    </label>`;

    const disabledHints = [];
    if (!iosEnabled) disabledHints.push(`iOS: ${autoPlatformDisabledReason("ios", iosInfo)}`);
    if (!androidEnabled) disabledHints.push(`Android: ${autoPlatformDisabledReason("android", androidInfo)}`);
    const platNoteHTML = disabledHints.length
      ? `<p class="muted small" id="autoPlatNote" style="margin-top:4px">${esc(disabledHints.join(" "))}${can("instance") ? ' <a href="#/engines">Check Engines</a>.' : ""}</p>`
      : "";

    card.innerHTML = `<div class="auto-urls">
        <span class="auto-url-item"><span class="muted">Appium 1:</span> <code id="autoUrl1">${esc(u.wdUrl)}</code></span>
        <span class="auto-url-item"><span class="muted">Appium 2+:</span> <code id="autoUrl2">${esc(u.origin)}</code></span>
      </div>
      <div class="cbody">
        <div class="auto-controls">
          <div class="field">
            <span>Platform</span>
            <div class="choices" id="autoPlatformGroup" role="radiogroup" aria-label="Platform">
              ${platCard("ios", "autoPlatIos", "iOS", iosInfo, iosEnabled)}
              ${platCard("android", "autoPlatAndroid", "Android", androidInfo, androidEnabled)}
            </div>
            ${platNoteHTML}
          </div>
          <div class="field">
            <span>App source</span>
            <div class="choices" id="autoSourceGroup" role="radiogroup" aria-label="App source">
              ${srcCard("app", "autoSrcApp", "Uploaded app", "appium:app")}
              ${srcCard("project", "autoSrcProject", "Server project", "graftdeck:project")}
              ${srcCard("session", "autoSrcSession", "Running session", "graftdeck:session")}
            </div>
            <div class="auto-source-input" id="autoSourceInputWrap"></div>
          </div>
        </div>

        <div class="tabs auto-client-tabs" id="autoClientTabs" role="tablist" aria-label="Test client">
          ${AUTO_CLIENTS.map(c => `<button type="button" role="tab" id="${esc(c.tabId)}" data-auto-client="${esc(c.id)}" class="${state.client === c.id ? "on" : ""}" aria-selected="${state.client === c.id ? "true" : "false"}" aria-controls="autoSnippetPanel">${esc(c.label)}</button>`).join("")}
        </div>
        <div id="autoSnippetPanel" role="tabpanel"></div>
        <div class="auto-token-bar" id="autoTokenBox"></div>
      </div>`;

    $$('[name="autoPlatform"]', card).forEach(radio => {
      radio.onchange = () => {
        if (radio.disabled) return;
        state.platform = radio.value;
        syncSelectionsForPlatform();
        renderSourceControl();
        renderSnippetOnly();
      };
    });

    $$('[name="autoSource"]', card).forEach(radio => {
      radio.onchange = () => {
        state.source = radio.value;
        syncSelectionsForPlatform();
        renderSourceControl();
        renderSnippetOnly();
      };
    });

    $$("[data-auto-client]", card).forEach(tab => {
      tab.onclick = () => {
        state.client = tab.dataset.autoClient;
        $$("[data-auto-client]", card).forEach(b => {
          const on = b.dataset.autoClient === state.client;
          b.classList.toggle("on", on);
          b.setAttribute("aria-selected", on ? "true" : "false");
        });
        renderSnippetOnly();
      };
    });

    renderSourceControl();
    renderSnippetOnly();
    renderTokenArea();
  }

  // ---------- Running now ----------

  function renderSessions(data, err) {
    const el = $("#autoSessions", root);
    if (!el) return;
    if (err) {
      el.innerHTML = `<div class="list"><div class="empty small" id="autoSessionsErr" role="alert"><b>Could not load running sessions</b><div>${esc(err)}</div><button class="btn sm" type="button" id="autoSessionsRetry">Retry</button></div></div>`;
      const retry = $("#autoSessionsRetry", el);
      if (retry) retry.onclick = () => loadSessions();
      return;
    }
    const available = data?.available !== false && state.info?.available !== false;
    const rows = Array.isArray(data?.sessions) ? data.sessions : [];
    const wdUrl = autoParseOrigin(autoOrigin(state.info)).wdUrl;
    const pollHint = $("#autoPollHint", root);
    if (pollHint) pollHint.hidden = !available;

    if (!available) {
      el.innerHTML = `<div class="list">${empty("WebDriver gateway is unavailable.", "Start Graftdeck with graftdeck serve to accept Appium and WebDriver sessions.").replace('class="empty"', 'class="empty small"')}</div>`;
      return;
    }
    if (!rows.length) {
      el.innerHTML = `<div class="list">${empty("No WebDriver session is running.", `Point a test at <code>${esc(wdUrl)}</code> to start one.`).replace('class="empty"', 'class="empty small"')}</div>`;
      return;
    }

    const cols = "minmax(0,1.5fr) 90px minmax(0,1fr) 90px 80px minmax(0,1.3fr) 95px auto";
    el.innerHTML = `<div class="list" id="autoSessionsList">
      <div class="row head" style="--cols:${cols}">
        <div>Device</div><div>Platform</div><div>Owner</div><div>Mode</div><div>Commands</div><div>Last command</div><div>Idle end</div><div></div>
      </div>
      ${rows.map(s => {
        const sid = String(s.session || "");
        const plat = autoPlatformLabel(s.platform);
        const idle = autoFormatIdle(s.idle_ends || s.idle_until);
        const lastCmd = s.last_command || "—";
        const mode = s.attached ? "Attached" : "Dedicated";
        const modeChip = s.attached
          ? '<span class="chip info" title="Ending leaves the Graftdeck session open">Attached</span>'
          : '<span class="chip plain">Dedicated</span>';
        const ending = state.ending.has(sid);
        const summary = [plat, s.owner || "", mode, `${s.commands ?? 0} cmds`, s.last_command || "", idle.text !== "—" ? `idle ${idle.text}` : ""].filter(Boolean).join(" · ");
        return `<div class="row" style="--cols:${cols}" data-auto-session="${esc(sid)}">
          <div class="main"><div class="t"><b>${esc(s.device || sid)}</b><span class="s"><span class="mono">${esc(sid)}</span><span class="only-s"> · ${esc(summary)}</span></span></div></div>
          <div class="c">${esc(plat)}</div>
          <div class="c">${esc(s.owner || "—")}</div>
          <div class="c">${modeChip}</div>
          <div class="c">${esc(s.commands ?? 0)}</div>
          <div class="c"><code class="trunc">${esc(lastCmd)}</code></div>
          <div class="c" title="${esc(idle.title)}">${esc(idle.text)}</div>
          <div class="act">
            <a class="btn sm" href="#/devices/${encodeURIComponent(sid)}" data-auto-open="${esc(sid)}">Open</a>
            ${s.can_end ? `<button class="btn sm danger" type="button" data-auto-end="${esc(sid)}" data-auto-device="${esc(s.device || sid)}" data-auto-attached="${s.attached ? "1" : ""}"${ending ? " disabled" : ""}>${ending ? "Ending…" : "End"}</button>` : ""}
          </div>
        </div>`;
      }).join("")}
    </div>`;

    $$("[data-auto-end]", el).forEach(btn => {
      btn.onclick = async () => {
        const sid = btn.dataset.autoEnd;
        const dev = btn.dataset.autoDevice || sid;
        if (!sid || state.ending.has(sid)) return;
        const text = btn.dataset.autoAttached === "1"
          ? `This stops the WebDriver driver for ${esc(dev)}. The attached Graftdeck device session stays open.`
          : `This stops the WebDriver driver for ${esc(dev)} and refuses the client's next command. The Graftdeck device session stays open.`;
        if (!await ask("End WebDriver session?", text, "End session")) return;
        if (!alive()) return;
        state.ending.add(sid);
        btn.disabled = true;
        btn.textContent = "Ending…";
        try {
          await api(`/api/automation/sessions/${encodeURIComponent(sid)}/end`, {method: "POST"});
          state.ending.delete(sid);
          if (!alive()) return;
          toast("WebDriver session ended");
          await loadSessions();
        } catch (e) {
          state.ending.delete(sid);
          if (!alive()) return;
          toast(e.message || String(e), "bad");
          if (e.status === 404) await loadSessions({silent: true});
          else if (state.sessionsData) renderSessions(state.sessionsData, null);
        }
      };
    });
  }

  async function loadSessions({silent = false} = {}) {
    const seq = ++sessionsSeq;
    try {
      const data = await api("/api/automation/sessions");
      if (!alive() || seq !== sessionsSeq) return;
      state.sessionsData = data;
      renderSessions(data, null);
    } catch (e) {
      if (!alive() || seq !== sessionsSeq) return;
      if (e && (e.status === 401 || e.status === 403)) {
        pollAuthBlocked = true;
        stopPoll();
      }
      if (!silent || !state.sessionsData) renderSessions(null, e.message || String(e));
    }
  }

  // ---------- Recent test runs ----------

  function renderRuns(data, err) {
    const el = $("#autoRuns", root);
    if (!el) return;
    if (err) {
      el.innerHTML = `<div class="list"><div class="empty small" id="autoRunsErr" role="alert"><b>Could not load recent test runs</b><div>${esc(err)}</div><button class="btn sm" type="button" id="autoRunsRetry">Retry</button></div></div>`;
      const retry = $("#autoRunsRetry", el);
      if (retry) retry.onclick = () => loadRuns();
      return;
    }
    const rows = Array.isArray(data?.runs) ? data.runs : [];
    if (!rows.length) {
      el.innerHTML = `<div class="list">${empty("No recent test runs.", "Run XCTest, Android instrumentation, or Maestro tests from any device's Tests tab or MCP session_test.").replace('class="empty"', 'class="empty small"')}</div>`;
      return;
    }

    const cols = "minmax(0,1.8fr) 95px minmax(0,1.2fr) 90px 110px auto";
    el.innerHTML = `<div class="list" id="autoRunsList">
      <div class="row head" style="--cols:${cols}">
        <div>Run</div><div>Status</div><div>Counts</div><div>Duration</div><div>Started</div><div></div>
      </div>
      ${rows.map(r => {
        const sid = String(r.session || "");
        const kind = AUTO_KIND_LABELS[String(r.kind || "").toLowerCase()] || (r.kind ? String(r.kind) : "Tests");
        const plat = autoPlatformLabel(r.platform);
        const passed = Number(r.passed || 0);
        const failed = Number(r.failed || 0);
        const skipped = Number(r.skipped || 0);
        const countsParts = [`${passed} passed`, `<span class="${failed > 0 ? "bad-text" : ""}">${failed} failed</span>`];
        if (skipped > 0) countsParts.push(`${skipped} skipped`);
        const countsText = `${passed} passed · ${failed} failed${skipped > 0 ? ` · ${skipped} skipped` : ""}`;
        const durText = r.duration_ms != null ? dur(r.duration_ms) : "—";
        const metaLine = [r.summary || "", `${kind} · ${plat}`].filter(Boolean).join(" · ");
        return `<div class="row" style="--cols:${cols}" data-auto-run="${esc(sid)}">
          <div class="main"><div class="t"><b>${esc(r.device || sid)}</b>
            <span class="s">${esc(metaLine)}<span class="only-s"> · ${esc(r.status || "")} · ${esc(countsText)}${durText !== "—" ? " · " + esc(durText) : ""}</span></span>
          </div></div>
          <div class="c">${autoRunChip(r.status)}</div>
          <div class="c">${countsParts.join(" · ")}</div>
          <div class="c">${esc(durText)}</div>
          <div class="c">${r.started ? when(r.started) : "—"}</div>
          <div class="act"><a class="btn sm" href="#/devices/${encodeURIComponent(sid)}/tests" data-auto-run-tests="${esc(sid)}">Tests</a></div>
        </div>`;
      }).join("")}
    </div>`;
  }

  async function loadRuns() {
    const seq = ++runsSeq;
    try {
      const data = await api(`/api/automation/runs?limit=${AUTO_RUNS_LIMIT}`);
      if (!alive() || seq !== runsSeq) return;
      renderRuns(data, null);
    } catch (e) {
      if (!alive() || seq !== runsSeq) return;
      renderRuns(null, e.message || String(e));
    }
  }

  // ---------- Main automation info & pickers ----------

  function updateGatewayBanner() {
    const banner = $("#autoGatewayBanner", root);
    if (!banner) return;
    if (state.info && state.info.available === false) {
      banner.innerHTML = `${ic("warn")}<div><b>The WebDriver gateway is not running here.</b> Start Graftdeck with <code>graftdeck serve</code> to accept Appium and W3C WebDriver sessions. You can still build snippets below.</div>`;
      banner.hidden = false;
    } else {
      banner.hidden = true;
      banner.innerHTML = "";
    }
  }

  async function loadInfo() {
    const errEl = $("#autoErr", root);
    if (errEl) { errEl.hidden = true; errEl.innerHTML = ""; }
    try {
      const [info, appsRes, optRes, liveRes] = await Promise.all([
        api("/api/automation"),
        can("use") ? api("/api/apps").catch(() => ({apps: []})) : Promise.resolve({apps: []}),
        api("/api/options").catch(() => ({projects: []})),
        api("/api/sessions?live=1").catch(() => []),
      ]);
      if (!alive()) return;
      state.info = info || {};
      state.apps = Array.isArray(appsRes?.apps) ? appsRes.apps.filter(a => !a.error) : [];
      state.projects = Array.isArray(optRes?.projects) ? optRes.projects : [];
      state.liveSessions = Array.isArray(liveRes) ? liveRes : [];

      const iosEnabled = state.info?.platforms?.ios?.enabled !== false;
      const androidEnabled = state.info?.platforms?.android?.enabled !== false;
      if (!iosEnabled && androidEnabled) state.platform = "android";
      else state.platform = "ios";

      updateGatewayBanner();
      renderConnect();
      const whatEl = $("#autoWhatWorks", root);
      if (whatEl) whatEl.innerHTML = autoRenderCapabilitiesHTML(state.info);
      const exEl = $("#autoExamples", root);
      if (exEl) exEl.innerHTML = autoRenderExamplesHTML(state.info.examples);
      if (state.sessionsData) renderSessions(state.sessionsData, null);
    } catch (e) {
      if (!alive()) return;
      if (errEl) {
        errEl.innerHTML = `${ic("warn")}<span>Could not load automation details: ${esc(e.message || String(e))}</span><button class="btn sm" type="button" id="autoRetry">Retry</button>`;
        errEl.hidden = false;
        const retry = $("#autoRetry", errEl);
        if (retry) retry.onclick = () => loadInfo();
      }
      const card = $("#autoConnectCard", root);
      if (card) card.innerHTML = empty("Automation details could not load", esc(e.message || String(e)));
      const whatEl = $("#autoWhatWorks", root);
      if (whatEl) whatEl.innerHTML = `<div class="list">${empty("Capabilities unavailable", esc(e.message || String(e))).replace('class="empty"', 'class="empty small"')}</div>`;
      const exEl = $("#autoExamples", root);
      if (exEl) exEl.innerHTML = `<div class="list">${empty("Examples unavailable", esc(e.message || String(e))).replace('class="empty"', 'class="empty small"')}</div>`;
    }
  }

  const sessRefreshBtn = $("#autoSessionsRefresh", root);
  if (sessRefreshBtn) sessRefreshBtn.onclick = () => loadSessions();
  const runsRefreshBtn = $("#autoRunsRefresh", root);
  if (runsRefreshBtn) runsRefreshBtn.onclick = () => loadRuns();

  return Promise.all([
    loadInfo(),
    loadSessions().finally(() => schedulePoll()),
    loadRuns(),
  ]);
}});
