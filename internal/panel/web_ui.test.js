"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));

function platformsPage(backends, responses) {
  const nodes = Object.fromEntries(["page", "nav", "tabbar", "moreTab", "meBtn", "vHead", "vJobs",
    "vXcode", "vRt", "vFiles", "vChange", "vAdd", "vBeta", "vFresh", "vAndroid", "vFetchImage"].map(id => ["#" + id, {isConnected: true, querySelectorAll: () => []}]));
  nodes["#vAndroid"].querySelector = sel => nodes["#vAndroid"].innerHTML.includes('id="vFetchImage"') ? nodes[sel] : null;
  nodes["#vHead"].querySelector = () => null;
  const calls = [], updates = [];
  const ui = {
    document: {addEventListener() {}, documentElement: {dataset: {}}, querySelector: sel => nodes[sel], querySelectorAll: () => []},
    addEventListener() {}, URLSearchParams, setTimeout() {}, setInterval() {},
    request(url, opts) {
      calls.push(`${opts?.method || "GET"} ${url}`);
      if (url === "/api/xcodes") return {backends, xips: []};
      assert.ok(Object.hasOwn(responses, url), `unexpected API call: ${url}`);
      return structuredClone(responses[url]);
    },
    recordUpdate(fn) { updates.push(fn); },
  };
  vm.createContext(ui);
  for (const name of ["core", "versions"]) vm.runInContext(script(name), ui, {filename: `${name}.js`});
  vm.runInContext("api = async (url, opts) => request(url, opts); every = (_, fn) => recordUpdate(fn); toast = () => {};", ui);
  return {nodes, calls, updates, async render(engine) {
    await vm.runInContext(`S.me = {perms: ["instance"]}; S.route = ["versions", ${JSON.stringify(engine)}]; renderNav(); PAGES.versions.render(S.route.slice(1));`, ui);
    for (const update of updates) await update();
  }};
}

test("Platforms navigation and the Cuttlefish tab show Android status and use the image job", async () => {
  const path = "/api/engines/android/overview";
  const responses = {
    "/api/jobs": [],
    [path]: {image_build: "aosp-test-build", toolchain: {checking: true}},
    "/api/engines/android/image/fetch": {id: "android-fetch", title: "Fetch Android image"},
    "/api/jobs/android-fetch": {state: "done"},
  };
  const {nodes, calls, updates, render} = platformsPage([{backend: "x86sim"}, {backend: "android"}, {backend: "xnulinux"}], responses);
  await render("android");
  assert.match(nodes["#nav"].innerHTML, /<a href="#\/versions"[^>]*>.*<\/svg>Platforms<\/a>/);
  const tabs = nodes["#vHead"].innerHTML;
  assert.match(tabs, /<h1>Platforms<\/h1>/);
  assert.match(tabs, /href="#\/versions\/x86sim"[^>]*>iOS · x86sim<\/a>/);
  assert.match(tabs, /href="#\/versions\/android"[^>]*aria-selected="true">Android · Cuttlefish<\/a>/);
  assert.match(tabs, /href="#\/versions\/xnulinux"[^>]*>macOS · xnulinux<\/a>/);
  assert.doesNotMatch(nodes["#page"].innerHTML, /vXcode|vRt|vFiles/);
  let html = nodes["#vAndroid"].innerHTML;
  assert.match(html, /<b>aosp-test-build<\/b>[\s\S]*checking…/);
  responses[path].toolchain = {checks: [
    {name: "Android image", status: "missing", detail: "Image <missing>"},
    {name: "scrcpy server", status: "ok", detail: "test-version"},
  ]};
  await updates.at(-1)();
  html = nodes["#vAndroid"].innerHTML;
  assert.match(html, /<h2>Android image<\/h2>[\s\S]*Fetch or update[\s\S]*<b>aosp-test-build<\/b>[\s\S]*Image &lt;missing&gt;[\s\S]*>missing<\/span>/);
  assert.match(html, /<b>scrcpy server<\/b>[\s\S]*test-version[\s\S]*>verified<\/span>/);
  assert.match(html, /Graftdeck never accepts licences\.[\s\S]*<pre>sdkmanager --licenses<\/pre>/);
  assert.doesNotMatch(html, /Xcode|Simulator versions|Emulator SDK checks/);
  await nodes["#vFetchImage"].onclick();
  assert.deepEqual(calls.slice(-2), ["POST /api/engines/android/image/fetch", "GET /api/jobs/android-fetch"]);
  assert.equal(nodes["#vFetchImage"].disabled, false);
});

test("Platforms shows the Emulator package and read-only SDK fixes", async () => {
  const build = "system-images;android-36;google_apis_playstore;x86_64";
  const sdk = "sdkmanager --sdk_root='/home/test/Android SDK'";
  const {nodes, calls, render} = platformsPage([{backend: "android"}], {
    "/api/jobs": [],
    "/api/engines/android/overview": {image_build: "", health: {facts: {build, engine: "emulator"}}, toolchain: {checks: [
      {name: "SDK root", status: "ok", detail: "/home/test/Android SDK"},
      {name: "emulator", status: "missing", fix: `${sdk} --install 'emulator'`},
      {name: "platform-tools/adb", status: "ok"},
      {name: "Android image", status: "missing", fix: `${sdk} --install '${build}'`},
      {name: "Android SDK licences", status: "check", fix: `${sdk} --licenses`},
      {name: "scrcpy server", status: "check", detail: "Disabled in backend.android.scrcpy"},
    ]}},
  });
  await render("android");
  assert.match(nodes["#vHead"].innerHTML, /Android · Emulator/);
  const html = nodes["#vAndroid"].innerHTML;
  assert.match(html, /<h2>Android system image<\/h2>[\s\S]*<b>system-images;android-36;google_apis_playstore;x86_64<\/b>/);
  assert.match(html, /<pre>sdkmanager --sdk_root=&#39;\/home\/test\/Android SDK&#39; --install &#39;system-images;/);
  assert.match(html, /<h2>Emulator SDK checks<\/h2>[\s\S]*<b>SDK root<\/b>[\s\S]*--install &#39;emulator&#39;[\s\S]*Platform tools \(ADB\)[\s\S]*<pre>sdkmanager --sdk_root=[^<]+ --licenses<\/pre>/);
  assert.match(html, /Verify or fetch scrcpy server[\s\S]*<b>scrcpy server<\/b>[\s\S]*>disabled<\/span>/);
  assert.doesNotMatch(html, /Xcode|Fetch or update/);
  assert.ok(calls.every(call => call.startsWith("GET ")));
});

test("Platforms keeps iOS runtime management and displays xnulinux runtimes as reported", async () => {
  const xcode = {xcode: "Xcode 27.2", sdk_ready: true};
  const backends = [
    {backend: "x86sim", can: {runtimes: true, install_xcode: true}, toolchain: {value: xcode}},
    {backend: "xnulinux", toolchain: {value: {...xcode, runtimes: [{name: "iOS 27.1", build: "unavailable-build", note: "not available"}]}}},
  ];
  const ios = platformsPage(backends, {"/api/jobs": [], "/api/engines/x86sim/runtimes": {catalog: {value: [{name: "iOS 27.2", build: "ios-build"}]}}});
  await ios.render("x86sim");
  assert.match(ios.nodes["#vXcode"].innerHTML, /<h2>Xcode<\/h2>[\s\S]*Xcode 27\.2[\s\S]*Change Xcode/);
  assert.match(ios.nodes["#vRt"].innerHTML, /<h2>Simulator versions<\/h2>[\s\S]*iOS 27\.2[\s\S]*data-get="ios-build"/);
  assert.match(ios.nodes["#vFiles"].innerHTML, /<h2>Xcode files on this machine<\/h2>/);
  const xnu = platformsPage(backends, {"/api/jobs": []});
  await xnu.render("xnulinux");
  assert.match(xnu.nodes["#vXcode"].innerHTML, /Xcode 27\.2/);
  assert.doesNotMatch(xnu.nodes["#vXcode"].innerHTML, /Change Xcode/);
  assert.match(xnu.nodes["#vRt"].innerHTML, /iOS 27\.1[\s\S]*unavailable-build[\s\S]*>unavailable<\/span>/);
});

test("the session page updates and clears preparation progress without reconnecting a viewer's screen", async () => {
  const response = {session: {state: "ready", backend: "x86sim", device: "iPhone"}, can_drive: false, caps: {live: true}};
  const nodes = Object.fromEntries(["page", "simHead", "simPreparing", "simStage", "simUnmax", "simPane"].map(id => ["#" + id, {}]));
  nodes["#page"].addEventListener = () => {};
  let connected = 0;
  const ui = {
    document: {}, S: {timers: []}, page() {}, onLeave() {}, $: sel => nodes[sel], $$: () => [],
    esc: x => String(x ?? ""), ic: String, chip: String, tag: String, ago: String, dt: () => "", can: () => false,
    conn: assert.ifError, R: () => 1, setInterval: fn => fn,
    api: async path => { assert.equal(path, "/api/sessions/one"); return structuredClone(response); },
  };
  vm.runInNewContext(script("simulators"), ui);
  ui.liveScreen = () => { connected++; return () => {}; };
  await ui.simOne("one", "info");
  const notice = nodes["#simPreparing"], [refresh] = ui.S.timers;
  assert.match(nodes["#page"].innerHTML, /id="simPreparing" role="status"[^>]* hidden/);
  assert.equal(notice.hidden, true);
  response.preparing = {state: "running", chunks_done: 330, chunks_total: 597};
  await refresh();
  assert.equal(notice.hidden, false);
  assert.equal(notice.textContent, "iOS is still being prepared on this engine (330 of 597 parts). Devices are slow until it finishes.");
  response.preparing.chunks_done = 405;
  await refresh();
  assert.match(notice.textContent, /405 of 597 parts/);
  delete response.preparing;
  await refresh();
  assert.equal(notice.hidden, true);
  assert.equal(notice.textContent, "");
  assert.equal(connected, 1);
});

test("the device page offers Export to a viewer of a closed session", async () => {
  const response = {session: {state: "closed", backend: "x86sim", device: "iPhone", reason: "idle"}, can_drive: false, caps: {}};
  const nodes = Object.fromEntries(["page", "simHead", "simPreparing", "simStage", "simUnmax", "simPane", "aExport"].map(id => ["#" + id, {}]));
  nodes["#page"].addEventListener = () => {};
  const toasts = [];
  const ui = {
    document: {}, S: {timers: []}, page() {}, onLeave() {}, $: sel => nodes[sel], $$: () => [],
    esc: x => String(x ?? "").replaceAll("&", "&amp;").replaceAll('"', "&quot;"), ic: String, chip: String, tag: String, ago: String, dt: () => "", can: () => false,
    conn: assert.ifError, R: () => 1, setInterval: fn => fn, toast: msg => toasts.push(msg),
    api: async path => { assert.equal(path, "/api/sessions/a%20b%2F1"); return structuredClone(response); },
  };
  vm.runInNewContext(script("simulators"), ui);
  await ui.simOne("a b/1", "info");
  const head = nodes["#simHead"].innerHTML;
  assert.match(head, /<a class="btn" id="aExport" href="\/api\/sessions\/a%20b%2F1\/export" download title="[^"]+">download<span class="lbl">Export<\/span><\/a>/);
  assert.doesNotMatch(head, /id="aStop"|id="aShot"|id="aRun"/, "a viewer of a closed session drives nothing");
  nodes["#aExport"].onclick();
  assert.deepEqual(toasts, ["Preparing the export…"]);
});

test("Settings › Logs exports the lines of the filters it shows", async () => {
  const nodes = Object.fromEntries(["lq", "ll", "lc", "lf", "lo", "lx"].map(id => ["#" + id, {value: "", dataset: {}}]));
  nodes["#lf"].checked = true;
  const calls = [], toasts = [], el = {};
  const ui = {
    S: {query: new URLSearchParams("session=s1")}, URLSearchParams, page() {}, $: sel => nodes[sel],
    esc: String, ic: String, skel: () => "", empty: String, tag: String, tm: String, dur: String,
    R: () => 1, every: (_, fn) => fn(), toast: msg => toasts.push(msg),
    api: async path => { calls.push(path); return []; },
  };
  vm.runInNewContext(script("settings"), ui);
  ui.setLogs(el);
  await flush();
  assert.match(el.innerHTML, /<a class="btn sm" id="lx" download title="[^"]+">download<span class="lbl">Export<\/span><\/a>/);
  assert.equal(nodes["#lx"].href, "/api/logs/export?q=&level=&component=&session=s1");
  Object.assign(nodes["#lq"], {value: "boom"});
  nodes["#ll"].value = "ERROR";
  nodes["#lc"].value = "relay";
  nodes["#lc"].oninput();
  await flush();
  assert.equal(nodes["#lx"].href, "/api/logs/export?q=boom&level=ERROR&component=relay&session=s1");
  assert.equal(calls.at(-1), "/api/logs?q=boom&level=ERROR&component=relay&session=s1&limit=300", "the lines shown use the same filters");
  nodes["#lx"].onclick();
  assert.deepEqual(toasts, ["Preparing the export…"]);
});

test("renewals ignore wall time, wait for live video and survive a failed refresh", async () => {
  const calls = [], frames = [], timers = new Map();
  let receive, now = 100, fail = false;
  const el = {isConnected: true, appendChild(frame) { frames.push(frame); }};
  const ui = {
    Date: {now() { throw Error("browser wall clock used"); }}, performance: {now: () => now},
    URL, page() {}, theme: () => "dark", $: () => ({remove() {}}),
    document: {createElement() { return {style: {}, contentWindow: {}, remove() { this.removed = true; }}; }},
    window: {addEventListener(_, fn) { receive = fn; }, removeEventListener() { receive = null; }},
    setTimeout(fn, delay) { timers.set(fn, delay); return fn; }, clearTimeout(fn) { timers.delete(fn); },
    api: async (path, opts) => {
      assert.equal(opts.method, "POST");
      calls.push(path);
      if (fail) throw Error("transient outage");
      return {ttl_seconds: 100, expires: "2001-01-01", url: "https://relay.test/viewer/?t=secret", viewer: true};
    }
  };
  const ready = (frame, origin = "https://relay.test") => receive({source: frame.contentWindow, origin, data: "graftdeck-live"});
  const fire = async expected => {
    assert.equal(timers.size, 1);
    const [[fn, delay]] = timers;
    assert.equal(delay, expected);
    timers.delete(fn);
    now += delay;
    fn();
    await flush();
  };
  vm.runInNewContext(script("simulators"), ui);
  const stop = ui.liveScreen(el, "one", "Phone");
  await flush();
  const [first] = frames;
  assert.match(first.src, /theme=dark/);
  ready(first);
  assert.equal(first.inert, false);
  fail = true;
  await fire(80000);
  assert.ok(!first.removed);
  fail = false;
  await fire(3000);
  const second = frames[1];
  assert.ok(second.inert);
  ready(first);
  ready(second, "https://wrong.test");
  assert.ok(!first.removed);
  assert.match(calls.at(-1), /renew=b$/);
  ready(second);
  assert.equal(first.removed, true);
  assert.equal(second.inert, false);
  assert.match(calls.at(-1), /retire=a$/);
  await fire(80000);
  assert.match(calls.at(-1), /renew=a$/);
  stop();
  assert.ok(second.removed && frames[2].removed);
  assert.equal(timers.size, 0);
  assert.equal(receive, null);
});

test("Agents and Invite preview the server address before issuing a secret", async () => {
  let dialog, render;
  const el = {}, ui = {
    MENUS: {}, S: {me: {panel_url: "https://deck.test"}}, esc: String, can: () => false,
    page(name, p) { if (name === "agents") render = p.render; },
    formDialog(d) { dialog = d; }, choices: () => "", field: () => "", phead: () => "", skel: () => "",
    $: sel => sel === "#page" ? el : {}, $$: () => [], every() {}, R: () => 1, api: async () => ({}), empty: () => ""
  };
  vm.runInNewContext(script("agents"), ui);
  vm.runInNewContext(script("team"), ui);
  await render();
  assert.match(el.innerHTML, /https:\/\/deck.test\/mcp/);
  ui.invitePerson();
  assert.match(dialog.body, /https:\/\/deck.test/);
  ui.invitePerson({teams: []});
  assert.match(dialog.body, /https:\/\/deck.test/);
});

test("the bundled viewer reports readiness only if still live at paint time", async () => {
  const sent = [], paints = [];
  let screen;
  const element = {querySelectorAll: () => [], addEventListener() {}};
  const ui = {
    location: {search: "?t=secret&phone=phone"}, URLSearchParams,
    window: {
      parent: {postMessage: msg => sent.push(msg)},
      X86simEngine: function(options) { screen = options.onScreen; }
    },
    document: {getElementById: () => element, body: {dataset: {}, classList: {toggle() {}}}},
    matchMedia: () => element, addEventListener() {}, requestAnimationFrame: fn => paints.push(fn),
    fetch: async () => ({ok: true, json: async () => ({role: "view"})})
  };
  vm.runInNewContext(fs.readFileSync(`${__dirname}/../relay/viewer/viewer.js`, "utf8"), ui);
  await flush();
  assert.equal(paints.length, 0);
  screen("live");
  screen("reconnecting");
  paints.shift()();
  assert.deepEqual(sent, []);
  screen("live");
  paints.shift()();
  assert.deepEqual(sent, ["graftdeck-live"]);
});

test("new device matches APKs and iOS apps to compatible engines", () => {
  const ui = {page() {}, esc: x => String(x).replaceAll("<", "&lt;"), field: (...args) => args.join(" ")};
  vm.runInNewContext(script("simulators"), ui);
  const android = {name: "android", runtime_note: "<Cuttlefish>", runtime_missing: true};
  const apple = {name: "xnulinux"};
  assert.equal(ui.simulatorPlatform("upload", null, {name: "Test.APK"}), "android");
  assert.equal(ui.simulatorPlatform("upload", null, {name: "Test.app.zip"}), "ios");
  assert.equal(ui.simulatorPlatform("lib", {dataset: {kind: "app"}}, null), "simulator");
  assert.match(ui.simulatorAppProblem(apple, "android"), /choose Android/i);
  assert.match(ui.simulatorAppProblem(android, "ios"), /requires an APK/i);
  assert.equal(ui.simulatorAppProblem(android, "android"), "");
  assert.equal(ui.simulatorAppProblem(android, ""), "");
  const model = ui.runtimeField(android, true);
  assert.match(model, /Android version/);
  assert.match(model, /&lt;Cuttlefish>/);
  assert.match(model, /href="#\/versions\/android">Open Platforms › Android/);
  assert.doesNotMatch(model, /iOS/);
  // with the image ready, the field names its release and says every Android device runs that one image
  const ready = ui.runtimeField({...android, runtime_missing: false, runtime_note: "Android 17 · security patch 2026-12-05"}, true);
  assert.match(ready, /value="Android 17 · security patch 2026-12-05"/);
  assert.match(ready, /Every Android device runs this one image/);
});

test("Android-only onboarding links to the Android platform", async () => {
  const ui = {page() {}, esc: x => x, ic: () => "", engState: () => "failed",
    api: async path => ({
      "/api/backends": [{name: "android", default: true}], "/api/tokens": {}, "/api/org": {}, "/api/sessions": [],
    })[path]
  };
  vm.runInNewContext(script("simulators"), ui);
  const el = {isConnected: true};
  await ui.setupStrip(el);
  assert.match(el.innerHTML, /href="#\/versions\/android">Set up the Android image/);
  assert.doesNotMatch(el.innerHTML, /Xcode|iOS/);
});

const androidUnit = new Uint8Array([0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x29, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88]);

function androidViewer(fetch, hasVideo = true) {
  const el = () => {
    const listeners = {};
    return {hidden: true, dataset: {}, value: "", naturalWidth: 720, naturalHeight: 1348,
      addEventListener: (name, fn) => listeners[name] = fn,
      fire: (name, e = {}) => listeners[name](e), setPointerCapture() {},
      getBoundingClientRect: () => ({left: 0, top: 0, width: 100, height: 100}),
      querySelectorAll: () => []};
  };
  const keys = ["Back", "Home", "AppSwitch"].map(key => Object.assign(el(), {dataset: {key}}));
  const elements = Object.fromEntries(["#screen", "#video", "#status", "#toolbar", "#screenshot", "#rotate", "#paste", "#text", "form"].map(q => [q, el()]));
  elements.form.querySelectorAll = () => keys;
  const {["#video"]: video} = elements;
  Object.assign(video, {width: 0, height: 0, getContext: () => ({drawImage() {}}),
    toBlob: (fn, mime) => fn({type: mime})});
  const calls = [], later = [], samples = [], downloads = [], windows = {}, root = el();
  let clock = 0;
  const system = {
    location: {search: "?d=dev&t=TOKEN&theme=dark"}, URLSearchParams, Uint8Array, Math, JSON, Promise, Error, Number, String,
    console: {warn() {}}, crypto: {getRandomValues: a => a.fill(1)},
    document: {querySelector: q => elements[q],
      createElement: () => ({click() { downloads.push([this.href, this.download]); }}),
      referrer: "", hidden: false, documentElement: root, body: {dataset: {startTimeoutMs: "10000"}}},
    parent: null, window: null, addEventListener: (e, on) => { windows[e] = on; },
    performance: {now: () => clock}, AbortController, AbortSignal,
    URL: {createObjectURL: data => "blob:" + (data.type || "image"), revokeObjectURL() {}},
    Image: class { decode() { return Promise.resolve(); } },
    setInterval: fn => samples.push(fn),
    // The screenshot loop and video first-picture deadline stay pending.
    setTimeout: (fn, ms) => {
      if (ms === 1000) setImmediate(fn);
      if (ms === 15000) later.push(fn);
      if (ms === 0) fn();
      return 0;
    },
    clearTimeout() {},
    fetch: (url, opts) => {
      const [what, query] = url.split("?");
      calls.push({what, query: new URLSearchParams(query), event: opts?.body && JSON.parse(opts.body)});
      return fetch(what, opts);
    },
  };
  if (hasVideo) Object.assign(system, {
    VideoDecoder: class {
      constructor(o) { this.o = o; this.state = "unconfigured"; }
      static async isConfigSupported() { return {supported: true}; }
      configure() { this.state = "configured"; }
      decode() { this.o.output({displayWidth: 720, displayHeight: 1348, close() {}}); }
      close() { this.state = "closed"; }
    },
    EncodedVideoChunk: class { constructor(o) { Object.assign(this, o); } },
  });
  system.window = system;
  system.parent = system;
  vm.runInNewContext(fs.readFileSync(`${__dirname}/../backend/android_viewer/viewer.js`, "utf8"), system);
  return {calls, elements, later, keys, downloads, windows, root,
    advance: ms => { clock += ms; }, sample: () => samples[0]()};
}

function androidViewerResponse(mode, body, control = true) {
  return {ok: true, status: 200, headers: {get: h => ({
    "X-Graftdeck-Screen": "720x1348", "X-Graftdeck-Transport": mode,
    "X-Graftdeck-Control": control ? "1" : null,
  })[h]}, blob: async () => ({type: "image/png"}), body};
}

function androidVideoBody(keepOpen = true) {
  const framed = new Uint8Array(4 + androidUnit.length);
  framed.set([0, 0, 0, androidUnit.length]);
  framed.set(androidUnit, 4);
  // Split both the length and frame over different reads.
  const parts = [framed.slice(0, 2), framed.slice(2, 8), framed.slice(8)];
  return {getReader: () => ({read: async () => {
    if (parts.length) return {value: parts.shift(), done: false};
    if (!keepOpen) return {done: true};
    return new Promise(() => {});
  }})};
}

test("the Android viewer fills in with screenshots and retries video", async () => {
  let streamOK = false;
  const {calls, elements, later} = androidViewer(async what => {
    if (what === "screen") return androidViewerResponse("screenshots", null, false);
    const empty = {getReader: () => ({read: async () => ({done: true})})};
    return androidViewerResponse("scrcpy", streamOK ? androidVideoBody() : empty);
  });
  for (let i = 0; i < 40; i++) await flush();
  assert.deepEqual(calls.slice(0, 3).map(call => call.what), ["stream", "stream", "stream"]);
  assert.ok(calls.some(call => call.what === "screen"));
  assert.equal(elements["#screen"].hidden, false);
  assert.equal(elements.form.hidden, true, "watch-only screenshots never show input controls");
  assert.equal(elements["#toolbar"].hidden, false, "watch-only links can save the frame");
  assert.equal(later.length, 1);
  streamOK = true;
  later.shift()();
  for (let i = 0; i < 40; i++) await flush();
  assert.equal(elements["#video"].hidden, false);
  assert.equal(elements["#screen"].hidden, true);
  assert.equal(elements["#video"].dataset.w, 720);
});

const androidPointer = (x, y, pointerId = 7, isPrimary = true) =>
  ({button: 0, pointerId, clientX: x, clientY: y, isPrimary});

test("the scrcpy viewer orders touch events, coalesces moves and exposes the toolbar", async () => {
  const {calls, elements, keys, advance, sample, downloads, windows, root} = androidViewer(async what => {
    return androidViewerResponse("scrcpy", what === "stream" ? androidVideoBody() : null);
  });
  await flush();
  const video = elements["#video"];
  advance(1000);
  sample();
  assert.equal(elements["#status"].textContent, "scrcpy · 1 fps");
  assert.equal(root.dataset.theme, "dark");
  assert.equal(calls[0].query.has("theme"), false);
  assert.equal(elements.form.hidden, false);
  video.fire("pointerdown", androidPointer(10, 5));
  await flush();
  assert.equal(calls.at(-1).event.action, "down", "down goes out before the finger is lifted");
  video.fire("pointermove", androidPointer(20, 10));
  video.fire("pointermove", androidPointer(30, 20));
  video.fire("pointerdown", androidPointer(15, 10, 8, false));
  video.fire("pointercancel", androidPointer(15, 10, 8, false));
  video.fire("pointerup", androidPointer(40, 30));
  keys[0].fire("click");
  keys[1].fire("click");
  keys[2].fire("click");
  elements["#rotate"].fire("click");
  elements["#text"].value = "İstanbul\n" + "😀".repeat(500);
  elements["#paste"].fire("click");
  video.fire("lostpointercapture", androidPointer(40, 30));
  elements["#screenshot"].fire("click");
  windows.keydown({key: "Tab", target: video, preventDefault() { assert.fail("Tab must reach toolbar controls"); }});
  await flush();
  const sent = calls.filter(call => call.what === "input");
  assert.ok(sent.every(call => call.query.get("v") === calls[0].query.get("v")));
  assert.deepEqual(sent.slice(0, 5).map(({event: e}) => [e.action, e.pointer_id, e.x, e.y]), [
    ["down", 7, 72, 67], ["move", 7, 216, 269], ["down", 8, 108, 134],
    ["cancel", 8, 108, 134], ["up", 7, 288, 404],
  ]);
  assert.deepEqual(sent.slice(5, 9).map(({event: e}) => e.key || e.type), ["Back", "Home", "AppSwitch", "rotate"]);
  assert.equal(sent[9].event.type, "paste");
  assert.equal(sent[9].event.text, "İstanbul\n" + "😀".repeat(500));
  assert.equal(elements["#text"].value, "");
  assert.deepEqual(downloads, [["blob:image/png", "android-screen.png"]]);
});

test("the screenrecord viewer sends legacy tap and swipe gestures over adb", async () => {
  const {calls, elements, advance} = androidViewer(async what =>
    androidViewerResponse("screenrecord", what === "stream" ? androidVideoBody() : null));
  await flush();
  const video = elements["#video"];
  video.fire("pointerdown", androidPointer(10, 10));
  advance(80);
  video.fire("pointerup", androidPointer(10, 10));
  video.fire("pointerdown", androidPointer(20, 20));
  advance(600);
  video.fire("pointerup", androidPointer(60, 50));
  await flush();
  assert.equal(elements["#status"].textContent, "screenrecord · 0 fps");
  assert.deepEqual(calls.filter(call => call.what === "input").map(call => call.event), [
    {type: "tap", x: 72, y: 134, transport: "screenrecord"},
    {type: "swipe", x1: 144, y1: 269, x2: 432, y2: 674, duration_ms: 600, transport: "screenrecord"},
  ]);
});

test("iOS versions name their build once", () => {
  const ui = {page() {}, esc: x => String(x), field: (...args) => args.join(" ")};
  vm.runInNewContext(script("simulators"), ui);
  const html = ui.runtimeField({name: "x86sim", runtimes: [{name: "iOS 27.2 (24B8117)", build: "24B8117"}, {name: "iOS 26.1", build: "23B80"}]}, true);
  assert.match(html, />iOS 27.2 \(24B8117\)<\/option>/);
  assert.match(html, />iOS 26.1 \(23B80\)<\/option>/);
});

test("old Simulators hashes redirect to Devices with session tabs and query intact", () => {
  const nodes = {".app": {}, "#auth": {}, "#nav": {}, "#tabbar": {}, "#moreTab": {}, "#meBtn": {}, "#page": {}};
  const routes = [];
  const location = {pathname: "/panel", search: "?from=bookmark", hash: "#/simulators/session%20id/info?view=history"};
  const document = {addEventListener() {}, removeEventListener() {}, querySelectorAll: () => [], querySelector: sel => nodes[sel],
    documentElement: {dataset: {}, classList: {remove() {}}}};
  const context = vm.createContext({location, document, URLSearchParams, addEventListener() {}, scrollTo() {}, setTimeout() {}, clearInterval() {},
    history: {replaceState: (_, __, href) => { location.hash = href.slice(href.indexOf("#")); }},
    record: (parts, q) => routes.push([Array.from(parts), q.toString()]),
  });
  vm.runInContext(script("core"), context);
  vm.runInContext('S.me = {perms: ["view"]}; page("devices", {title: "Devices", render: record}); route()', context);
  assert.equal(location.hash, "#/devices/session%20id/info?view=history");
  assert.deepEqual(routes, [[["session id", "info"], "view=history"]]);
  assert.match(nodes["#nav"].innerHTML, /href="#\/devices".*Devices/);
  assert.match(nodes["#tabbar"].innerHTML, /href="#\/devices".*Devices/);
});

test("caret styling leaves a visible caret only on editable text controls and keeps viewer focus surfaces", () => {
  const root = path.join(__dirname, "..");
  const read = filename => fs.readFileSync(path.join(root, filename), "utf8");
  const panel = read("panel/web/app.css");
  const android = read("backend/android_viewer/viewer.css");
  for (const [css, allowed] of [[panel, ":is(input, textarea):read-write"], [android, "textarea:read-write"]]) {
    assert.match(css, /\*\s*\{\s*caret-color:\s*transparent\s*;/);
    const visible = [...css.matchAll(/([^{}]+)\{[^{}]*caret-color:\s*(?!transparent)(\w+)\s*;/g)].map(m => m[1].trim());
    assert.deepEqual(visible, [allowed]);
  }
  const markup = ["panel/web/index.html", "backend/android_viewer/index.html", "relay/viewer/index.html"]
    .map(read).concat(fs.readdirSync(path.join(root, "panel/web/js")).map(name => script(path.basename(name, ".js"))));
  for (const source of markup) {
    assert.doesNotMatch(source, /\bcontenteditable\b|\bdesignMode\b|<(?:input|textarea)\b[^>]*\btabindex=/i);
    for (const [, tag] of source.matchAll(/<([\w-]+)\b[^>]*\btabindex=/gi)) assert.ok(["div", "canvas"].includes(tag), tag);
  }
  assert.match(read("relay/viewer/index.html"), /<canvas\b[^>]*tabindex="0"[^>]*><\/canvas>/);
  assert.match(read("relay/viewer/viewer.js"), /el\("typeText"\)\.focus\(\)/);
  assert.match(script("engines"), /id="macScreen" tabindex="0"/);
});
