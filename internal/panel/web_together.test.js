"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");

// The page's own functions over the real helpers of core.js (esc, dur, ic).
function panel(globals = {}) {
  const context = vm.createContext({
    document: {addEventListener() {}, documentElement: {dataset: {}}, querySelector: () => ({}), querySelectorAll: () => []},
    addEventListener() {}, URLSearchParams, setTimeout() {}, setInterval() {}, ...globals});
  for (const f of ["core", "simulators", "together"]) vm.runInContext(script(f), context, {filename: f + ".js"});
  return expression => vm.runInContext(expression, context);
}

const iphone = {id: "i1", backend: "x86sim", device: "iPhone 17 Pro"}, second = {id: "i2", backend: "x86sim", device: "iPhone Air"},
  android = {id: "a1", backend: "android", device: "Phone"};

test("the page pairs an iPhone with an Android device unless the address names two", () => {
  const run = panel({list: [iphone, second, android]});
  const ids = parts => run(`togetherPair(list, ${JSON.stringify(parts)}).map(s => s.id).join()`);
  assert.equal(ids([]), "i1,a1");
  assert.equal(ids(["a1"]), "a1,i1");
  assert.equal(ids(["i2", "i1"]), "i2,i1");
  assert.equal(ids(["i2", "i2"]), "i2,a1", "one device named twice gets another beside it");
  assert.equal(ids(["gone", "i2"]), "i2,a1", "a closed device gives way");
});

const steps = [{step: 1, action: "launch", what: "launch"}, {step: 2, action: "tap", what: 'tap button "<b>Buy</b>"'}, {step: 3, action: "expect", what: "expect Thanks"}];
const passed = {session: "i1", name: "iOS", state: "passed", results: [{ok: true, ms: 900}, {ok: true, ms: 120}, {ok: true, ms: 40}]};
const failed = {session: "a1", name: "Android", state: "failed", results: [{ok: true, ms: 1400}, {ok: false, ms: 10000}],
  failed: {step: 2, error: 'button "Buy" is not on the screen <img src=x>\ne7 TextView text="<b>Sold out</b>"', before: "tapped <i>Cart</i>", screenshot: {url: "/api/sessions/a1/files/screenshots/x.png"}}};

test("the table marks the step the devices did not agree on and escapes what the app is called", () => {
  const run = panel({steps, devices: [passed, failed]});
  const html = run("togetherTable(steps, devices)");
  const rows = html.split("<tr").slice(2);
  assert.equal(rows.length, 3);
  assert.doesNotMatch(rows[0], /differs/);
  assert.match(rows[1], /class="differs"/);
  assert.match(rows[1], /120 ms[\s\S]*✗ failed/);
  assert.doesNotMatch(rows[2], /differs/, "a step one device never reached is no disagreement");
  assert.match(rows[2], /40 ms[\s\S]*–/);
  assert.doesNotMatch(html, /<b>Buy/);
});

test("a running device shows where it is, and one that has no result yet shows nothing", () => {
  const run = panel({steps, devices: [{...passed, state: "running", results: passed.results.slice(0, 1)}, null]});
  const rows = run("togetherTable(steps, devices)").split("<tr").slice(2);
  assert.match(rows[1], /class="spin"/);
  assert.doesNotMatch(rows[2], /class="spin"/);
  assert.match(run("togetherVerdict(devices, false)"), /Running on iOS…/);
});

test("the verdict names the failed device's step, its error and its screen, and offers only that device again", () => {
  const run = panel({devices: [passed, failed], both: [passed, {...passed, name: "Android"}],
    foreign: [{...failed, failed: {step: 2, error: "x", screenshot: {url: "https://elsewhere.test/x.png"}}}]});
  const html = run("togetherVerdict(devices, true)");
  assert.match(html, /Android stopped at step 2/);
  assert.match(html, /href="\/api\/sessions\/a1\/files\/screenshots\/x\.png"/);
  assert.match(html, /data-again="a1">Run again on Android/);
  assert.doesNotMatch(html, /data-again="i1"|<img src=x>|<b>Sold|<i>Cart/);
  // an engine's error can hold the whole screen: its first line shows, the rest and the step before wait under Details
  assert.match(html, /not on the screen &lt;img src=x&gt;<\/div>/);
  assert.match(html, /<details>[^]*Sold out[^]*The step before it answered:\ntapped[^]*<\/details>/);
  assert.doesNotMatch(run("togetherVerdict(devices, false)"), /data-again/, "without the script at hand nothing can run again");
  assert.match(run("togetherVerdict(both, true)"), /Passed on iOS and Android/);
  assert.doesNotMatch(run("togetherVerdict(foreign, true)"), /elsewhere/);
});

test("a test with variables asks for them, hides the secret ones, and a cancelled dialog runs nothing", async () => {
  let dialog;
  const run = panel({show: opts => { dialog = opts; }});
  run("formDialog = opts => show(opts)");
  assert.equal(JSON.stringify(await run("askVars([])")), "{}");
  const asked = run('askVars(["EMAIL", "PASSWORD"])');
  assert.match(dialog.body, /name="EMAIL" type="text"/);
  assert.match(dialog.body, /name="PASSWORD" type="password"/);
  await dialog.submit({elements: {EMAIL: {value: "a@b.test"}, PASSWORD: {value: " s3 "}}});
  dialog.onClose();
  assert.equal(JSON.stringify(await asked), JSON.stringify({EMAIL: "a@b.test", PASSWORD: " s3 "}));
  const cancelled = run('askVars(["EMAIL"])');
  dialog.onClose();
  assert.equal(await cancelled, null);
});
