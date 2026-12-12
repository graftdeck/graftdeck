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
  for (const file of ["engines", "simulators", "versions", "agents", "apps"]) {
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
  assert.match(missing, /href="#\/versions\/engine%2Ftest">Open Platforms › iOS/);
});

test("New simulator follows inspected apps while keeping a manual engine choice for the current item", async () => {
  const elements = Object.fromEntries(["src", "app", "project", "git", "git_ref", "file", "backend", "device"].map(name => [name, {value: ""}]));
  Object.assign(elements.src, {value: "lib"});
  Object.assign(elements.app, {value: "apk", selectedOptions: [{dataset: {plat: "android", kind: "app"}}]});
  Object.assign(elements.backend, {value: "x86sim"});
  Object.assign(elements.file, {files: []});
  Object.defineProperty(elements.device, "innerHTML", {set(html) {
    this.value = html.match(/<option selected>([^<]+)/)?.[1] || html.match(/<option[^>]*>([^<]+)/)?.[1] || "";
  }});
  const form = {elements, isConnected: true}, radio = {}, hint = {}, banner = {}, warning = {}, runtime = {}, preparing = {}, target = {};
  const nodes = {form, "#nsRuntime": runtime, "#nsReady": hint, "#nsDev": banner, "#nsDev span": warning, "#nsPreparing": preparing, "#nsTarget": target};
  const options = {
    backends: [
      {name: "x86sim", default: true, default_device: "iPhone 17 Pro", models: ["iPhone 17 Pro", "iPhone 17"],
        preparing: {state: "running", chunks_done: 330, chunks_total: 597},
        pool: {size: 2, ready: 1, model: "iPhone 17 Pro", runtime: "iOS 27.2"}},
      {name: "android", default_device: "Phone"}, {name: "xnulinux", default_device: "iPhone 17"},
    ],
    projects: ["Weather", "Unknown"], sources: [{id: "server"}, {id: "git"}],
  };
  let gitProbes = 0, submit, sessionBody, poll;
  const run = panel({AbortController, go() {}, R: () => 10, conn: assert.ifError, setTimeout: fn => { poll = fn; },
    formDialog: options => { submit = options.submit; return {el: {}, close() {}}; }, $: s => nodes[s],
    $$: s => s === "[name=src]" ? [radio] : [], field: (_label, control) => control, choices: () => "", can: () => false,
    fval: (f, name) => f.elements[name]?.value || "",
    api: async (path, request) => {
      if (path === "/api/options") return structuredClone(options);
      if (path === "/api/apps") return {apps: [{id: "apk", kind: "app", platform: "android"}]};
      if (path === "/api/states") return {states: [{id: "ready-device", title: "Signed <in>", model: "iPhone 17 Pro", ios_version: "27.2"}]};
      if (path === "/api/sessions") {
        sessionBody = request.body;
        return {session_id: "session"};
      }
      assert.equal(path, "/api/apps/platform");
      if (request.body.git) { gitProbes++; return {platform: "android"}; }
      return {platform: request.body.project === "Weather" ? "ios" : ""};
    },
  });
  await run("newSimulator()");
  assert.equal(elements.backend.value, "android");
  assert.equal(elements.device.value, "Phone");
  assert.equal(hint.hidden, true);
  assert.equal(preparing.hidden, true);
  assert.match(form.innerHTML, /name="device" aria-describedby="nsReady"><\/select><div class="hint" id="nsReady"/);
  assert.match(form.innerHTML, /id="nsPreparing" role="status" hidden/);

  elements.src.value = "server";
  elements.project.value = "Weather";
  await radio.onchange().pending;
  assert.equal(elements.backend.value, "x86sim");
  assert.equal(elements.device.value, "iPhone 17 Pro");
  assert.equal(hint.hidden, false);
  assert.equal(hint.textContent, "A ready device is waiting: it opens in seconds.");
  assert.equal(preparing.hidden, false);
  assert.equal(preparing.textContent, "iOS is still being prepared on this engine (330 of 597 parts). Devices are slow until it finishes.");
  elements.device.value = "iPhone 17";
  elements.device.onchange();
  assert.equal(hint.hidden, true);

  elements.src.value = "git";
  elements.git.value = "https://git.example.test/Phone.git";
  await radio.onchange().pending;
  assert.equal(elements.backend.value, "x86sim");
  elements.backend.value = "xnulinux";
  elements.backend.onchange();
  assert.equal(preparing.hidden, true);
  elements.git.value = "https://git.example.test/AnotherPhone.git";
  elements.git_ref.value = "main";
  await elements.git.onchange().pending;
  assert.equal(elements.backend.value, "xnulinux");
  assert.equal(warning.textContent, "");
  await submit(form);
  assert.equal(sessionBody.backend, "xnulinux");
  assert.equal(sessionBody.git, elements.git.value);
  assert.equal(sessionBody.git_ref, "main");
  assert.equal(gitProbes, 0);
  elements.src.value = "server";
  elements.project.value = "Unknown";
  await radio.onchange().pending;
  assert.equal(elements.backend.value, "xnulinux");

  elements.src.value = "upload";
  elements.file.files = [{name: "Weather.ipa"}];
  radio.onchange();
  assert.equal(elements.backend.value, "x86sim");
  assert.equal(hint.hidden, false);
  options.backends[0].preparing = {state: "running", chunks_done: 0, chunks_total: 0};
  await poll();
  assert.equal(preparing.textContent, "iOS is still being prepared on this engine. Devices are slow until it finishes.");
  delete options.backends[0].preparing;
  await poll();
  assert.equal(preparing.hidden, true);
  assert.equal(preparing.textContent, "");
  elements.file.files = [{name: "Phone.apk"}];
  elements.file.onchange();
  assert.equal(elements.backend.value, "android");
  assert.equal(hint.hidden, true);
  assert.equal(run('readyDeviceHint({pool: {ready: 0, model: "Phone"}}, "Phone", "")'), "");
  assert.match(form.innerHTML, /Signed &lt;in> · iPhone 17 Pro · iOS 27\.2/);
  elements.src.value = "saved";
  elements.state = {value: "ready-device"};
  radio.onchange();
  assert.equal(target.hidden, true);
  await submit(form);
  assert.deepEqual({...sessionBody}, {state: "ready-device", run: false});
});

test("app upload returns the reused library ID even if the final response is lost", async () => {
  for (const lost of [false, true]) {
    const file = {name: "Weather.zip", size: 4, slice: () => "data"};
    const result = {id: "existing-app", done: true, received: 4};
    const run = panel({file, setTimeout: fn => fn(),
      api: async (url, opts) => {
        if (opts?.method === "POST") return {url: "/api/uploads/duplicate", upload: {id: "duplicate"}};
        assert.equal(url, "/api/uploads/duplicate");
        return result;
      },
      fetch: async () => {
        if (lost) throw new Error("Connection lost");
        return {ok: true, headers: {get: () => "4"}, json: async () => result};
      },
    });
    assert.equal(await run("uploadFile(file)"), "existing-app");
  }
});

test("Apps shows saved state details to viewers without offering changes", async () => {
  const pages = {}, nodes = {"#page": {}, "#apStates": {}};
  const run = panel({
    page: (key, def) => { pages[key] = def; }, $: s => nodes[s], $$: () => [],
    can: perm => perm === "view", phead: s => s, skel: () => "", dt: s => s, bytes: n => n + " B",
    api: async url => {
      assert.equal(url, "/api/states");
      return {states: [{id: "example", title: "Signed <in>", model: "iPhone 17 Pro", ios_version: "27.2",
        size_bytes: 1048576, saved_by: "Ada", saved_at: "2026-12-12"}]};
    },
  });
  assert.equal(pages.apps.perm, "view");
  await pages.apps.render();
  assert.match(nodes["#apStates"].innerHTML, /Signed &lt;in>.*iPhone 17 Pro · iOS 27\.2 · 1048576 B · Ada · 2026-12-12/s);
  assert.doesNotMatch(nodes["#apStates"].innerHTML, /<button/);
});

test("engine pool line shows readiness and shows disabled settings only to admins", () => {
  const context = {admin: true};
  const run = panel({can: () => context.admin});
  assert.equal(run('poolLine("x86sim", {pool: {ready: 1, size: 2, model: "iPhone 17 Pro", runtime: "iOS 27.2", filling: 1, leased: 1, note: "Need <memory>"}})'),
    "1 of 2 ready · iPhone 17 Pro · iOS 27.2 · 1 filling · 1 leased · Need &lt;memory>");
  assert.match(run('poolLine("android", {pool_off: true})'), /Off · <code>backend.android.pool.size<\/code>/);
  assert.equal(run('poolLine("xnulinux", {})'), "");
  context.admin = false;
  assert.equal(run('poolLine("android", {pool_off: true})'), "");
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

test("session Tests pane runs tests and escapes failures while keeping artifacts readable", async () => {
  const doc = {
    state: {can_drive: true, session: {state: "ready", backend: "x86sim"}},
    button: {}, form: {}, display: {isConnected: true}, el: {},
    log: {appendChild() {}}, pre: {},
  };
  const nodes = {
    "#testsForm": doc.form, "#testsResult": doc.display, "#testsLog": doc.log,
    button: doc.button, pre: doc.pre,
  };
  let poll, starts = 0;
  const run = panel({
    doc, $: selector => nodes[selector], R: () => 1, dur: ms => ms + " ms",
    setInterval: fn => { poll = fn; }, S: {}, toast: e => assert.fail(e),
    document: {createElement: () => ({})},
    FormData: class extends Map { constructor() { super([["scheme", "CI Tests"]]); } },
    api: async (url, req) => {
      assert.equal(url, "/api/sessions/session-1/test");
      if (req) {
        starts++;
        assert.equal(req.method, "POST");
        assert.equal(req.body.scheme, "CI Tests");
        return {id: "j1-1", state: "running"};
      }
      if (!starts) return {result: null, job: null};
      return {job: {id: "j1-1", state: "done", log: ["raw <log>"]}, result: {
        id: "test-1", passed: 1, failed: 1, skipped: 0, duration_ms: 21, junit: "junit.xml",
        failures: [{class: "Login", test: "testAlert", message: "<img src=x>", file: "Login.swift", line: 42}],
        screenshots: ["screenshot-1.png"],
      }};
    },
  });
  run('paneTests("session-1", () => doc.state, doc.el)');
  await poll();
  assert.match(doc.el.innerHTML, /Run tests/);
  assert.match(doc.display.innerHTML, /No test runs yet/);
  await doc.form.onsubmit({preventDefault() {}});
  assert.equal(starts, 1);
  assert.match(doc.display.innerHTML, /1 passed · 1 failed · 0 skipped/);
  assert.match(doc.display.innerHTML, /Login.swift:42/);
  assert.match(doc.display.innerHTML, /&lt;img src=x>/);
  assert.doesNotMatch(doc.display.innerHTML, /<img src=x>/);
  assert.match(doc.display.innerHTML, /href="\/api\/sessions\/session-1\/test\/test-1\/junit.xml"/);
  assert.equal(doc.pre.textContent, "raw <log>");
  doc.state.session.state = "closed";
  await poll();
  assert.equal(doc.form.hidden, true);
  assert.match(doc.display.innerHTML, /Screenshot 1/);
});
