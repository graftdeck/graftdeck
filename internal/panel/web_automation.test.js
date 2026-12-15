"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");

function decodeEntities(s) {
  return String(s ?? "")
    .replaceAll("&quot;", '"')
    .replaceAll("&#39;", "'")
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&amp;", "&");
}

function parseAttrs(raw) {
  const attrs = {};
  const dataset = {};
  const classes = new Set();
  for (const [, name, val] of raw.matchAll(/\b([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
    const v = val === undefined ? "" : decodeEntities(val);
    attrs[name] = v;
    if (name === "class") {
      for (const c of v.split(/\s+/).filter(Boolean)) classes.add(c);
    } else if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      dataset[key] = v;
    }
  }
  return {attrs, dataset, classes};
}

function matchesSelector(node, sel) {
  const s = sel.trim();
  if (s.startsWith("#")) return node.attrs.id === s.slice(1);
  if (s.startsWith(".")) return node.classList.contains(s.slice(1));
  const attrEq = /^\[([a-zA-Z0-9_-]+)="([^"]*)"\]$/.exec(s);
  if (attrEq) return Object.hasOwn(node.attrs, attrEq[1]) && node.attrs[attrEq[1]] === attrEq[2];
  const attrHas = /^\[([a-zA-Z0-9_-]+)\]$/.exec(s);
  if (attrHas) return Object.hasOwn(node.attrs, attrHas[1]);
  return false;
}

const VOID_TAGS = new Set(["input", "br", "hr", "img", "meta", "link"]);

function fakeEl(tag = "div", parsed = null) {
  const {attrs = {}, dataset = {}, classes = new Set()} = parsed || {};
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    attrs: {...attrs},
    dataset: {...dataset},
    hidden: Object.hasOwn(attrs, "hidden"),
    disabled: Object.hasOwn(attrs, "disabled"),
    checked: Object.hasOwn(attrs, "checked"),
    value: attrs.value || "",
    _text: "",
    _innerHTML: "",
    _children: [],
    _parts: [],
    get textContent() {
      return node._parts.map(p => (typeof p === "string" ? p : p.textContent)).join("");
    },
    set textContent(v) {
      const s = String(v ?? "");
      node._text = s;
      node._children = [];
      node._parts = s ? [s] : [];
      node._innerHTML = "";
    },
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
      toggle(c, force) {
        const on = force === undefined ? !classes.has(c) : Boolean(force);
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
    },
    setAttribute(k, v) {
      node.attrs[k] = String(v);
      if (k === "hidden") node.hidden = true;
      if (k === "disabled") node.disabled = true;
    },
    getAttribute(k) { return Object.hasOwn(node.attrs, k) ? node.attrs[k] : null; },
    removeAttribute(k) {
      delete node.attrs[k];
      if (k === "hidden") node.hidden = false;
      if (k === "disabled") node.disabled = false;
    },
    querySelectorAll(sel) {
      const parts = sel.split(",").map(p => p.trim()).filter(Boolean);
      const out = [];
      const walk = cur => {
        for (const ch of cur._children) {
          if (parts.some(p => matchesSelector(ch, p))) out.push(ch);
          walk(ch);
        }
      };
      walk(node);
      return out;
    },
    querySelector(sel) {
      return node.querySelectorAll(sel)[0] || null;
    },
  };

  Object.defineProperty(node, "innerHTML", {
    get() { return node._innerHTML; },
    set(html) {
      node._innerHTML = String(html ?? "");
      node._text = "";
      node._children = [];
      node._parts = [];
      const stack = [node];
      const starts = [0];
      const tokenRe = /<\/([a-z][a-z0-9]*)\s*>|<([a-z][a-z0-9]*)\b([^>]*)>|([^<]+)/gi;
      for (const m of node._innerHTML.matchAll(tokenRe)) {
        const [, closeTag, openTag, rawAttrs, text] = m;
        if (closeTag) {
          const upper = closeTag.toUpperCase();
          for (let i = stack.length - 1; i > 0; i--) {
            if (stack[i].tagName === upper) {
              stack[i]._innerHTML = node._innerHTML.slice(starts[i], m.index);
              if (stack[i].tagName === "SELECT") {
                const opts = stack[i]._children.filter(c => c.tagName === "OPTION");
                const chosen = opts.find(o => Object.hasOwn(o.attrs, "selected")) || opts[0];
                stack[i].value = chosen ? (Object.hasOwn(chosen.attrs, "value") ? chosen.attrs.value : chosen.textContent) : "";
              }
              stack.length = i;
              starts.length = i;
              break;
            }
          }
        } else if (openTag) {
          const p = parseAttrs(rawAttrs || "");
          const child = fakeEl(openTag, p);
          stack[stack.length - 1]._children.push(child);
          stack[stack.length - 1]._parts.push(child);
          const selfClosing = /\/\s*$/.test(rawAttrs || "") || VOID_TAGS.has(openTag.toLowerCase());
          if (!selfClosing) {
            stack.push(child);
            starts.push(m.index + m[0].length);
          }
        } else if (text) {
          const cur = stack[stack.length - 1];
          const decoded = decodeEntities(text);
          if (cur.tagName === "TEXTAREA") cur.value += decoded;
          cur._text += decoded;
          cur._parts.push(decoded);
        }
      }
    },
  });
  return node;
}

function sampleAutomationInfo(overrides = {}) {
  return {
    available: true,
    urls: {
      appium_1: "https://panel.example.test/wd/hub",
      appium_2_plus: "https://panel.example.test",
    },
    auth: [
      "a personal or agent token with the developer or admin role, as Authorization: Bearer <token>",
    ],
    capabilities: [
      {name: "platformName", required: true, notes: '"iOS" or "Android"'},
      {name: "appium:automationName", required: false, notes: '"XCUITest" (iOS) or "UiAutomator2" (Android)'},
      {name: "appium:app", required: false, meaning: "a Graftdeck upload id, never a path"},
      {name: "graftdeck:project", required: false, notes: "a project folder on the server"},
      {name: "graftdeck:session", required: false, notes: "an open Graftdeck session to drive"},
    ],
    session_url: "the answer's graftdeck:sessionUrl capability opens the device live in the panel",
    servers: {
      ios: {server: "WebDriverAgent (appium-webdriveragent), built with x86sim", version: "17.1.11"},
      android: {server: "Appium UiAutomator2 server (appium-uiautomator2-server)", version: "11.6.1"},
    },
    commands: {
      pass_through: "Element commands, W3C actions, screenshots, page source and settings go to WebDriverAgent or UiAutomator2 unchanged.",
      routes: [
        {method: "POST", path: "/appium/device/activate_app", command: "activateApp"},
      ],
      ios: ["activateApp", "terminateApp", "swipe"],
      android: ["activateApp", "nfcPresentTag", "nfcSendApdu"],
      biometric: {
        "ios: mobile: enrollBiometric": '{"isEnabled": true|false}',
        "android: mobile: fingerprint": '{"fingerprintId": 1}',
      },
      translated: [
        "Android finds: W3C {using, value} becomes UiAutomator2 {strategy, selector, context, multiple}",
        "iOS finds: -ios predicate string and -ios class chain become WebDriverAgent predicate/class chain",
      ],
      unsupported: {
        installApp: "upload the app first and pass its upload id as appium:app",
        pushFile: "files are not pushed through the gateway",
      },
      contexts: "NATIVE_APP only; web views are not reachable through the gateway yet",
    },
    lifecycle: "DELETE /session closes the Graftdeck session (attached sessions stay open)",
    guide: "docs/guide/automation.md",
    platforms: {
      ios: {enabled: true, engine: "x86sim"},
      android: {enabled: true, engine: "emulator"},
    },
    examples: [
      {name: "HelloAgent (Python)", path: "examples/HelloAgent/appium/test_hello.py", what: "Cross-platform tap counter and biometric unlock"},
      {name: "HelloAgent (WebdriverIO)", path: "examples/HelloAgent/appium/wdio/wdio.conf.js", what: "WebdriverIO 9 suite with bearer header"},
      {name: "HelloNFC", path: "examples/HelloNFC/README.md", what: "Android NDEF tag presentation and HostApduService APDUs"},
    ],
    ...overrides,
  };
}

function createEnv(apiHandler, {
  origin = "https://panel.example.test",
  perms = ["view", "use", "tokens"],
  now = Date.parse("2026-12-15T10:00:00Z"),
  loadNavPages = false,
} = {}) {
  const calls = [];
  const toasts = [];
  const asks = [];
  const timers = new Map();
  const docListeners = new Map();
  let nextTimer = 1;
  let currentNow = now;
  let askResult = true;

  class FakeDate extends Date {
    constructor(...args) {
      if (args.length === 0) super(currentNow);
      else super(...args);
    }
    static now() { return currentNow; }
  }

  const pageEl = fakeEl("div", {attrs: {id: "page"}});
  const navEl = fakeEl("nav", {attrs: {id: "nav"}});
  const tabbarEl = fakeEl("nav", {attrs: {id: "tabbar"}});
  const meBtnEl = fakeEl("button", {attrs: {id: "meBtn"}});
  const connEl = fakeEl("div", {attrs: {id: "conn"}});
  const moreTabEl = fakeEl("button", {attrs: {id: "moreTab"}});
  const docNodes = {
    "#page": pageEl,
    "#nav": navEl,
    "#tabbar": tabbarEl,
    "#meBtn": meBtnEl,
    "#conn": connEl,
    "#moreTab": moreTabEl,
  };

  const doc = {
    hidden: false,
    visibilityState: "visible",
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, new Set());
      docListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      docListeners.get(type)?.delete(fn);
    },
    dispatch(type) {
      for (const fn of [...(docListeners.get(type) || [])]) fn();
    },
    documentElement: {dataset: {}, classList: {remove() {}}},
    querySelector(sel) {
      if (docNodes[sel]) return docNodes[sel];
      return pageEl.querySelector(sel);
    },
    querySelectorAll(sel) {
      return pageEl.querySelectorAll(sel);
    },
  };

  const ui = {
    Date: FakeDate,
    URL,
    URLSearchParams,
    location: {origin, hash: "#/automation", pathname: "/", search: ""},
    document: doc,
    addEventListener() {},
    removeEventListener() {},
    setTimeout(fn, ms) {
      const id = nextTimer++;
      timers.set(id, {id, fn, ms});
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    setInterval() { return 0; },
    clearInterval() {},
    _api(path, opts) {
      const method = opts?.method || "GET";
      const body = opts?.body !== undefined ? structuredClone(opts.body) : undefined;
      calls.push({method, path, body});
      return apiHandler(method, path, body);
    },
    _toast(msg, kind = "") { toasts.push({msg, kind}); },
    _openDialog(opts) {
      asks.push({title: opts.title, body: opts.body, footer: opts.footer});
      const el = fakeEl("div");
      el.innerHTML = `${opts.body || ""}${opts.footer || ""}`;
      const dlg = {
        el,
        closed: false,
        close() {
          if (dlg.closed) return;
          dlg.closed = true;
          if (opts.onClose) opts.onClose();
        },
      };
      const yes = el.querySelector("[data-yes]");
      queueMicrotask(() => {
        const confirm = typeof askResult === "function" ? askResult(opts) : askResult;
        if (confirm && yes && typeof yes.onclick === "function") yes.onclick();
        else dlg.close();
      });
      return dlg;
    },
  };

  vm.createContext(ui);
  const files = loadNavPages ? ["core", "simulators", "apps", "automation", "agents"] : ["core", "automation"];
  for (const name of files) {
    vm.runInContext(script(name), ui, {filename: `${name}.js`});
  }
  timers.clear();
  vm.runInContext(
    `S.me = {panel_url: ${JSON.stringify(origin)}, perms: ${JSON.stringify(perms)}, role: "admin"};
     api = async (p, o) => _api(p, o);
     toast = (m, k) => _toast(m, k);
     openDialog = o => _openDialog(o);`,
    ui,
  );

  return {
    ui,
    pageEl,
    navEl,
    doc,
    docListeners,
    calls,
    toasts,
    asks,
    timers,
    setAskResult(v) { askResult = v; },
    advanceTime(ms) { currentNow += ms; },
    async render() {
      vm.runInContext('S.route = ["automation"]; renderNav();', ui);
      await vm.runInContext("PAGES.automation.render([], new URLSearchParams())", ui);
    },
    leave() {
      vm.runInContext("clearPage()", ui);
    },
    async fireTimersByDelay(ms) {
      const due = [...timers.values()].filter(t => t.ms === ms);
      for (const t of due) {
        if (!timers.has(t.id)) continue;
        timers.delete(t.id);
        await t.fn();
      }
      return due.length;
    },
  };
}

function defaultRoutes(overrides = {}) {
  const data = {
    "GET /api/automation": () => sampleAutomationInfo(),
    "GET /api/automation/sessions": () => ({available: true, sessions: []}),
    "GET /api/automation/runs?limit=30": () => ({runs: []}),
    "GET /api/apps": () => ({
      apps: [
        {id: "up-ios-1", title: "HelloAgent iOS", name: "HelloAgent.zip", kind: "app", platform: "simulator", bundle_id: "dev.graftdeck.helloagent"},
        {id: "up-and-1", title: "HelloAgent Android", name: "hello.apk", kind: "app", platform: "android", bundle_id: "dev.graftdeck.helloagent"},
        {id: "up-bad", title: "Broken", name: "bad.zip", error: "unrecognized"},
      ],
    }),
    "GET /api/options": () => ({projects: ["HelloAgent/ios", "HelloAgent/android", "Weather"]}),
    "GET /api/sessions?live=1": () => ([
      {id: "sess-ios-live", backend: "x86sim", device: "iPhone 17 Pro", state: "ready", can_drive: true, stats: {app: "dev.graftdeck.helloagent"}},
      {id: "sess-and-live", backend: "android", device: "Pixel 9", state: "ready", can_drive: true, stats: {app: "com.acme.android"}},
      {id: "sess-readonly", backend: "x86sim", device: "iPhone 16", state: "ready", can_drive: false},
    ]),
    ...overrides,
  };
  return (method, path, body) => {
    const key = `${method} ${path}`;
    if (Object.hasOwn(data, key)) return data[key](body, path, method);
    throw new Error(`unexpected API call: ${key}`);
  };
}

test("sidebar places Automation between Apps and Agents and routes to #/automation", async () => {
  const env = createEnv(defaultRoutes(), {loadNavPages: true});
  await env.render();
  const links = [...env.navEl.innerHTML.matchAll(/<a href="([^"]+)"([^>]*)>.*?<\/svg>([^<]+)/g)].map(m => ({
    href: m[1],
    attrs: m[2],
    label: m[3],
  }));
  const labels = links.map(l => l.label);
  assert.deepEqual(labels, ["Devices", "Apps", "Automation", "Agents"]);
  const autoLink = links.find(l => l.label === "Automation");
  assert.equal(autoLink.href, "#/automation");
  assert.match(autoLink.attrs, /aria-current="page"/);
});

test("renders with and without the WebDriver gateway and shows exact empty state URL", async () => {
  const env = createEnv(defaultRoutes(), {origin: "https://farm.acme.test:8443"});
  await env.render();

  assert.equal(env.pageEl.querySelector("#autoGatewayBanner").hidden, true);
  assert.equal(env.pageEl.querySelector("#autoUrl1").textContent, "https://farm.acme.test:8443/wd/hub");
  assert.equal(env.pageEl.querySelector("#autoUrl2").textContent, "https://farm.acme.test:8443");
  const sessText = env.pageEl.querySelector("#autoSessions").textContent;
  assert.match(sessText, /No WebDriver session is running\./);
  assert.match(sessText, /Point a test at https:\/\/farm\.acme\.test:8443\/wd\/hub to start one\./);

  // What works: servers, capabilities (both notes & meaning), commands per platform, refused, device tools, guide link
  const what = env.pageEl.querySelector("#autoWhatWorks").innerHTML;
  assert.match(what, /WebDriverAgent/);
  assert.match(what, /17\.1\.11/);
  assert.match(what, /UiAutomator2/);
  assert.match(what, /11\.6\.1/);
  assert.match(what, /platformName/);
  assert.match(what, /Required/);
  assert.match(what, /a Graftdeck upload id, never a path/);
  assert.match(what, /Served on iOS[\s\S]*activateApp[\s\S]*swipe/);
  assert.match(what, /Served on Android[\s\S]*nfcPresentTag[\s\S]*nfcSendApdu/);
  assert.match(what, /Translated by the gateway[\s\S]*Android finds/);
  assert.match(what, /Refused commands[\s\S]*installApp[\s\S]*pushFile/);
  assert.match(what, /Inspect[\s\S]*Biometrics[\s\S]*NFC/);
  assert.match(what, /href="#\/docs\/automation"/);

  // Examples section
  const ex = env.pageEl.querySelector("#autoExamples").innerHTML;
  assert.match(ex, /HelloAgent \(Python\)/);
  assert.match(ex, /examples\/HelloAgent\/appium\/test_hello\.py/);
  assert.match(ex, /HelloNFC/);
  assert.match(ex, /https:\/\/github\.com\/graftdeck\/graftdeck\/blob\/main\/examples\/HelloAgent\/appium\/test_hello\.py/);

  // Now render without the gateway available
  const noGw = createEnv(defaultRoutes({
    "GET /api/automation": () => sampleAutomationInfo({available: false}),
    "GET /api/automation/sessions": () => ({available: false, sessions: []}),
  }), {origin: "http://127.0.0.1:7390"});
  await noGw.render();

  const banner = noGw.pageEl.querySelector("#autoGatewayBanner");
  assert.equal(banner.hidden, false);
  assert.match(banner.textContent, /WebDriver gateway is not running here/);
  const noGwSess = noGw.pageEl.querySelector("#autoSessions").textContent;
  assert.match(noGwSess, /WebDriver gateway is unavailable/);
  assert.doesNotMatch(noGwSess, /Point a test at/);
  assert.equal(noGw.pageEl.querySelector("#autoPollHint").hidden, true);
  // Snippets are still built for preparation
  assert.match(noGw.pageEl.querySelector("#autoSnippetCode").textContent, /http:\/\/127\.0\.0\.1:7390\/wd\/hub/);
});

test("handles enabled and disabled platforms and explains why a platform is disabled", async () => {
  const env = createEnv(defaultRoutes({
    "GET /api/automation": () => sampleAutomationInfo({
      platforms: {
        ios: {enabled: false, engine: ""},
        android: {enabled: true, engine: "cuttlefish"},
      },
    }),
  }));
  await env.render();

  const iosRadio = env.pageEl.querySelector("#autoPlatIos");
  const androidRadio = env.pageEl.querySelector("#autoPlatAndroid");
  assert.equal(iosRadio.disabled, true);
  assert.equal(androidRadio.disabled, false);
  assert.equal(androidRadio.checked, true);

  const note = env.pageEl.querySelector("#autoPlatNote");
  assert.ok(note);
  assert.match(note.textContent, /No iOS engine is enabled/);
  assert.match(env.pageEl.querySelector("#autoPlatformGroup").textContent, /Disabled/);
  assert.match(env.pageEl.querySelector("#autoPlatformGroup").textContent, /Engine: Cuttlefish/);

  // Snippet automatically defaults to enabled Android platform and Android upload
  const code = env.pageEl.querySelector("#autoSnippetCode").textContent;
  assert.match(code, /UiAutomator2Options/);
  assert.match(code, /options\.platform_name = "Android"/);
  assert.match(code, /options\.automation_name = "UiAutomator2"/);
  assert.match(code, /options\.app = "up-and-1"/);

  // Trying to trigger onchange on a disabled radio does not switch platform
  iosRadio.onchange();
  assert.match(env.pageEl.querySelector("#autoSnippetCode").textContent, /options\.platform_name = "Android"/);

  // Server-supplied disabled reason is displayed verbatim (escaped)
  const custom = createEnv(defaultRoutes({
    "GET /api/automation": () => sampleAutomationInfo({
      platforms: {
        ios: {enabled: true, engine: "x86sim"},
        android: {enabled: false, engine: "", reason: "Android SDK <missing> on host"},
      },
    }),
  }));
  await custom.render();
  assert.equal(custom.pageEl.querySelector("#autoPlatAndroid").disabled, true);
  assert.match(custom.pageEl.querySelector("#autoPlatNote").innerHTML, /Android SDK &lt;missing&gt; on host/);
});

test("generates accurate snippets for every client, platform, and capability source without embedding tokens", async () => {
  const origin = "https://panel.example.test:8443";
  const env = createEnv(defaultRoutes(), {origin});
  await env.render();

  const snippet = () => env.pageEl.querySelector("#autoSnippetCode").textContent;
  const panelText = () => env.pageEl.querySelector("#autoSnippetPanel").textContent;
  const copyVal = () => env.pageEl.querySelector("#autoCopySnippet").dataset.copy;
  const selectClient = id => env.pageEl.querySelector(`[data-auto-client="${id}"]`).onclick();
  const selectSource = val => {
    const r = env.pageEl.querySelector(`#autoSrc${val[0].toUpperCase()}${val.slice(1)}`);
    r.checked = true;
    r.onchange();
  };
  const selectPlatform = p => {
    const r = env.pageEl.querySelector(p === "android" ? "#autoPlatAndroid" : "#autoPlatIos");
    r.checked = true;
    r.onchange();
  };

  // Default: Python + iOS + uploaded app (most common path first)
  assert.equal(env.pageEl.querySelector("#autoTabPython").getAttribute("aria-selected"), "true");
  assert.match(snippet(), /url = "https:\/\/panel\.example\.test:8443\/wd\/hub"/);
  assert.match(snippet(), /os\.environ\["GRAFTDECK_TOKEN"\]/);
  assert.match(snippet(), /XCUITestOptions/);
  assert.match(snippet(), /options\.platform_name = "iOS"/);
  assert.match(snippet(), /options\.automation_name = "XCUITest"/);
  assert.match(snippet(), /options\.app = "up-ios-1"/);
  assert.match(snippet(), /options\.bundle_id = "dev\.graftdeck\.helloagent"/);
  assert.equal(copyVal(), snippet());

  // Switch to Java (iOS + uploaded app)
  selectClient("java");
  assert.equal(env.pageEl.querySelector("#autoTabJava").getAttribute("aria-selected"), "true");
  assert.match(snippet(), /String url = "https:\/\/panel\.example\.test:8443\/wd\/hub";/);
  assert.match(snippet(), /System\.getenv\("GRAFTDECK_TOKEN"\)/);
  assert.match(snippet(), /new XCUITestOptions\(\)/);
  assert.match(snippet(), /\.setPlatformName\("iOS"\)/);
  assert.match(snippet(), /\.setAutomationName\("XCUITest"\)/);
  assert.match(snippet(), /\.setApp\("up-ios-1"\)/);
  assert.match(snippet(), /IOSDriver driver = new IOSDriver/);

  // Switch to Server project (graftdeck:project) and pick Weather
  selectSource("project");
  const projSel = env.pageEl.querySelector("#autoProjectSelect");
  assert.equal(projSel.value, "HelloAgent/ios");
  assert.match(snippet(), /options\.setCapability\("graftdeck:project", "HelloAgent\/ios"\)/);
  projSel.value = "Weather";
  projSel.onchange();
  assert.match(snippet(), /options\.setCapability\("graftdeck:project", "Weather"\)/);
  assert.doesNotMatch(snippet(), /dev\.graftdeck\.helloagent/, "non-HelloAgent project does not hardcode HelloAgent bundle ID");

  // Switch to WebdriverIO + Android + Running session (graftdeck:session)
  selectPlatform("android");
  selectSource("session");
  selectClient("wdio");
  assert.equal(env.pageEl.querySelector("#autoSessionSelect").value, "sess-and-live");
  assert.match(snippet(), /protocol: "https"/);
  assert.match(snippet(), /hostname: "panel\.example\.test"/);
  assert.match(snippet(), /port: 8443/);
  assert.match(snippet(), /path: "\/wd\/hub"/);
  assert.match(snippet(), /Authorization: `Bearer \$\{process\.env\.GRAFTDECK_TOKEN\}`/);
  assert.match(snippet(), /platformName: "Android"/);
  assert.match(snippet(), /"appium:automationName": "UiAutomator2"/);
  assert.match(snippet(), /"graftdeck:session": "sess-and-live"/);
  assert.match(snippet(), /"appium:appPackage": "com\.acme\.android"/);

  // Switch to Robot Framework (Android + Running session)
  selectClient("robot");
  assert.match(snippet(), /\$\{PANEL_HOST\}\s+panel\.example\.test:8443/);
  assert.match(snippet(), /https:\/\/graftdeck:%\{GRAFTDECK_TOKEN\}@\$\{PANEL_HOST\}\/wd\/hub/);
  assert.match(snippet(), /platformName=Android/);
  assert.match(snippet(), /appium:automationName=UiAutomator2/);
  assert.match(snippet(), /graftdeck:session=sess-and-live/);

  // Switch to Appium Inspector (Android + uploaded app)
  selectSource("app");
  selectClient("inspector");
  assert.match(panelText(), /Remote Host.*panel\.example\.test/);
  assert.match(panelText(), /Remote Port.*8443/);
  assert.match(panelText(), /Remote Path.*\/wd\/hub/);
  assert.match(panelText(), /Authorization: Bearer <GRAFTDECK_TOKEN>/);
  const parsedCaps = JSON.parse(snippet());
  assert.equal(parsedCaps.platformName, "Android");
  assert.equal(parsedCaps["appium:automationName"], "UiAutomator2");
  assert.equal(parsedCaps["appium:app"], "up-and-1");
  assert.equal(parsedCaps["appium:appPackage"], "dev.graftdeck.helloagent");
  assert.equal(parsedCaps["appium:appActivity"], ".MainActivity");
  assert.equal(parsedCaps["appium:newCommandTimeout"], 300);

  // Switch to curl (Android + project): manual Weather choice is preserved, then switching project updates capabilities
  selectSource("project");
  selectClient("curl");
  assert.match(snippet(), /curl -sS -X POST 'https:\/\/panel\.example\.test:8443\/wd\/hub\/session'/);
  assert.match(snippet(), /Authorization: Bearer \$GRAFTDECK_TOKEN/);
  assert.match(snippet(), /"platformName": "Android"/);
  assert.match(snippet(), /"appium:automationName": "UiAutomator2"/);
  assert.match(snippet(), /"graftdeck:project": "Weather"/);
  const andProjSel = env.pageEl.querySelector("#autoProjectSelect");
  andProjSel.value = "HelloAgent/android";
  andProjSel.onchange();
  assert.match(snippet(), /"graftdeck:project": "HelloAgent\/android"/);
  assert.match(snippet(), /"appium:appPackage": "dev\.graftdeck\.helloagent"/);
  assert.match(snippet(), /"appium:appActivity": "\.MainActivity"/);
  // Switching back to iOS swaps HelloAgent/android -> HelloAgent/ios automatically
  selectPlatform("ios");
  assert.match(snippet(), /"graftdeck:project": "HelloAgent\/ios"/);
  assert.match(snippet(), /"appium:bundleId": "dev\.graftdeck\.helloagent"/);
});

test("creates a test token via POST /api/tokens, shows it once without embedding in snippets, and respects roles", async () => {
  const secret = "gd_test_secret_token_once_999";
  const env = createEnv(defaultRoutes({
    "POST /api/tokens": body => {
      assert.deepEqual(body, {kind: "agent", label: "tests", role: "developer", ttl_days: 30});
      return {token: secret, record: {id: "tok1", label: "tests", role: "developer"}};
    },
  }), {perms: ["view", "use", "tokens"]});
  await env.render();

  assert.equal(env.pageEl.querySelector("#autoTokenOnce"), null);
  await env.pageEl.querySelector("#autoCreateToken").onclick();

  const once = env.pageEl.querySelector("#autoTokenOnce");
  assert.ok(once);
  assert.match(once.textContent, /shown once/i);
  assert.ok(once.textContent.includes(secret));
  assert.ok(once.innerHTML.includes(`export GRAFTDECK_TOKEN=&#39;${secret}&#39;`));
  // Snippet still reads GRAFTDECK_TOKEN and never embeds the raw secret
  assert.doesNotMatch(env.pageEl.querySelector("#autoSnippetCode").textContent, /gd_test_secret_token_once_999/);
  assert.match(env.pageEl.querySelector("#autoSnippetCode").textContent, /GRAFTDECK_TOKEN/);

  // Hide clears the one-time token from the DOM
  env.pageEl.querySelector("#autoTokenDismiss").onclick();
  assert.equal(env.pageEl.querySelector("#autoTokenOnce"), null);
  assert.doesNotMatch(env.pageEl.innerHTML, /gd_test_secret_token_once_999/);

  // Developer without "tokens" permission creates a personal token
  const devEnv = createEnv(defaultRoutes({
    "POST /api/tokens": body => {
      assert.deepEqual(body, {kind: "personal", label: "tests", role: "", ttl_days: 30});
      return {token: "gd_dev_personal_123"};
    },
  }), {perms: ["view", "use"]});
  await devEnv.render();
  await devEnv.pageEl.querySelector("#autoCreateToken").onclick();
  assert.ok(devEnv.pageEl.querySelector("#autoTokenOnce").textContent.includes("gd_dev_personal_123"));

  // Leaving the page clears the one-time token
  devEnv.leave();
  assert.equal(devEnv.pageEl.querySelector("#autoTokenOnce").innerHTML, "");

  // Viewer cannot create tokens and does not call /api/apps (which needs PermUse)
  const viewerEnv = createEnv(defaultRoutes(), {perms: ["view"]});
  await viewerEnv.render();
  assert.equal(viewerEnv.pageEl.querySelector("#autoCreateToken"), null);
  assert.match(viewerEnv.pageEl.querySelector("#autoTokenBox").textContent, /developer or admin token/);
  assert.equal(viewerEnv.calls.some(c => c.path === "/api/apps"), false);
});

test("renders Running now sessions table and confirms before POST .../end", async () => {
  let sessions = [
    {
      session: "wd-1",
      platform: "ios",
      attached: true,
      commands: 12,
      last_command: "POST /element/click",
      idle_ends: "2026-12-15T10:04:00Z",
      device: "iPhone 17 Pro",
      owner: "Ada Lovelace",
      can_end: true,
    },
    {
      session: "wd-2",
      platform: "android",
      attached: false,
      commands: 3,
      last_command: "GET /source",
      idle_ends: "2026-12-15T10:00:30Z",
      device: "Pixel 9",
      owner: "Grace Hopper",
      can_end: false,
    },
  ];
  const env = createEnv(defaultRoutes({
    "GET /api/automation/sessions": () => ({available: true, sessions: structuredClone(sessions)}),
    "POST /api/automation/sessions/wd-1/end": () => {
      sessions = sessions.filter(s => s.session !== "wd-1");
      return {ended: true};
    },
  }));
  await env.render();

  const html = env.pageEl.querySelector("#autoSessions").innerHTML;
  assert.match(html, /iPhone 17 Pro/);
  assert.match(html, /Ada Lovelace/);
  assert.match(html, /Attached/);
  assert.match(html, /POST \/element\/click/);
  assert.match(html, /in 4 min/);
  assert.match(html, /href="#\/devices\/wd-1"/);
  assert.match(html, /Pixel 9/);
  assert.match(html, /Grace Hopper/);
  assert.match(html, /Dedicated/);
  assert.match(html, /in 30 s/);
  assert.match(html, /href="#\/devices\/wd-2"/);

  // Only session with can_end=true renders an End button
  const endBtns = env.pageEl.querySelectorAll("[data-auto-end]");
  assert.equal(endBtns.length, 1);
  assert.equal(endBtns[0].dataset.autoEnd, "wd-1");

  // Cancel confirmation: sends no POST
  env.setAskResult(false);
  await endBtns[0].onclick();
  assert.equal(env.asks.length, 1);
  assert.equal(env.calls.some(c => c.method === "POST" && c.path.endsWith("/end")), false);

  // Confirm: sends POST .../end, toasts, and refreshes list
  env.setAskResult(true);
  await endBtns[0].onclick();
  assert.equal(env.asks.length, 2);
  assert.ok(env.calls.some(c => c.method === "POST" && c.path === "/api/automation/sessions/wd-1/end"));
  assert.equal(env.toasts.at(-1).msg, "WebDriver session ended");
  assert.doesNotMatch(env.pageEl.querySelector("#autoSessions").innerHTML, /iPhone 17 Pro/);
  assert.match(env.pageEl.querySelector("#autoSessions").innerHTML, /Pixel 9/);
});

test("polls Running now every 5 s only while visible and stops completely on navigation", async () => {
  let count = 0;
  const env = createEnv(defaultRoutes({
    "GET /api/automation/sessions": () => {
      count++;
      return {
        available: true,
        sessions: [{
          session: `wd-${count}`,
          platform: "ios",
          attached: false,
          commands: count,
          last_command: "GET /screenshot",
          idle_ends: "2026-12-15T10:05:00Z",
          device: `iPhone #${count}`,
          owner: "Tester",
          can_end: true,
        }],
      };
    },
  }));
  await env.render();
  assert.equal(count, 1);
  assert.match(env.pageEl.querySelector("#autoSessions").textContent, /iPhone #1/);
  assert.equal([...env.timers.values()].filter(t => t.ms === 5000).length, 1);

  // 5 s tick refreshes Running now
  await env.fireTimersByDelay(5000);
  assert.equal(count, 2);
  assert.match(env.pageEl.querySelector("#autoSessions").textContent, /iPhone #2/);

  // Hide document: poll pauses and no 5 s timer remains scheduled
  env.doc.hidden = true;
  env.doc.visibilityState = "hidden";
  env.doc.dispatch("visibilitychange");
  assert.equal([...env.timers.values()].filter(t => t.ms === 5000).length, 0);
  assert.equal(await env.fireTimersByDelay(5000), 0);
  assert.equal(count, 2);

  // Show document again: refreshes immediately and resumes 5 s poll
  env.doc.hidden = false;
  env.doc.visibilityState = "visible";
  env.doc.dispatch("visibilitychange");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(count, 3);
  assert.equal([...env.timers.values()].filter(t => t.ms === 5000).length, 1);

  // Navigating away stops the poll and removes the visibilitychange listener
  env.leave();
  assert.equal([...env.timers.values()].filter(t => t.ms === 5000).length, 0);
  assert.equal(env.docListeners.get("visibilitychange")?.size || 0, 0);

  env.doc.dispatch("visibilitychange");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(count, 3, "no requests fire after leaving the Automation page");
});

test("renders recent test runs with status, counts, duration, and Tests tab link", async () => {
  const env = createEnv(defaultRoutes({
    "GET /api/automation/runs?limit=30": () => ({
      runs: [
        {
          session: "sess/a 1",
          device: "iPhone 17 Pro",
          platform: "ios",
          kind: "xctest",
          status: "passed",
          passed: 14,
          failed: 0,
          skipped: 1,
          started: "2026-12-15T09:55:00Z",
          duration_ms: 14200,
          summary: "14 passed, 1 skipped",
        },
        {
          session: "sess-b",
          device: "Pixel 9",
          platform: "android",
          kind: "maestro",
          status: "failed",
          passed: 2,
          failed: 1,
          skipped: 0,
          started: "2026-12-15T09:40:00Z",
          duration_ms: 850,
          summary: "tap.yaml failed on step 3",
        },
        {
          session: "sess-c",
          device: "Pixel 8",
          platform: "android",
          kind: "instrumentation",
          status: "running",
          passed: 0,
          failed: 0,
          skipped: 0,
          started: "2026-12-15T09:59:50Z",
          duration_ms: null,
          summary: "Running Espresso suite",
        },
      ],
    }),
  }));
  await env.render();

  const html = env.pageEl.querySelector("#autoRuns").innerHTML;
  assert.match(html, /iPhone 17 Pro/);
  assert.match(html, /XCTest · iOS/);
  assert.match(html, /class="chip ok"[^>]*><span class="dot"><\/span>passed<\/span>/);
  assert.match(html, /14 passed/);
  assert.match(html, /1 skipped/);
  assert.match(html, /14 s/);
  assert.match(html, /href="#\/devices\/sess%2Fa%201\/tests"/);

  assert.match(html, /Pixel 9/);
  assert.match(html, /Maestro · Android/);
  assert.match(html, /class="chip bad"[^>]*><span class="dot"><\/span>failed<\/span>/);
  assert.match(html, /bad-text">1 failed/);
  assert.match(html, /850 ms/);
  assert.match(html, /href="#\/devices\/sess-b\/tests"/);

  assert.match(html, /Instrumentation · Android/);
  assert.match(html, /class="chip info"[^>]*><span class="dot"><\/span>running<\/span>/);
});

test("handles API errors, retries, and escapes untrusted strings across all sections", async () => {
  let failInfo = true;
  let failSessions = true;
  let failRuns = true;

  const env = createEnv(defaultRoutes({
    "GET /api/automation": () => {
      if (failInfo) throw new Error("<script>alert(1)</script> info failed");
      return sampleAutomationInfo({
        examples: [{name: "<b>Bad</b>", path: "../../etc/passwd", what: "<img src=x onerror=alert(1)>"}],
      });
    },
    "GET /api/automation/sessions": () => {
      if (failSessions) throw new Error("sessions <boom>");
      return {available: true, sessions: [{session: "s1", platform: "ios", device: "<svg onload=x>", owner: "<b>O</b>", commands: 1, last_command: "POST /<x>", can_end: true}]};
    },
    "GET /api/automation/runs?limit=30": () => {
      if (failRuns) throw new Error("runs <err>");
      return {runs: []};
    },
    "POST /api/tokens": () => {
      throw new Error("token <denied>");
    },
    "POST /api/automation/sessions/s1/end": () => {
      const err = new Error("no WebDriver session drives s1");
      err.status = 404;
      throw err;
    },
  }));
  await env.render();

  // Errors are shown and escaped independently per section
  assert.equal(env.pageEl.querySelector("#autoErr").hidden, false);
  assert.match(env.pageEl.querySelector("#autoErr").innerHTML, /&lt;script&gt;alert\(1\)&lt;\/script&gt; info failed/);
  assert.doesNotMatch(env.pageEl.innerHTML, /<script>/);
  assert.match(env.pageEl.querySelector("#autoSessionsErr").innerHTML, /sessions &lt;boom&gt;/);
  assert.match(env.pageEl.querySelector("#autoRunsErr").innerHTML, /runs &lt;err&gt;/);

  // Retry recovers all three sections and escapes malicious API content
  failInfo = false;
  failSessions = false;
  failRuns = false;
  await env.pageEl.querySelector("#autoRetry").onclick();
  await env.pageEl.querySelector("#autoSessionsRetry").onclick();
  await env.pageEl.querySelector("#autoRunsRetry").onclick();

  assert.equal(env.pageEl.querySelector("#autoErr").hidden, true);
  const exHTML = env.pageEl.querySelector("#autoExamples").innerHTML;
  assert.match(exHTML, /&lt;b&gt;Bad&lt;\/b&gt;/);
  assert.match(exHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.doesNotMatch(exHTML, /github\.com.*etc\/passwd/, "traversal example path never turns into a link");

  const sessHTML = env.pageEl.querySelector("#autoSessions").innerHTML;
  assert.match(sessHTML, /&lt;svg onload=x&gt;/);
  assert.doesNotMatch(sessHTML, /<svg onload=x>/);

  // Token creation error shows escaped alert
  await env.pageEl.querySelector("#autoCreateToken").onclick();
  assert.match(env.pageEl.querySelector("#autoTokenErr").innerHTML, /token &lt;denied&gt;/);

  // End 404 toasts error and refreshes sessions
  const beforeSessCalls = env.calls.filter(c => c.path === "/api/automation/sessions").length;
  await env.pageEl.querySelector("[data-auto-end]").onclick();
  assert.equal(env.toasts.at(-1).kind, "bad");
  assert.match(env.toasts.at(-1).msg, /no WebDriver session/);
  assert.equal(env.calls.filter(c => c.path === "/api/automation/sessions").length, beforeSessCalls + 1);
});

test("stops polling immediately on 403 error from sessions endpoint", async () => {
  let hits = 0;
  const env = createEnv(defaultRoutes({
    "GET /api/automation/sessions": () => {
      hits++;
      const err = new Error("forbidden");
      err.status = 403;
      throw err;
    },
  }));
  await env.render();
  assert.equal(hits, 1);
  assert.equal([...env.timers.values()].filter(t => t.ms === 5000).length, 0);
  env.doc.dispatch("visibilitychange");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(hits, 1);
});
