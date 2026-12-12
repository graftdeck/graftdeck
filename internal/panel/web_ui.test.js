"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));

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

test("new simulator matches APKs and iOS apps to compatible engines", () => {
  const ui = {page() {}, esc: x => String(x).replaceAll("<", "&lt;"), field: (...args) => args.join(" ")};
  vm.runInNewContext(script("simulators"), ui);
  const android = {name: "android", runtime_note: "<Cuttlefish>", runtime_missing: true};
  const apple = {name: "xnulinux"};
  assert.equal(ui.simulatorPlatform("upload", null, {name: "Test.APK"}), "android");
  assert.equal(ui.simulatorPlatform("upload", null, {name: "Test.app.zip"}), "ios");
  assert.equal(ui.simulatorPlatform("lib", {dataset: {kind: "app"}}, null), "simulator");
  assert.match(ui.simulatorAppProblem(apple, "android"), /select the android engine/i);
  assert.match(ui.simulatorAppProblem(android, "ios"), /requires an APK/i);
  assert.equal(ui.simulatorAppProblem(android, "android"), "");
  assert.equal(ui.simulatorAppProblem(android, ""), "");
  const model = ui.runtimeField(android, true);
  assert.match(model, /Android image/);
  assert.match(model, /&lt;Cuttlefish>/);
  assert.match(model, /engines\/android/);
  assert.doesNotMatch(model, /iOS/);
});

test("Android-only onboarding links to the Cuttlefish image", async () => {
  const ui = {page() {}, esc: x => x, ic: () => "", engState: () => "failed",
    api: async path => ({
      "/api/backends": [{name: "android", default: true}], "/api/tokens": {}, "/api/org": {}, "/api/sessions": [],
    })[path]
  };
  vm.runInNewContext(script("simulators"), ui);
  const el = {isConnected: true};
  await ui.setupStrip(el);
  assert.match(el.innerHTML, /href="#\/engines\/android">Fetch the Android image/);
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
