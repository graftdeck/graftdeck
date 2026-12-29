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
  const imageButtons = {};
  nodes["#vAndroid"].querySelectorAll = sel => sel === "[data-image-package]" ?
    [...nodes["#vAndroid"].innerHTML.matchAll(/data-image-package="([^"]+)" data-image-action="([^"]+)"/g)].map(([, imagePackage, imageAction]) =>
      imageButtons[imagePackage] = {dataset: {imagePackage, imageAction}}) : [];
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
  ui.confirmDialog = opts => {
    const yes = {};
    queueMicrotask(() => yes.onclick());
    return {el: {querySelector: () => yes}, close: opts.onClose};
  };
  vm.runInContext("api = async (url, opts) => request(url, opts); every = (_, fn) => recordUpdate(fn); toast = () => {}; openDialog = confirmDialog;", ui);
  return {nodes, calls, updates, imageButtons, async render(engine) {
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

test("Platforms lists Emulator images and runs install and remove jobs", async () => {
  const build = "system-images;android-36;google_apis_playstore;x86_64";
  const other = "system-images;android-34;google_apis;x86_64";
  const next = "system-images;android-35;google_apis_playstore;x86_64";
  const sdk = "sdkmanager --sdk_root='/home/test/Android SDK'";
  const images = "/api/engines/android/images";
  const catalogue = {supported: true, default: build, installed: [
    {build, label: "Android 16 (API 36) · Google Play"}, {build: other, label: "Android 14 (API 34) · Google APIs"},
  ], available: {value: [{build: next, label: "Android 15 (API 35) · Google Play"}, {build, label: "Already installed"}]}};
  const {nodes, calls, imageButtons, render} = platformsPage([{backend: "android"}], {
    "/api/jobs": [],
    [images]: catalogue,
    [`${images}/${encodeURIComponent(next)}/install`]: {id: "android-install", title: "Install image"},
    [`${images}/${encodeURIComponent(other)}/remove`]: {id: "android-remove", title: "Remove image"},
    "/api/jobs/android-install": {state: "done"},
    "/api/jobs/android-remove": {state: "done"},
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
  assert.match(html, /Installed Android images[\s\S]*Android 16 \(API 36\) · Google Play[\s\S]*>Default<[\s\S]*Android 14 \(API 34\) · Google APIs[\s\S]*>Remove</);
  assert.match(html, /Available Android images[\s\S]*Android 15 \(API 35\) · Google Play[\s\S]*>Install</);
  assert.match(html, /https:\/\/developer.android.com\/studio\/terms/);
  assert.doesNotMatch(html, /Xcode|Fetch or update|Already installed/);
  assert.equal(imageButtons[build], undefined);
  assert.ok(calls.every(call => call.startsWith("GET ")));
  catalogue.installed.push(catalogue.available.value[0]);
  await imageButtons[next].onclick();
  assert.ok(calls.includes(`POST ${images}/${encodeURIComponent(next)}/install`));
  assert.ok(calls.includes("GET /api/jobs/android-install"));
  assert.equal(imageButtons[next].dataset.imageAction, "remove");
  catalogue.installed.splice(1, 1);
  await imageButtons[other].onclick();
  assert.ok(calls.includes(`POST ${images}/${encodeURIComponent(other)}/remove`));
  assert.ok(calls.includes("GET /api/jobs/android-remove"));
  assert.doesNotMatch(nodes["#vAndroid"].innerHTML, /Android 14 \(API 34\)/);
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
  vm.runInNewContext(script("inspector"), ui);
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

test("the device page updates capacity queue positions and clears them on failure", async () => {
  const response = {session: {state: "preparing", backend: "android", device: "Phone"}, caps: {}};
  const nodes = Object.fromEntries(["page", "simHead", "simPreparing", "simStage", "simUnmax", "simPane"].map(id => ["#" + id, {}]));
  nodes["#page"].addEventListener = () => {};
  const ui = {
    document: {}, S: {timers: []}, page() {}, onLeave() {}, $: sel => nodes[sel], $$: () => [],
    esc: x => String(x ?? ""), ic: String, chip: String, tag: String, ago: String, dt: () => "", can: () => false,
    conn: assert.ifError, R: () => 1, setInterval: fn => fn,
    api: async () => structuredClone(response),
  };
  vm.runInNewContext(script("simulators"), ui);
  vm.runInNewContext(script("inspector"), ui);
  await ui.simOne("one", "info");
  const notice = nodes["#simPreparing"], [refresh] = ui.S.timers;
  assert.equal(notice.hidden, true);
  response.preparing = {waiting: {for: "android device", ahead: 2}};
  await refresh();
  assert.equal(notice.textContent, "Waiting for a free Android device · 2 ahead");
  response.preparing.waiting.ahead = 0;
  await refresh();
  assert.equal(notice.textContent, "Waiting for a free Android device · 0 ahead");
  response.preparing = {waiting: {for: "iphone", reason: "x86sim queue"}};
  await refresh();
  assert.equal(notice.textContent, "Waiting for a free iPhone · x86sim queue");
  delete response.preparing;
  response.session.state = "failed";
  response.session.reason = "Timed out waiting for room";
  await refresh();
  assert.equal(notice.hidden, true);
  assert.match(nodes["#simStage"].innerHTML, /Timed out waiting for room/);
});

test("a person takes the device over on its page and hands it back", async () => {
  const response = {session: {state: "ready", backend: "x86sim", device: "iPhone"}, can_drive: true, caps: {}};
  const nodes = Object.fromEntries(["page", "simHead", "simPreparing", "simStage", "simUnmax", "simPane", "aControl"].map(id => ["#" + id, {}]));
  nodes["#page"].addEventListener = () => {};
  const calls = [], questions = [];
  let answer = false;
  const ui = {
    document: {}, S: {timers: []}, page() {}, onLeave() {}, $: sel => nodes[sel], $$: () => [], every() {},
    esc: x => String(x ?? "").replaceAll("<", "&lt;"), ic: String, chip: String, tag: x => `[${x}]`, ago: String, dt: () => "", tm: String, can: () => false,
    conn: assert.ifError, R: () => 1, setInterval: fn => fn, toast() {},
    ask: async (...q) => { questions.push(q.join(" ")); return answer; },
    api: async (path, opts) => { if (opts) calls.push(`${opts.method} ${path}`); return structuredClone(response); },
  };
  vm.runInNewContext(script("simulators"), ui);
  vm.runInNewContext(script("inspector"), ui);
  await ui.simOne("a b/1", "info");
  const [refresh] = ui.S.timers, head = () => nodes["#simHead"].innerHTML;
  assert.match(head(), /id="aControl"[^>]*>user<span class="lbl">Take over</);
  assert.doesNotMatch(head(), /class="banner"/);
  await nodes["#aControl"].onclick();
  assert.deepEqual(calls, ["POST /api/sessions/a%20b%2F1/control"]);
  Object.assign(response, {control_mine: true});
  response.session.control = {name: "sam@example.com", until: "18:20"};
  await refresh();
  assert.match(head(), /Hand back</);
  assert.match(head(), /<b>You have this device until 18:20\.<\/b> Agents can look but not act/);
  await nodes["#aControl"].onclick();
  assert.equal(calls.at(-1), "DELETE /api/sessions/a%20b%2F1/control");
  assert.equal(questions.length, 0, "one's own hold ends without a question");
  response.control_mine = false;
  response.session.control = {name: "<Kim>", until: "18:40"};
  await refresh();
  assert.match(head(), /&lt;Kim> has this device until 18:40/);
  const before = calls.length;
  await nodes["#aControl"].onclick();
  assert.equal(calls.length, before, "someone else's hold stays when the question is declined");
  answer = true;
  await nodes["#aControl"].onclick();
  assert.equal(calls.length, before + 1);
  response.can_drive = false;
  await refresh();
  assert.doesNotMatch(head(), /id="aControl"/);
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
  vm.runInNewContext(script("inspector"), ui);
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
  vm.runInNewContext(script("inspector"), ui);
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
  vm.runInNewContext(script("inspector"), ui);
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
  assert.doesNotMatch(model, /<select|name="runtime"/);
  assert.doesNotMatch(model, /iOS/);
  // with the image ready, the field names its release and says every Android device runs that one image
  const ready = ui.runtimeField({...android, runtime_missing: false, runtime_note: "Android 17 · security patch 2026-12-05"}, true);
  assert.match(ready, /value="Android 17 · security patch 2026-12-05"/);
  assert.match(ready, /Every Android device runs this one image/);
  // where another version comes from: an admin gets the engine page, everyone the guide
  assert.match(ready, /href="#\/engines\/android">Switch the Android engine/);
  assert.match(ready, /href="#\/docs\/android">/);
  const member = ui.runtimeField({...android, runtime_missing: false, runtime_note: "Android 17"}, false);
  assert.doesNotMatch(member, /#\/engines/);
  assert.match(member, /href="#\/docs\/android">/);
  const ios = {name: "x86sim", runtimes: [{name: "iOS 27.2 (24B8117)", build: "24B8117"}]};
  assert.match(ui.runtimeField(ios, true), /href="#\/versions\/x86sim">Add an iOS version<\/a> · <a href="#\/docs\/ios-versions">Which iOS versions work<\/a>/);
  const iosMember = ui.runtimeField(ios, false);
  assert.doesNotMatch(iosMember, /#\/versions/);
  assert.match(iosMember, /href="#\/docs\/ios-versions">Which iOS versions work and how an admin adds one/);
});

test("Android-only onboarding links to the Android platform", async () => {
  const ui = {page() {}, esc: x => x, ic: () => "", engState: () => "failed",
    api: async path => ({
      "/api/backends": [{name: "android", default: true}], "/api/tokens": {}, "/api/org": {}, "/api/sessions": [],
    })[path]
  };
  vm.runInNewContext(script("simulators"), ui);
  vm.runInNewContext(script("inspector"), ui);
  const el = {isConnected: true};
  await ui.setupStrip(el);
  assert.match(el.innerHTML, /href="#\/versions\/android">Set up the Android image/);
  assert.doesNotMatch(el.innerHTML, /Xcode|iOS/);
});

const androidUnit = new Uint8Array([0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x29, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88]);

function androidViewer(fetch, hasVideo = true, extra = {}) {
  const el = () => {
    const listeners = {};
    return {hidden: true, dataset: {}, value: "", naturalWidth: 720, naturalHeight: 1348,
      addEventListener: (name, fn) => listeners[name] = fn,
      fire: (name, e = {}) => listeners[name](e), setPointerCapture() {}, setAttribute(k, v) { this[k] = v; },
      getBoundingClientRect: () => ({left: 0, top: 0, width: 100, height: 100}),
      querySelectorAll: () => []};
  };
  const keys = ["Back", "Home", "AppSwitch"].map(key => Object.assign(el(), {dataset: {key}}));
  const elements = Object.fromEntries(["#screen", "#video", "#status", "#toolbar", "#screenshot", "#sound", "#rotate", "#paste", "#text", "form"].map(q => [q, el()]));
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
  Object.assign(system, extra);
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
  vm.runInNewContext(script("inspector"), ui);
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

function buttonsByAttr(html, attr) {
  const out = [];
  const re = new RegExp(`<button[^>]*\\bdata-${attr}="([^"]*)"[^>]*>`, "g");
  for (const m of String(html || "").matchAll(re)) {
    const dataset = {};
    for (const [, k, v] of m[0].matchAll(/\bdata-([a-z0-9-]+)="([^"]*)"/g)) {
      dataset[k.replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = v;
    }
    out.push({dataset});
  }
  return out;
}

function httpErr(message, status) {
  return Object.assign(new Error(message), {status});
}

function teamPageEnv(perms, handler) {
  const calls = [], toasts = [], asks = [], found = {};
  let confirm = true, dialog = null;
  const nodes = {
    "#meBtn": {},
    "#page": {innerHTML: ""},
    "#tmInvite": {},
    "#ciAdd": {},
    "#ciAddEmpty": {},
    "#secAdd": {},
    "#secAddEmpty": {},
  };
  nodes["#tmAct"] = {
    innerHTML: "",
    querySelector: sel => nodes["#tmAct"].innerHTML.includes(`id="${sel.slice(1)}"`) ? nodes[sel] : null,
    querySelectorAll: () => [],
  };
  nodes["#tmBody"] = {
    innerHTML: "",
    querySelector: sel => nodes["#tmBody"].innerHTML.includes(`id="${sel.slice(1)}"`) ? nodes[sel] : null,
    querySelectorAll: sel => {
      if (sel === "[data-ci-del]") return found.ciDel = buttonsByAttr(nodes["#tmBody"].innerHTML, "ci-del");
      if (sel === "[data-sec-edit]") return found.secEdit = buttonsByAttr(nodes["#tmBody"].innerHTML, "sec-edit");
      if (sel === "[data-sec-del]") return found.secDel = buttonsByAttr(nodes["#tmBody"].innerHTML, "sec-del");
      return [];
    },
  };
  const ui = {
    document: {
      addEventListener() {},
      documentElement: {dataset: {}},
      querySelector: sel => {
        if (sel === "#tmInvite") return nodes["#page"].innerHTML.includes('id="tmInvite"') ? nodes[sel] : null;
        if (sel === "#ciAdd" || sel === "#secAdd") return nodes["#tmAct"].innerHTML.includes(`id="${sel.slice(1)}"`) ? nodes[sel] : null;
        return nodes[sel] || null;
      },
      querySelectorAll: () => [],
    },
    addEventListener() {}, URLSearchParams, TextEncoder, setTimeout() {}, setInterval() {},
    request(url, opts) {
      calls.push({method: opts?.method || "GET", url, body: opts?.body ? structuredClone(opts.body) : undefined});
      return handler(opts?.method || "GET", url, opts?.body);
    },
    recordToast(msg, kind = "") { toasts.push({msg, kind}); },
    openAskDialog(opts) {
      asks.push(opts);
      const yesBtn = {};
      const d = {
        el: {querySelector: sel => sel === "[data-yes]" ? yesBtn : null},
        close() { if (opts.onClose) opts.onClose(); },
      };
      setImmediate(() => { if (confirm && yesBtn.onclick) yesBtn.onclick(); else d.close(); });
      return d;
    },
    openForm(opts) {
      dialog = {opts, closed: false, error: ""};
      return {el: {}, close() { dialog.closed = true; }};
    },
  };
  vm.createContext(ui);
  for (const name of ["core", "team"]) vm.runInContext(script(name), ui, {filename: `${name}.js`});
  vm.runInContext(
    `S.me = {org: {id: "o_1", name: "Acme"}, user: {id: "u_1"}, perms: ${JSON.stringify(perms)}};
     api = async (url, opts) => request(url, opts);
     toast = (m, k) => recordToast(m, k);
     openDialog = o => openAskDialog(o);
     formDialog = o => openForm(o);`,
    ui
  );
  return {
    nodes, calls, toasts, asks, found,
    get dialog() { return dialog; },
    setConfirm(v) { confirm = v; },
    render(tab) { return vm.runInContext(`PAGES.team.render(${JSON.stringify(tab ? [tab] : [])})`, ui); },
    async submitDialog(values) {
      const elements = Object.fromEntries(Object.entries(values).map(([k, v]) => [k, {value: v}]));
      const form = {elements};
      dialog.error = "";
      dialog.closed = false;
      try {
        if (await dialog.opts.submit(form, {close() { dialog.closed = true; }}) !== false) dialog.closed = true;
      } catch (err) {
        dialog.error = err.message || String(err);
      }
      return {form, error: dialog.error, closed: dialog.closed};
    },
  };
}

test("Team › CI sign-in shows audience, exchange URL and rules, adds/deletes rules, displays errors, and hides for non-admins", async () => {
  // non-admins do not see the tab and never call /api/org/ci-trusts
  const viewer = teamPageEnv(["view"], (method, url) => {
    assert.equal(`${method} ${url}`, "GET /api/org");
    return {org: {id: "o_1", name: "Acme"}, members: []};
  });
  await viewer.render("ci");
  assert.doesNotMatch(viewer.nodes["#page"].innerHTML, /CI sign-in|Secrets/);
  assert.ok(viewer.calls.every(c => c.url !== "/api/org/ci-trusts"));

  let postError = null;
  const rules = [
    {id: "ci_1", repository: "acme/ios-app", repository_id: "101", repository_owner_id: "202",
      ref: "refs/heads/main", environment: "staging", workflow: "acme/ios-app/.github/workflows/ci.yml@refs/heads/main",
      role: "developer", max_ttl_seconds: 10800, created: "2026-12-14T00:00:00Z"},
    {id: "ci_2", repository: "acme/android<app>", role: "viewer", max_ttl_seconds: 1800, created: "2026-12-13T00:00:00Z"},
  ];
  const admin = teamPageEnv(["view", "members", "tokens"], (method, url, body) => {
    if (method === "GET" && url === "/api/org/ci-trusts") {
      return {
        rules: structuredClone(rules),
        issuer: "https://token.actions.githubusercontent.com",
        audience: "https://deck.test",
        exchange: "https://deck.test/oauth/ci/github",
      };
    }
    if (method === "POST" && url === "/api/org/ci-trusts") {
      if (postError) throw postError;
      rules.unshift({id: "ci_3", ...body, created: "2026-12-14T01:00:00Z"});
      return {rule: rules[0], audience: "https://deck.test"};
    }
    if (method === "DELETE" && url === "/api/org/ci-trusts/ci_1") {
      const i = rules.findIndex(r => r.id === "ci_1");
      if (i >= 0) rules.splice(i, 1);
      return {ok: true, revoked_tokens: 3};
    }
    assert.fail(`unexpected API call: ${method} ${url}`);
  });

  await admin.render("ci");
  assert.match(admin.nodes["#page"].innerHTML, /href="#\/team\/ci"[^>]*aria-selected="true">CI sign-in<\/a>/);
  const body = admin.nodes["#tmBody"].innerHTML;
  assert.match(body, /data-copy="https:\/\/deck\.test"/);
  assert.match(body, /data-copy="https:\/\/deck\.test\/oauth\/ci\/github"/);
  assert.match(body, /acme\/ios-app[\s\S]*ID 101 · owner 202[\s\S]*Ref: refs\/heads\/main[\s\S]*Environment: staging[\s\S]*Workflow: acme\/ios-app\/\.github\/workflows\/ci\.yml@refs\/heads\/main[\s\S]*Developer[\s\S]*3 h/);
  assert.match(body, /acme\/android&lt;app&gt;[\s\S]*Pinned at first sign-in[\s\S]*Viewer[\s\S]*30 min/);

  // open Add rule dialog and handle 409 duplicate + 400 bad input errors
  admin.nodes["#ciAdd"].onclick();
  postError = httpErr("a rule for the same repository, ref, environment and workflow already exists", 409);
  let res = await admin.submitDialog({repository: "acme/ios-app", role: "developer", max_ttl_seconds: "10800", ref: "refs/heads/main", environment: "staging", workflow: "", repository_id: "", repository_owner_id: ""});
  assert.equal(res.closed, false);
  assert.match(res.error, /already exists/);

  postError = httpErr("repository is owner/name, as on GitHub", 400);
  res = await admin.submitDialog({repository: "bad-repo", role: "developer", max_ttl_seconds: "10800", ref: "", environment: "", workflow: "", repository_id: "", repository_owner_id: ""});
  assert.equal(res.closed, false);
  assert.match(res.error, /owner\/name/);

  // successful create sends expected payload and refreshes list
  postError = null;
  res = await admin.submitDialog({repository: "acme/new", role: "viewer", max_ttl_seconds: "3600", ref: "refs/tags/v*", environment: "", workflow: "", repository_id: "555", repository_owner_id: "666"});
  await flush();
  assert.equal(res.closed, true);
  assert.equal(res.error, "");
  assert.deepEqual(admin.calls.find(c => c.method === "POST" && c.body.repository === "acme/new"), {
    method: "POST",
    url: "/api/org/ci-trusts",
    body: {repository: "acme/new", role: "viewer", max_ttl_seconds: 3600, ref: "refs/tags/v*", repository_id: "555", repository_owner_id: "666"},
  });
  assert.match(admin.nodes["#tmBody"].innerHTML, /acme\/new/);

  // delete with cancel sends nothing; delete with confirmation revokes tokens and reports count
  const delBtn = admin.found.ciDel.find(b => b.dataset.ciDel === "ci_1");
  admin.setConfirm(false);
  await delBtn.onclick();
  assert.ok(!admin.calls.some(c => c.method === "DELETE"));

  admin.setConfirm(true);
  await delBtn.onclick();
  await flush();
  assert.ok(admin.calls.some(c => c.method === "DELETE" && c.url === "/api/org/ci-trusts/ci_1"));
  assert.match(admin.toasts.at(-1).msg, /3 tokens revoked/);
  assert.doesNotMatch(admin.nodes["#tmBody"].innerHTML, /data-ci-del="ci_1"/);
});

test("Team › Secrets lists names only, validates and clears values, deletes with confirmation, and handles 501", async () => {
  // 501 vault unavailable
  const closed = teamPageEnv(["view", "members", "tokens"], () => {
    throw httpErr("the secrets vault is not open on this Graftdeck (see its log)", 501);
  });
  await closed.render("secrets");
  assert.match(closed.nodes["#tmBody"].innerHTML, /device_type_secret/);
  assert.match(closed.nodes["#tmBody"].innerHTML, /Secrets unavailable[\s\S]*secrets vault is not open/);
  assert.equal(closed.nodes["#tmAct"].innerHTML, "");

  // open vault: list, validate, save, clear password field, delete
  const secrets = [{name: "demo_pass", by: "user:u_1", created: "2026-12-13T00:00:00Z", updated: "2026-12-14T00:00:00Z"}];
  let putError = null;
  const admin = teamPageEnv(["view", "members", "tokens"], (method, url, body) => {
    if (method === "GET" && url === "/api/org/secrets") return {secrets: structuredClone(secrets)};
    if (method === "PUT" && url.startsWith("/api/org/secrets/")) {
      if (putError) throw putError;
      const name = decodeURIComponent(url.slice("/api/org/secrets/".length));
      const existing = secrets.find(s => s.name === name);
      if (existing) existing.updated = "2026-12-14T02:00:00Z";
      else secrets.push({name, by: "user:u_1", created: "2026-12-14T02:00:00Z", updated: "2026-12-14T02:00:00Z"});
      return {ok: true, name, replaced: !!existing};
    }
    if (method === "DELETE" && url === "/api/org/secrets/demo_pass") {
      const i = secrets.findIndex(s => s.name === "demo_pass");
      if (i >= 0) secrets.splice(i, 1);
      return {ok: true};
    }
    assert.fail(`unexpected API call: ${method} ${url}`);
  });

  await admin.render("secrets");
  assert.match(admin.nodes["#tmBody"].innerHTML, /password field with <code>device_type_secret<\/code>/);
  assert.match(admin.nodes["#tmBody"].innerHTML, /demo_pass/);

  admin.nodes["#secAdd"].onclick();
  assert.match(admin.dialog.opts.body, /name="value" type="password"/);

  // client-side validation rejects bad name and short value, clearing value field
  let res = await admin.submitDialog({name: "1invalid", value: "valid-secret-value"});
  assert.equal(res.closed, false);
  assert.match(res.error, /starts with a letter/);
  assert.equal(res.form.elements.value.value, "");
  assert.ok(!admin.calls.some(c => c.method === "PUT"));

  res = await admin.submitDialog({name: "good_name", value: "   short   "});
  assert.equal(res.closed, false);
  assert.match(res.error, /8 to 4096 bytes/);
  assert.equal(res.form.elements.value.value, "");
  assert.ok(!admin.calls.some(c => c.method === "PUT"));

  // valid PUT sends value, clears input, and never leaks value to toast or DOM
  const secretValue = "s3cr3t-password-value";
  res = await admin.submitDialog({name: "api.token-1", value: secretValue});
  await flush();
  assert.equal(res.closed, true);
  assert.equal(res.form.elements.value.value, "");
  assert.deepEqual(admin.calls.find(c => c.method === "PUT"), {
    method: "PUT",
    url: "/api/org/secrets/api.token-1",
    body: {value: secretValue},
  });
  assert.ok(admin.toasts.every(t => !t.msg.includes(secretValue)));
  assert.ok(!admin.nodes["#tmBody"].innerHTML.includes(secretValue));
  assert.match(admin.nodes["#tmBody"].innerHTML, /api\.token-1/);

  // Replace button pre-fills name and clears value even on server error
  admin.found.secEdit.find(b => b.dataset.secEdit === "demo_pass").onclick();
  assert.match(admin.dialog.opts.body, /name="name" value="demo_pass"/);
  putError = httpErr("the secrets vault is not open on this Graftdeck", 501);
  res = await admin.submitDialog({name: "demo_pass", value: "another-secret-val"});
  assert.equal(res.closed, false);
  assert.match(res.error, /secrets vault is not open/);
  assert.equal(res.form.elements.value.value, "");
  putError = null;

  // Delete with confirmation
  await admin.found.secDel.find(b => b.dataset.secDel === "demo_pass").onclick();
  await flush();
  assert.ok(admin.calls.some(c => c.method === "DELETE" && c.url === "/api/org/secrets/demo_pass"));
  assert.doesNotMatch(admin.nodes["#tmBody"].innerHTML, /data-sec-del="demo_pass"/);
});

function macTabEnv(perms, handler) {
  const calls = [], toasts = [], asks = [];
  let confirm = true;
  const el = {innerHTML: ""};
  const nodes = {
    "#meBtn": {},
    "#macGrid": {style: {}},
    "#macWrap": {classList: {contains: () => false}, addEventListener() {}},
    "#macMax": {},
    "#macStop": {disabled: false},
    "#macErr": {hidden: true, innerHTML: ""},
    "#macScreen": {},
    "#macImg": {},
    "#macHint": {textContent: ""},
    "#macSt": {innerHTML: ""},
  };
  const ui = {
    innerWidth: 1200,
    document: {
      visibilityState: "visible",
      addEventListener() {},
      documentElement: {dataset: {}},
      querySelector: sel => sel === "#macStop" ? (el.innerHTML.includes('id="macStop"') ? nodes[sel] : null) : (nodes[sel] || null),
      querySelectorAll: () => [],
    },
    addEventListener() {}, URLSearchParams, setTimeout() {}, clearTimeout() {}, setInterval() {},
    request(url, opts) {
      calls.push({method: opts?.method || "GET", url, body: opts?.body ? structuredClone(opts.body) : undefined});
      return handler(opts?.method || "GET", url, opts?.body);
    },
    recordToast(msg, kind = "") { toasts.push({msg, kind}); },
    openAskDialog(opts) {
      asks.push(opts);
      const yesBtn = {};
      const d = {
        el: {querySelector: sel => sel === "[data-yes]" ? yesBtn : null},
        close() { if (opts.onClose) opts.onClose(); },
      };
      setImmediate(() => { if (confirm && yesBtn.onclick) yesBtn.onclick(); else d.close(); });
      return d;
    },
  };
  vm.createContext(ui);
  for (const name of ["core", "engines"]) vm.runInContext(script(name), ui, {filename: `${name}.js`});
  vm.runInContext(
    `S.me = {perms: ${JSON.stringify(perms)}};
     api = async (url, opts) => request(url, opts);
     toast = (m, k) => recordToast(m, k);
     openDialog = o => openAskDialog(o);
     every = () => {};`,
    ui
  );
  return {
    el, nodes, calls, toasts, asks, ui,
    setConfirm(v) { confirm = v; },
    render(name, backend) { return ui.engMac(name, backend, el); },
  };
}

test("Engines › xnulinux macOS tab offers Stop macOS, posts /hosted/stop, and shows 400 and 409 server errors", async () => {
  let stopOutcome = () => ({stopped: true});
  const env = macTabEnv(["instance"], (method, url) => {
    if (method === "GET" && url === "/api/backends/xnulinux/hosted") return {screen: true, frame: false, input: false};
    if (method === "POST" && url === "/api/backends/xnulinux/hosted/stop") return stopOutcome();
    assert.fail(`unexpected API call: ${method} ${url}`);
  });

  // visibility rules for host_mode / stop capability / permissions
  assert.equal(env.ui.canStopHosted("xnulinux", {name: "xnulinux"}, {screen: true}), true);
  assert.equal(env.ui.canStopHosted("xnulinux", {name: "xnulinux", host_mode: "vmapple"}, {}), true);
  assert.equal(env.ui.canStopHosted("xnulinux", {name: "xnulinux", host_mode: "xnu"}, {}), false);
  assert.equal(env.ui.canStopHosted("xnulinux", {name: "xnulinux"}, {host_mode: "xnu"}), false);
  assert.equal(env.ui.canStopHosted("other", {name: "other"}, {}), false);

  await env.render("xnulinux", {name: "xnulinux", caps: {hosted: true}});
  assert.match(env.el.innerHTML, /id="macStop"[^>]*>.*Stop macOS<\/button>/);

  // cancelling confirmation sends no POST
  env.setConfirm(false);
  await env.nodes["#macStop"].onclick();
  assert.ok(!env.calls.some(c => c.method === "POST"));

  // 400 while sessions are open shows server's error text
  env.setConfirm(true);
  stopOutcome = () => { throw httpErr("close the 2 open xnulinux session(s) first: their simulators run in the hosted system", 400); };
  await env.nodes["#macStop"].onclick();
  assert.deepEqual(env.calls.at(-1), {method: "POST", url: "/api/backends/xnulinux/hosted/stop", body: undefined});
  assert.equal(env.nodes["#macStop"].disabled, false);
  assert.equal(env.nodes["#macErr"].hidden, false);
  assert.match(env.nodes["#macErr"].innerHTML, /close the 2 open xnulinux session\(s\) first/);
  assert.equal(env.toasts.at(-1).kind, "bad");

  // 409 while a stop runs shows server's error text
  stopOutcome = () => { throw httpErr("xnulinux is already stopping its hosted macOS", 409); };
  await env.nodes["#macStop"].onclick();
  assert.equal(env.nodes["#macErr"].hidden, false);
  assert.match(env.nodes["#macErr"].innerHTML, /already stopping its hosted macOS/);
  assert.equal(env.toasts.at(-1).kind, "bad");

  // 200 clears previous error and confirms stop
  stopOutcome = () => ({stopped: true});
  await env.nodes["#macStop"].onclick();
  assert.equal(env.nodes["#macErr"].hidden, true);
  assert.equal(env.toasts.at(-1).msg, "macOS stopped");

  // hidden when host_mode is xnu or caller lacks instance admin permission
  const xnuOnly = macTabEnv(["instance"], () => ({screen: true, host_mode: "xnu"}));
  await xnuOnly.render("xnulinux", {name: "xnulinux", caps: {hosted: true}});
  assert.doesNotMatch(xnuOnly.el.innerHTML, /id="macStop"/);

  const nonAdmin = macTabEnv(["view"], () => ({screen: true, host_mode: "vmapple"}));
  await nonAdmin.render("xnulinux", {name: "xnulinux", caps: {hosted: true}});
  assert.doesNotMatch(nonAdmin.el.innerHTML, /id="macStop"/);
});

// the device's sound over scrcpy: frames of a kind byte, a 4-byte length and the payload (0: OpusHead, 1: a packet)
function androidAudioBody(frames, keepOpen = true) {
  const parts = [];
  for (const [kind, payload] of frames) {
    const f = new Uint8Array(5 + payload.length);
    f[0] = kind;
    new DataView(f.buffer).setUint32(1, payload.length);
    f.set(payload, 5);
    parts.push(f.slice(0, 3), f.slice(3)); // a frame split over two reads
  }
  return {getReader: () => ({read: async () => {
    if (parts.length) return {value: parts.shift(), done: false};
    if (!keepOpen) return {done: true};
    return new Promise(() => {});
  }})};
}

test("an Android viewer on scrcpy plays the device's sound when Sound is turned on, and stops it", async () => {
  const opusHead = new Uint8Array([79, 112, 117, 115, 72, 101, 97, 100, 1, 2]);
  const configs = [], decoded = [], starts = [], closed = [];
  const audio = {
    AudioDecoder: class {
      constructor(o) { this.o = o; this.state = "unconfigured"; }
      configure(cfg) { this.state = "configured"; configs.push(cfg); }
      decode(chunk) { decoded.push(chunk); this.o.output({numberOfFrames: 960, numberOfChannels: 2, sampleRate: 48000, copyTo() {}, close() {}}); }
      close() { this.state = "closed"; }
    },
    EncodedAudioChunk: class { constructor(o) { Object.assign(this, o); } },
    AudioContext: class {
      constructor(o) { this.o = o; this.currentTime = 1; this.destination = {}; }
      createBuffer() { return {copyToChannel() {}}; }
      createBufferSource() { return {connect() {}, start: t => starts.push(t)}; }
      close() { closed.push(true); return Promise.resolve(); }
    },
    DataView,
  };
  let audioAnswer;
  const {calls, elements} = androidViewer(async (what, opts) => {
    if (what === "audio") { audioAnswer = opts; return {ok: true, status: 200, body: androidAudioBody([[0, opusHead], [1, new Uint8Array([1, 2, 3])]])}; }
    return androidViewerResponse("scrcpy", what === "stream" ? androidVideoBody() : null, false);
  }, true, audio);
  await flush();
  const sound = elements["#sound"];
  assert.equal(sound.hidden, false, "scrcpy offers Sound, a watch link too");
  sound.fire("click");
  for (let i = 0; i < 20; i++) await flush();
  const asked = calls.find(c => c.what === "audio");
  assert.equal(asked.query.get("t"), "TOKEN");
  assert.equal(sound["aria-pressed"], "true");
  assert.equal(sound.textContent, "Sound off");
  assert.equal(configs.length, 1);
  assert.equal(configs[0].codec, "opus");
  assert.deepEqual([...configs[0].description], [...opusHead]);
  assert.deepEqual([...decoded[0].data], [1, 2, 3]);
  assert.equal(starts.length, 1);
  assert.ok(starts[0] > 1 && starts[0] < 1.1, "played just ahead of now");
  sound.fire("click");
  assert.equal(audioAnswer.signal.aborted, true);
  assert.equal(closed.length, 1);
  assert.equal(sound["aria-pressed"], "false");
  assert.equal(sound.textContent, "Sound on");
});

test("an Android viewer says why there is no sound", async () => {
  const audio = {AudioDecoder: class {}, EncodedAudioChunk: class {}, AudioContext: class { close() { return Promise.resolve(); } }, DataView};
  const {elements} = androidViewer(async what => {
    if (what === "audio") return {ok: false, status: 409, text: async () => "this device cannot share its sound (Android 11 or later plays it here)\n"};
    return androidViewerResponse("scrcpy", what === "stream" ? androidVideoBody() : null, false);
  }, true, audio);
  await flush();
  elements["#sound"].fire("click");
  for (let i = 0; i < 10; i++) await flush();
  assert.equal(elements["#sound"]["aria-pressed"], "false");
  assert.match(elements["#status"].textContent, /^Sound: this device cannot share its sound/);
  // without WebCodecs (a page not on HTTPS or this machine) it says what it needs and asks nothing
  const plain = androidViewer(async what => androidViewerResponse("scrcpy", what === "stream" ? androidVideoBody() : null, false));
  await flush();
  plain.elements["#sound"].fire("click");
  await flush();
  assert.match(plain.elements["#status"].textContent, /Sound needs HTTPS/);
  assert.ok(!plain.calls.some(c => c.what === "audio"));
});
