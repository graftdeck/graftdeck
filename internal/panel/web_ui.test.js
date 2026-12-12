"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));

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
