"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {test} = require("node:test");
const vm = require("node:vm");

function panel(globals = {}) {
  const context = vm.createContext({
    page() {}, ic: s => s,
    esc: s => String(s ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll('"', "&quot;"),
    ...globals,
  });
  for (const file of ["engines", "simulators", "versions", "agents"]) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, "web/js", file + ".js"), "utf8"), context, {filename: file + ".js"});
  }
  return expression => vm.runInContext(expression, context);
}

test("onboarding links all unfinished steps and requires a successful app launch", async () => {
  const el = {isConnected: true};
  const backend = {
    name: "engine/test", default: true,
    health: {checked: "0001-01-01T00:00:00Z", checking: true},
    toolchain: {value: {runtimes: []}},
  };
  const data = {
    "/api/backends": [backend],
    "/api/tokens": {personal: [{}]},
    "/api/org": {members: [{}]},
    "/api/sessions": [{state: "failed"}, {state: "ready"}, {state: "ready", stats: {app: "example", crash: "SIGABRT"}}],
  };
  const run = panel({api: async p => data[p], el});
  // before the engine's first check answers, no step is listed as missing
  await run("setupStrip(el)");
  assert.match(el.innerHTML, /Checking the engines/);
  assert.doesNotMatch(el.innerHTML, /Download an iOS runtime|Install Xcode/);
  backend.health = {checked: "2026-12-12T11:00:00Z", error: "not answering"};
  await run("setupStrip(el)");
  assert.match(el.innerHTML, /1 of 6 done/);
  assert.match(el.innerHTML, /href="#\/engines\/engine%2Ftest">Check the engine host/);
  assert.match(el.innerHTML, /href="#\/versions\/engine%2Ftest">Download an iOS runtime/);
  assert.match(el.innerHTML, /href="#\/versions\/engine%2Ftest">Install Xcode/);
  assert.match(el.innerHTML, /href="#\/simulators">Run a first app/);
  assert.match(el.innerHTML, /href="#\/team">Invite your team/);
  backend.health = {checked: "2026-12-12T12:00:00Z"};
  backend.toolchain.value.runtimes.push({name: "tvOS 27.2"}, {name: "iOS 27.1", note: "not available"});
  await run("setupStrip(el)");
  assert.match(el.innerHTML, /2 of 6 done/);
  assert.match(el.innerHTML, /Download an iOS runtime/);
  backend.toolchain.value.runtimes.push({name: "iOS 27.2"});
  backend.toolchain.value.sdk_ready = true;
  data["/api/sessions"].push({state: "closed", stats: {app_launched: true}});
  data["/api/org"].members.push({});
  await run("setupStrip(el)");
  assert.equal(el.innerHTML, "");
});

test("engine setup shows host-side instructions and source builds require the SDK", async () => {
  const el = {dataset: {}};
  const overview = {
    health: {ok: false},
    toolchain: {problems: [{name: "iOS SDK", status: "missing"}, {name: "Screen recording", status: "missing"}]},
    setup_url: "http://127.0.0.1:7380/",
    setup_forward: "ssh -L 7380:127.0.0.1:7380 <engine-host>",
  };
  let rendered;
  const run = panel({
    el, api: async p => p.endsWith("/overview") ? overview : {},
    $: () => null, $$: () => [], R: () => 1, tag: s => s,
    every: (_, render) => { rendered = render(); },
  });
  run('engOverview("x86sim", {}, el)');
  await rendered;
  assert.match(el.innerHTML, /iOS SDK<\/b> · from your Xcode: every simulator needs its parts/);
  assert.match(el.innerHTML, /Screen recording<\/b> · missing/);
  assert.match(el.innerHTML, /http:\/\/127\.0\.0\.1:7380\//);
  assert.match(el.innerHTML, /ssh -L 7380:127.0.0.1:7380 &lt;engine-host>/);
  assert.match(el.innerHTML, /x86sim aot setup install-darling/);
});

test("a completed Xcode check with no version ends the checking state", () => {
  const run = panel();
  assert.equal(run("xcodeStatus({checking: true})"), "Checking…");
  assert.equal(run("xcodeStatus({checking: false, value: {}})"), "No Xcode version reported");
  assert.equal(run("xcodeStatus({error: 'unreachable'})"), "Could not read the Xcode version");
});

test("New simulator offers the installed builds and links to downloads when missing", () => {
  const run = panel({field: (label, control, hint = "") => label + control + hint});
  const choices = run('runtimeField({runtimes: [{name: "iOS 27.2", build: "24B8117"}]}, true)');
  assert.match(choices, /<select [^>]*name="runtime"/);
  assert.match(choices, /<option value="24B8117">iOS 27\.2 \(24B8117\)/);
  const ready = run('runtimeField({runtime_note: "iOS 27.2"}, true)');
  assert.match(ready, /value="iOS 27\.2" readonly/);
  assert.doesNotMatch(ready, /<select|name="runtime"/);
  const missing = run('runtimeField({name: "engine/test", runtime_missing: true}, true)');
  assert.match(missing, /Download an iOS runtime/);
  assert.match(missing, /href="#\/versions\/engine%2Ftest"/);
});

test("reselecting an interrupted Xcode upload in the same tab resumes at the server offset", async () => {
  const saved = new Map();
  const sessionStorage = {getItem: k => saved.get(k), setItem: (k, v) => saved.set(k, v), removeItem: k => saved.delete(k)};
  const file = {name: "Xcode_27.2.xip", size: 10, lastModified: 123, slice: (start, end) => [start, end]};
  const progress = [], attempts = [], hint = {}, button = {}, input = {files: [file]};
  let received = 0, starts = 0, disconnected = false;
  const globals = {
    sessionStorage, file, progress, hint, button, input, $: () => hint, setTimeout: fn => fn(),
    api: async (url, opts) => {
      if (opts?.method === "POST") {
        starts++;
        return {url: "/api/xcodes/uploads/upload-1", chunk: 4, upload: {id: "upload-1"}};
      }
      assert.equal(url, "/api/xcodes/uploads/upload-1");
      return {...file, received};
    },
    fetch: async (url, opts) => {
      assert.equal(url, "/api/xcodes/uploads/upload-1");
      if (disconnected) throw new Error("Connection lost");
      attempts.push([opts.headers["Upload-Offset"], opts.body]);
      received = opts.body[1];
      disconnected = received === 4;
      return {ok: true, status: 200, headers: {get: () => String(received)}};
    },
  };
  await assert.rejects(panel(globals)("uploadXip(file, p => progress.push(p))"), /Connection lost/);
  assert.equal(saved.size, 1);
  disconnected = false;
  const reopened = panel(globals);
  reopened('xipResumeHint(input, button, "Add", "Resume upload"); input.onchange()');
  assert.equal(button.textContent, "Resume upload");
  assert.match(hint.textContent, /earlier upload/);
  reopened("input.files = [{...file, lastModified: 456}]; input.onchange()");
  assert.equal(button.textContent, "Add");
  await reopened("uploadXip(file, p => progress.push(p))");
  assert.deepEqual(attempts, [["0", [0, 4]], ["4", [4, 10]]]);
  assert.equal(starts, 1);
  assert.equal(progress.at(-1), 1);
  assert.equal(saved.size, 0);
});

test("blocked sessionStorage still permits an Xcode upload", async () => {
  const blocked = () => { throw new Error("storage unavailable"); };
  let puts = 0;
  const run = panel({
    sessionStorage: {getItem: blocked, setItem: blocked, removeItem: blocked},
    api: async () => ({url: "/api/xcodes/uploads/new", upload: {id: "new"}}),
    fetch: async () => { puts++; return {ok: true, status: 200, headers: {get: () => "5"}}; },
  });
  await run('uploadXip({name: "Xcode_27.2.xip", size: 5, slice() {}}, () => {})');
  assert.equal(puts, 1);
});

test("Codex setup uses the issued token in Bash and PowerShell", () => {
  const run = panel();
  const setup = run('CLIENTS.find(c => c[0] === "codex")[2]("http://panel.test/mcp", "issued-token")');
  assert.match(setup, /^export GRAFTDECK_TOKEN=issued-token$/m);
  assert.match(setup, /^\$env:GRAFTDECK_TOKEN = "issued-token"$/m);
});
