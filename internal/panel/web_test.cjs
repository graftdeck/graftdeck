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
  for (const file of ["engines", "simulators", "inspector", "nfc", "versions", "agents", "apps", "docs"]) {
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
  assert.match(el.innerHTML, /href="#\/devices">Run a first app/);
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

test("the setup banner can be hidden and comes back for a new undone step", async () => {
  const store = {};
  globalThis.localStorage = {getItem: k => store[k] ?? null, setItem: (k, v) => { store[k] = String(v); }};
  let onHide;
  const el = {isConnected: true, dataset: {}, innerHTML: "", querySelector: () => ({addEventListener: (_, f) => { onHide = f; }})};
  const backend = {name: "x86sim", default: true, health: {ok: true, checked: "2026-12-12T12:00:00Z"},
    toolchain: {checked: "2026-12-12T12:00:00Z", value: {runtimes: [{name: "iOS 27.2"}], sdk_ready: true}}};
  const data = {"/api/backends": [backend], "/api/tokens": {personal: []}, "/api/org": {members: [{}]}, "/api/sessions": []};
  const run = panel({api: async p => data[p], el, localStorage: globalThis.localStorage});
  await run("setupStrip(el)");
  assert.match(el.innerHTML, /Finish setting up/);
  assert.match(el.innerHTML, /data-hide-setup/);
  onHide();
  assert.equal(el.innerHTML, "");
  await run("setupStrip(el)");
  assert.equal(el.innerHTML, "", "hidden steps stay hidden");
  data["/api/org"] = {members: []}; // a step that was done becomes undone: shown again
  data["/api/backends"] = [{...backend, health: {ok: false, checked: "2026-12-12T12:30:00Z", error: "down"}}];
  await run("setupStrip(el)");
  assert.match(el.innerHTML, /Check the engine host/);
  delete globalThis.localStorage;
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

test("New device offers the installed builds and links to downloads when missing", () => {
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

test("New device follows inspected apps while keeping a manual engine choice for the current item", async () => {
  const elements = Object.fromEntries(["src", "platform", "app", "project", "git", "git_ref", "file", "backend", "device", "own"].map(name => [name, {value: ""}]));
  const label = {};
  const radios = (name, values) => values.map(value => ({
    value, set checked(checked) { if (checked) elements[name].value = value; }, closest: () => label,
  }));
  const sourceRadios = radios("src", ["saved", "none", "lib", "server", "upload", "git"]);
  const platformRadios = radios("platform", ["ios", "android"]);
  Object.assign(elements.app, {value: "apk", selectedOptions: [{dataset: {plat: "android", kind: "app"}}]});
  Object.assign(elements.backend, {value: "x86sim"});
  Object.assign(elements.file, {files: []});
  Object.defineProperty(elements.device, "innerHTML", {set(html) {
    this.value = html.match(/<option selected>([^<]+)/)?.[1] || html.match(/<option[^>]*>([^<]+)/)?.[1] || "";
  }});
  const defaultAndroid = "system-images;android-36;google_apis_playstore;x86_64";
  const otherAndroid = "system-images;android-34;google_apis;x86_64";
  const runtime = {set innerHTML(html) {
    this.html = html;
    const first = html.match(/<select [^>]*name="runtime"[^>]*><option value="([^"]*)"/);
    if (first) elements.runtime = {value: first[1]};
    else delete elements.runtime;
  }};
  const form = {elements, isConnected: true}, [radio] = sourceRadios, hint = {}, banner = {}, warning = {}, preparing = {}, target = {}, engine = {}, own = {};
  const nodes = {form, "#nsRuntime": runtime, "#nsReady": hint, "#nsDev": banner, "#nsDev span": warning, "#nsPreparing": preparing, "#nsTarget": target, "#nsEngine": engine, "#nsOwn": own};
  const options = {
    backends: [
      {name: "x86sim", platform_default: true, saved_states: true, default_device: "iPhone 17 Pro", models: ["iPhone 17 Pro", "iPhone 17"],
        preparing: {state: "running", chunks_done: 330, chunks_total: 597},
        pool: {size: 2, ready: 1, model: "iPhone 17 Pro", runtime: "iOS 27.2"}},
      {name: "android", default_device: "Phone", android_emulator: true,
        pool: {size: 1, ready: 1, model: "Phone", runtime: defaultAndroid},
        runtimes: [{build: defaultAndroid, label: "Android 16 (API 36) · Google Play"}, {build: otherAndroid, label: "Android 14 (API 34) · Google APIs"}]},
      {name: "xnulinux", default_device: "iPhone 17"},
    ],
    default_platform: "ios", projects: ["Weather", "Unknown"], sources: [{id: "server"}, {id: "git"}],
  };
  let gitProbes = 0, submit, sessionBody, poll;
  const run = panel({AbortController, go() {}, R: () => 10, conn: assert.ifError, setTimeout: fn => { poll = fn; },
    formDialog: options => { submit = options.submit; return {el: {}, close() {}}; }, $: s => nodes[s],
    $$: s => s === "[name=src]" ? sourceRadios : s === "[name=platform]" ? platformRadios : [],
    field: (label, control) => label + control, choices: (name, choices, current) => {
      elements[name].value = current;
      return choices.map(([, label]) => label).join(" ");
    }, can: () => false,
    fval: (f, name) => name === "own" ? f.elements.own.checked : f.elements[name]?.value || "",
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
  await run("newDevice()");
  assert.match(form.innerHTML, /Platform.*iOS Android[\s\S]*Engine[\s\S]*Device model[\s\S]*App or project/);
  assert.doesNotMatch(form.innerHTML, /Advanced/);
  assert.equal(elements.platform.value, "ios");
  assert.equal(elements.backend.value, "x86sim");
  assert.equal(engine.hidden, false);
  assert.equal(own.hidden, false);
  elements.own.checked = true;
  elements.own.onchange();
  assert.equal(hint.hidden, true);
  await submit(form);
  assert.equal(sessionBody.pool, false);
  elements.own.checked = false;
  elements.src.value = "lib";
  radio.onchange();
  assert.equal(elements.platform.value, "android");
  assert.equal(engine.hidden, true);
  assert.equal(label.hidden, true);
  assert.equal(own.hidden, true);
  assert.equal(elements.backend.value, "android");
  assert.equal(elements.device.value, "Phone");
  assert.match(runtime.html, /name="runtime"[^>]*><option value="system-images;android-36;google_apis_playstore;x86_64">Android 16 \(API 36\) · Google Play<\/option><option value="system-images;android-34;google_apis;x86_64">Android 14 \(API 34\) · Google APIs<\/option>/);
  assert.equal(hint.hidden, false);
  elements.runtime.value = otherAndroid;
  elements.runtime.onchange();
  assert.equal(hint.hidden, true);
  await submit(form);
  assert.equal(sessionBody.runtime, otherAndroid);
  assert.equal(sessionBody.backend, "android");
  assert.equal(preparing.hidden, true);
  options.backends[1].preparing = {waiting: {for: "android device", ahead: 2}};
  await poll();
  assert.equal(preparing.hidden, false);
  assert.equal(preparing.textContent, "Waiting for a free Android device · 2 ahead");
  assert.equal(hint.hidden, true);
  delete options.backends[1].preparing;
  assert.match(form.innerHTML, /name="device" aria-describedby="nsReady"><\/select><div class="hint" id="nsReady"/);
  assert.match(form.innerHTML, /id="nsPreparing" role="status" hidden/);

  elements.src.value = "server";
  elements.project.value = "Weather";
  await radio.onchange().pending;
  assert.equal(elements.backend.value, "x86sim");
  assert.equal(elements.device.value, "iPhone 17 Pro");
  assert.equal(elements.platform.value, "ios");
  assert.equal(label.hidden, false);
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
  assert.equal(elements.runtime.value, defaultAndroid);
  assert.equal(hint.hidden, false);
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
  // Codex 0.177 ends a tool call at 300 s, progress or not (13 Dec 2026); test runs take longer
  assert.match(setup, /^tool_timeout_sec = 3600$/m);
});

test("session Logs opens saved app logs when live streaming is unavailable", async () => {
  const logs = ["build-120000.log", "test-1.log", "app-lab.x-120010.log", "app-lab.x-120020.log", "notes.txt"];
  for (const [state, applog] of [["closed", true], ["ready", false]]) {
    const config = {session: {state, backend: "x86sim", stats: {app: "lab.x"}}, caps: {applog},
      files: {logs: logs.map((name, time) => ({name, time, bytes: 100}))}};
    const el = {}, calls = [], out = {}, saved = {value: logs[3]}, build = {value: logs[0]};
    const nodes = {"#lgOut": out, "#lgSaved": saved, "#lgF": build};
    const tab = name => ({dataset: {lg: name}, classList: {toggle() {}}});
    const tabs = [tab("app"), tab("build")];
    const run = panel({
      config, el, S: {query: new URLSearchParams()}, dt: String, bytes: String,
      $: sel => sel === "#lgOut" || el.innerHTML.includes(`id="${sel.slice(1)}"`) ? nodes[sel] : null,
      $$: sel => sel === "[data-lg]" ? tabs : [],
      EventSource: class { constructor() { assert.fail("opened a live stream"); } },
      fetch: async url => { calls.push(url); return {ok: true, text: async () => `contents of ${url.split("/").at(-1)}`}; },
    });
    run('paneLogs("session-1", config, el)');
    await new Promise(resolve => setImmediate(resolve));
    assert.doesNotMatch(el.innerHTML, /id="lgShow"/);
    const [app, builds] = el.innerHTML.split('data-lgb="build"');
    assert.match(app, /app-lab\.x-120020\.log[\s\S]*app-lab\.x-120010\.log/);
    assert.doesNotMatch(app, /build-120000|test-1|notes\.txt/);
    assert.match(builds, /build-120000\.log/);
    assert.match(builds, /test-1\.log/);
    assert.doesNotMatch(builds, /app-lab|notes\.txt/);
    assert.equal(out.hidden, false);
    assert.equal(out.textContent, `contents of ${logs[3]}`);
    saved.value = logs[2];
    await saved.onchange();
    assert.equal(out.textContent, `contents of ${logs[2]}`);
    await tabs[1].onclick();
    assert.equal(out.textContent, `contents of ${logs[0]}`);
    assert.deepEqual(calls, [logs[3], logs[2], logs[0]].map(name => `/api/sessions/session-1/files/logs/${name}`));
  }
});

test("a live session can switch between its app stream and a saved log", async () => {
  const name = "app-lab.x-120020.log", el = {}, out = {}, saved = {value: ""}, show = {}, follow = {};
  const config = {session: {state: "ready", backend: "x86sim", stats: {app: "lab.x"}}, caps: {applog: true},
    files: {logs: [{name, time: 0, bytes: 100}]}};
  const nodes = {"#lgOut": out, "#lgSaved": saved, "#lgB": {value: "lab.x"}, "#lgShow": show, "#lgFollow": follow};
  const streams = [];
  const run = panel({
    config, el, S: {query: new URLSearchParams()}, dt: String, bytes: String, $: sel => nodes[sel], $$: () => [],
    EventSource: class {
      constructor(url) { this.url = url; streams.push(this); }
      addEventListener() {}
      close() { this.closed = true; }
    },
    fetch: async url => {
      assert.equal(url, `/api/sessions/session-1/files/logs/${name}`);
      return {ok: true, text: async () => "saved app output"};
    },
  });
  run('paneLogs("session-1", config, el)');
  assert.match(el.innerHTML, /<option value="" disabled selected>Saved app logs<\/option>/);
  assert.equal(streams[0].url, "/api/sessions/session-1/applog?bundle=lab.x&lines=400");
  streams[0].onmessage({data: '"live app output"'});
  assert.equal(out.textContent, "live app output\n");
  saved.value = name;
  await saved.onchange();
  assert.equal(streams[0].closed, true);
  assert.equal(out.textContent, "saved app output");
  follow.onclick();
  assert.equal(saved.value, "");
  assert.equal(streams[1].url, streams[0].url + "&follow=1");
});

test("a live session follows the app in front by itself, and a link to one app's log still opens that app", () => {
  const streams = [];
  const EventSource = class {
    constructor(url) { this.url = url; streams.push(this); }
    addEventListener() {}
    close() { this.closed = true; }
  };
  const config = {session: {state: "ready", backend: "android", stats: {app: "lab.x"}}, caps: {applog: true, foreground: true}, files: {logs: []}};
  const el = {}, out = {}, byId = {}, front = {checked: true}, show = {}, follow = {};
  const nodes = {"#lgOut": out, "#lgB": {value: "lab.x"}, "#lgShow": show, "#lgFollow": follow, "#lgFront": front, "#lgById": byId};
  let run = panel({config, el, S: {query: new URLSearchParams()}, dt: String, bytes: String, $: sel => nodes[sel], $$: () => [], EventSource});
  run('paneLogs("session-1", config, el)');
  assert.match(el.innerHTML, /id="lgFront" checked/);
  assert.match(el.innerHTML, /id="lgById"[^>]*hidden/);
  assert.equal(streams.length, 1);
  assert.equal(streams[0].url, "/api/sessions/session-1/applog?foreground=1&lines=400");
  streams[0].onmessage({data: '"── lab.y in front (pid 7) ──"'});
  streams[0].onmessage({data: '"D lab.y: a debug line"'});
  assert.equal(out.textContent, "── lab.y in front (pid 7) ──\nD lab.y: a debug line\n");
  // turning it off stops the stream and shows the app-id row
  front.checked = false;
  front.onchange();
  assert.equal(streams[0].closed, true);
  assert.equal(byId.hidden, false);
  assert.equal(out.hidden, true);
  follow.onclick();
  assert.equal(streams[1].url, "/api/sessions/session-1/applog?bundle=lab.x&lines=400&follow=1");
  front.checked = true;
  front.onchange();
  assert.equal(streams[1].closed, true);
  assert.equal(streams[2].url, "/api/sessions/session-1/applog?foreground=1&lines=400");
  // a page this long keeps its newest part
  out.textContent = "x".repeat((2 << 20) + 10);
  streams[2].onmessage({data: '"newest"'});
  assert.ok(out.textContent.length < 2 << 20 && out.textContent.endsWith("newest\n"));
  // "Show its log" from Apps names one app: that app, not the one in front
  streams.length = 0;
  run = panel({config, el, S: {query: new URLSearchParams("app=lab.x")}, dt: String, bytes: String, $: sel => nodes[sel], $$: () => [], EventSource});
  front.checked = false;
  run('paneLogs("session-1", config, el)');
  assert.doesNotMatch(el.innerHTML, /id="lgFront" checked/);
  assert.equal(streams[0].url, "/api/sessions/session-1/applog?bundle=lab.x&lines=400");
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

test("Devices shows pool counts and opens the selected engine through the normal sessions API", async () => {
  const pools = [
    {name: "android", platform: "android", label: "Android · Emulator", pool: {ready: 1, model: "Phone", runtime: "<image>"}},
    {name: "x86sim", platform: "ios", label: "iOS · x86sim", pool: {ready: 0, model: "iPhone"}},
  ];
  const calls = [], routes = [], toasts = [], button = {disabled: false, dataset: {ready: "android"}};
  let reject;
  const run = panel({pools, button, empty: s => s, go: h => routes.push(h), toast: s => toasts.push(s),
    api: async (path, opts) => {
      calls.push({path, ...opts, body: {...opts.body}});
      if (reject) throw new Error("No ready device is available");
      return {session_id: "device/id"};
    },
  });
  const html = run("readyDevicesHTML(pools, true)");
  assert.match(html, /Ready devices[\s\S]*Android · Emulator[\s\S]*1 emulator ready · Phone · &lt;image>[\s\S]*data-ready="android">Open/);
  assert.match(html, /iOS · x86sim[\s\S]*0 simulators ready/);
  assert.doesNotMatch(html, /data-ready="x86sim"/);
  assert.doesNotMatch(run("readyDevicesHTML(pools, false)"), /<button/);
  // while the engine is still being prepared after an install, a viewer sees that instead of an empty list
  const preparing = [{name: "x86sim", platform: "ios", label: "iOS · x86sim", pool: {ready: 0, filling: 2, size: 2, model: "iPhone 17 Pro"},
    preparing: {state: "running", chunks_done: 340, chunks_total: 618}}, {name: "xnulinux", platform: "ios", preparing: {state: "idle"}}];
  const prepared = run("readyDevicesHTML(" + JSON.stringify(preparing) + ", false)");
  assert.match(prepared, /0 simulators ready · 2 starting · iPhone 17 Pro[\s\S]*being prepared on this engine \(340 of 618 parts\)/);
  assert.match(prepared, /xnulinux[\s\S]*being prepared on this engine\. Devices are slow/);
  assert.doesNotMatch(prepared, /No ready pools/);
  reject = true;
  await run("openReadyDevice(button)");
  assert.equal(button.disabled, false);
  assert.deepEqual(toasts, ["No ready device is available"]);
  reject = false;
  await run("openReadyDevice(button)");
  assert.deepEqual(calls, Array(2).fill({path: "/api/sessions", method: "POST", body: {backend: "android", ready: true}}));
  assert.deepEqual(routes, ["#/devices/device%2Fid"]);
});

test("Add engine checks the draft, saves only its fields, and offers the operator restart command", async () => {
  const fields = {}, out = {}, check = {}, about = {}, kinds = {}, ok = {}, form = {elements: {kind: {}}};
  const nodes = {form, "#engFields": fields, "#engChecks": out, "#engCheck": check, "#engAbout": about, "#engKinds": kinds, "[data-ok]": ok};
  const data = {host_arch: "amd64", kinds: [
    {id: "x86sim", backend: "x86sim", label: "iOS · x86sim", enabled: true},
    {id: "cuttlefish", backend: "android", label: "Android · Cuttlefish"},
    {id: "emulator", backend: "android", label: "Android · Emulator"},
    {id: "xnulinux", backend: "xnulinux", label: "macOS · xnulinux"},
  ], emulator: {sdk_root: "/sdk", system_image: "default image", sdk_dir: ""}};
  Object.assign(form.elements, Object.fromEntries(Object.entries(data.emulator).map(([k, value]) => [k, {value}])));
  const calls = [];
  let dialog, result;
  const d = {el: {}, result: html => { result = html; }};
  const run = panel({data, AbortController, $: sel => nodes[sel], onLeave() {}, fval: (f, key) => f.elements[key]?.value || "",
    field: (label, input) => label + input, copyable: s => "<pre>" + s.replaceAll("<", "&lt;") + "</pre>", tag: (t, c) => `[${t}${c ? ":" + c : ""}]`,
    formDialog: opts => { dialog = opts; return d; },
    api: async (path, opts) => {
      calls.push({path, method: opts.method, body: {...opts.body}});
      if (path.endsWith("/check")) return {checks: [{name: "SDK <root>", status: "missing", detail: "<img src=x>", fix: "sdkmanager --licenses"}]};
      return {can_restart: false, restart_command: "systemctl --user restart graftdeck"};
    },
  });
  run("addEngineDialog(data)");
  // every engine is a card that says what it is for and whether it fits this machine
  assert.match(dialog.body, /value="x86sim" disabled>[\s\S]*iOS · x86sim \[In use:ok\]/);
  assert.match(dialog.body, /Android · Cuttlefish \[Recommended\][\s\S]*downloads itself/);
  assert.match(dialog.body, /macOS · xnulinux \[Needs another machine:warn\][\s\S]*separate arm64 Linux machine/);
  // the first engine that fits is chosen; an x86-64 host is told plainly that xnulinux cannot run on it
  assert.equal(form.elements.kind.value, "cuttlefish");
  form.elements.kind.value = "xnulinux";
  kinds.onchange();
  assert.match(about.innerHTML, /This machine runs Linux on x86-64, so xnulinux cannot run here/);
  data.host_os = "darwin"; data.host_arch = "arm64";
  kinds.onchange();
  assert.match(about.innerHTML, /This machine runs macOS on arm64[\s\S]*Linux VM on an Apple Silicon Mac/);
  data.host_os = "linux";
  kinds.onchange();
  assert.doesNotMatch(about.innerHTML, /cannot run here/);
  data.host_arch = "amd64";
  assert.equal(ok.textContent, "Save engine");
  form.elements.kind.value = "emulator";
  kinds.onchange();
  assert.match(fields.innerHTML, /SDK root[\s\S]*System image package/);
  assert.match(about.innerHTML, /accept the licence/);
  form.elements.sdk_root.value = "/new-sdk";
  fields.oninput();
  await check.onclick();
  assert.match(out.innerHTML, /SDK &lt;root>[\s\S]*&lt;img src=x>[\s\S]*sdkmanager --licenses/);
  assert.equal(await dialog.submit(form, d), false);
  assert.match(result, /systemctl --user restart graftdeck/);
  assert.doesNotMatch(result, /id="engRestart"/);
  const posts = calls.filter(c => c.body.kind === "emulator");
  assert.deepEqual(posts.slice(-3), [
    {path: "/api/engine-settings/check", method: "POST", body: {kind: "emulator"}},
    {path: "/api/engine-settings/check", method: "POST", body: {kind: "emulator", sdk_root: "/new-sdk"}},
    {path: "/api/engine-settings", method: "POST", body: {kind: "emulator", sdk_root: "/new-sdk"}},
  ]);
});

test("Switching the Android engine says what goes away and what to do first", async () => {
  const about = {}, ok = {}, form = {elements: {kind: {}}};
  const nodes = {form, "#engFields": {}, "#engChecks": {}, "#engCheck": {}, "#engAbout": about, "#engKinds": {}, "[data-ok]": ok};
  const data = {host_arch: "amd64", open_devices: {android: 1}, pools: [{backend: "android", label: "Android · Cuttlefish", size: 1}], kinds: [
    {id: "cuttlefish", backend: "android", label: "Android · Cuttlefish", enabled: true},
    {id: "emulator", backend: "android", label: "Android · Emulator", blocked: true},
  ], emulator: {sdk_root: "", system_image: "img", sdk_dir: ""}};
  form.elements.system_image = {value: "img"};
  const calls = [];
  let dialog;
  const run = panel({data, AbortController, $: sel => nodes[sel], onLeave() {}, fval: (f, key) => f.elements[key]?.value || "",
    field: (label, input) => label + input, copyable: s => s, tag: t => `[${t}]`, ic: s => s,
    formDialog: opts => { dialog = opts; return {el: {}, result() {}}; },
    api: async (path, opts) => { calls.push({path, body: {...opts.body}}); return {checks: []}; },
  });
  run("addEngineDialog(data)");
  assert.match(dialog.body, /Android · Emulator \[Replaces Android · Cuttlefish\]/);
  // a switch is never chosen for the operator
  assert.equal(form.elements.kind.value, "");
  assert.equal(ok.disabled, true);
  assert.match(about.innerHTML, /Pick an engine above/);
  form.elements.kind.value = "emulator";
  nodes["#engKinds"].onchange();
  assert.equal(ok.disabled, false);
  assert.equal(ok.textContent, "Switch to Emulator");
  assert.match(about.innerHTML, /one Android engine[\s\S]*its devices go away/);
  assert.match(about.innerHTML, /Turn off ready devices for Android · Cuttlefish \(Pool size 0\) and restart Graftdeck[\s\S]*Close the 1 open Android device\.[\s\S]*Save, then restart[\s\S]*Set ready devices again/);
  assert.match(about.innerHTML, /id="engPoolOff"/);
  await new Promise(r => setTimeout(r));
  assert.deepEqual(calls[0], {path: "/api/engine-settings/check", body: {kind: "emulator", switch: true}});
});

test("Engines lists an engine saved for the next restart and removes it on request", async () => {
  const list = {innerHTML: ""}, host = {}, removeButton = {dataset: {rm: "xnulinux", label: "macOS · xnulinux"}};
  const calls = [];
  let tick, asked;
  const run = panel({S: {}, R: () => 1000, can: () => true, phead: () => "", skel: () => "", empty: s => s, tag: t => `[${t}]`, chip: s => s, meterHTML: () => "",
    $: sel => ({"#page": {}, "#enHost": host, "#enL": list})[sel], $$: () => [removeButton], every: (ms, fn) => { tick = fn; },
    ask: async (title, text) => { asked = title + " " + text; return true; }, toast() {},
    openDialog: () => ({el: {}, result(html) { this.html = html; }}),
    api: async (path, opts) => {
      calls.push({path, method: opts?.method, body: opts?.body && {...opts.body}});
      if (path === "/api/backends") return [{name: "x86sim", label: "iOS · x86sim", health: {checked: "2026-12-12T00:00:00Z"}}];
      if (path === "/api/devices") return [];
      if (path === "/api/engine-settings") return {kinds: [{id: "x86sim", backend: "x86sim", label: "iOS · x86sim", enabled: true}, {id: "xnulinux", backend: "xnulinux", label: "macOS · xnulinux", enabled: true}]};
      return {can_restart: false, restart_command: "restart"};
    },
  });
  run("engineList()");
  await tick();
  assert.match(list.innerHTML, /macOS · xnulinux[\s\S]*starts after Graftdeck restarts[\s\S]*data-rm="xnulinux"/);
  await removeButton.onclick();
  await new Promise(r => setTimeout(r));
  assert.match(asked, /Remove macOS · xnulinux\?[\s\S]*Nothing on the engine’s machine is deleted/);
  assert.deepEqual(calls.at(-1), {path: "/api/engine-settings/remove", method: "POST", body: {backend: "xnulinux"}});
});

test("Pool size estimates memory from both pools and saves the selected engine", async () => {
  const data = {pool_memory: {ios_mib: 3584, android_mib: 3072, reserve_mib: 6144}, host_memory_mib: 15000,
    pools: [{backend: "x86sim", label: "iOS · x86sim", size: 2}, {backend: "android", label: "Android · Emulator", size: 1, max: 2}]};
  const form = {elements: {size: {value: "1"}}}, memory = {}, calls = [];
  let opts;
  const d = {el: {}, result() {}};
  const run = panel({data, $: key => key === "form" ? form : key === "#engMemory" ? memory : null,
    field: (label, input) => label + input, copyable: s => s, fval: (f, k) => f.elements[k].value,
    formDialog: o => { opts = o; return d; },
    api: async (path, request) => { calls.push({path, method: request.method, body: {...request.body}}); return {}; },
  });
  run('poolSizeDialog(data, "android")');
  assert.match(opts.body, /max="2"[\s\S]*3\.5 GiB per iPhone simulator, 3 GiB per Android emulator and 6 GiB/);
  form.elements.size.value = "2";
  form.elements.size.oninput();
  assert.match(memory.textContent, /19 GiB[\s\S]*Reduce pool sizes/);
  assert.equal(await opts.submit(form, d), false);
  assert.deepEqual(calls, [{path: "/api/engine-settings/pools", method: "PUT", body: {backend: "android", size: 2}}]);
});

test("New device preferences are isolated by browser user and fall back to configured engine defaults", () => {
  const S = {me: {user: {id: "alice"}}}, data = new Map();
  const run = panel({S, localStorage: {setItem: (k, v) => data.set(k, v), getItem: k => data.get(k) || null}});
  run('devicePreferences({platform: "ios", engines: {ios: "xnulinux"}, models: {xnulinux: "iPhone"}})');
  assert.equal(run('preferredEngine([{name: "x86sim", platform_default: true}, {name: "xnulinux"}], devicePreferences().engines?.ios).name'), "xnulinux");
  S.me.user.id = "bob";
  assert.equal(run('preferredEngine([{name: "xnulinux", default: true}, {name: "x86sim", platform_default: true}], devicePreferences().engines?.ios).name'), "x86sim");
  assert.equal(run("devicePreferences().platform"), undefined);
  S.me.user.id = "alice";
  assert.equal(run("devicePreferences().models.xnulinux"), "iPhone");
});

test("A failed build's activity row names its first error before the log tail", () => {
  const run = panel({});
  const tail = "x86sim dev build exited 1 (log: /b.log): …ucts/Debug-iphonesimulator/RevenueCat_RevenueCatUI.bundle /home/agent/Library/Developer/Xc …";
  const first = "error: Failed to rasterise SVG asset 'android' file 'android.svg': rsvg-convert exited 127";
  assert.equal(run("activityDetail(" + JSON.stringify({first_error: first, err: tail}) + ")"), first + " · " + tail);
  // an error that already starts with it is not repeated
  assert.equal(run("activityDetail(" + JSON.stringify({first_error: first, err: "the build failed: " + first}) + ")"), first);
  assert.equal(run("activityDetail(" + JSON.stringify({err: "boot failed", reason: "lost"}) + ")"), "boot failed · lost");
});

// core.js's esc, which the Docs renderer relies on for every character it lets through
const coreEsc = s => String(s ?? "").replace(/[&<>"']/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;"}[c]));

test("a guide renders as safe HTML: no markup, script or other scheme gets through", () => {
  const run = panel({esc: coreEsc, allowed: () => true});
  globalThis.__md = [
    "# Title <script>alert(1)</script>",
    "Text with <img src=x onerror=alert(1)> and **bold** and `code <b>`.",
    "[click](javascript:alert(1)) [data](data:text/html,x) [ok](https://example.com/a?b=1&c=2)",
    "<!-- CHECK: an editor's note never shows -->",
    "```text",
    "Ask: run <this> & 'that'",
    "```",
  ].join("\n");
  const html = run(`renderGuide(${JSON.stringify(globalThis.__md)})`);
  // no tag but the renderer's own, and no link to another scheme (escaped text may still say "onerror=")
  assert.deepEqual([...new Set(html.match(/<\/?([a-z0-9]+)/g).map(t => t.replace(/[<\/]/g, "")))].sort(),
    ["a", "b", "button", "code", "div", "h2", "p", "pre", "span"]);
  assert.doesNotMatch(html, /href="(?!https:|#)/);
  assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.match(html, /<b>bold<\/b>/);
  assert.match(html, /<code>code &lt;b&gt;<\/code>/);
  assert.match(html, /<span class="doc-nolink"[^>]*>click<\/span>/);
  assert.match(html, /<a href="https:\/\/example.com\/a\?b=1&amp;c=2" target="_blank" rel="noopener noreferrer">ok<\/a>/);
  assert.doesNotMatch(html, /CHECK|editor/);
  // a prompt block is copyable as it is written
  assert.match(html, /<pre><code>Ask: run &lt;this&gt; &amp; &#39;that&#39;<\/code><\/pre><button class="btn sm" type="button" data-copy="Ask: run &lt;this&gt; &amp; &#39;that&#39;"/);
});

test("guide links open guides here, repository files on GitHub, and panel pages only for a role that opens them", () => {
  const run = panel({esc: coreEsc, allowed: page => page === "devices"});
  const html = run(`renderGuide(${JSON.stringify([
    "See [Xcode](xcode.md), [a part](./android.md#licence), [install](../INSTALL.md#requirements), [security](../../SECURITY.md#release-signatures).",
    "Open [Devices](#/devices) or [Platforms](#/versions/x86sim), [below](#ask-your-agent), [nothing](mailto:x@y.z), [out](../../../etc/passwd).",
  ].join("\n"))})`);
  assert.match(html, /<a href="#\/docs\/xcode">Xcode<\/a>/);
  assert.match(html, /<a href="#\/docs\/android">a part<\/a>/);
  assert.match(html, /<a href="https:\/\/github.com\/graftdeck\/graftdeck\/blob\/main\/docs\/INSTALL.md#requirements" target="_blank"/);
  assert.match(html, /<a href="https:\/\/github.com\/graftdeck\/graftdeck\/blob\/main\/SECURITY.md#release-signatures" target="_blank"/);
  assert.match(html, /<a href="#\/devices">Devices<\/a>/);
  assert.match(html, /<span class="doc-nolink"[^>]*>Platforms<\/span>/);
  assert.match(html, /<a href="#ask-your-agent">below<\/a>/);
  assert.match(html, /<span class="doc-nolink"[^>]*>nothing<\/span>/);
  assert.match(html, /<span class="doc-nolink"[^>]*>out<\/span>/);
});

test("a guide's headings, lists and tables keep their structure", () => {
  const run = panel({esc: coreEsc, allowed: () => true});
  const html = run(`renderGuide(${JSON.stringify([
    "## Ask your agent", "", "1. First step", "   continued", "2. Second", "", "- a", "- b", "", "| A | B |", "|---|---|", "| 1 | `x` |", "", "> a note",
  ].join("\n"))})`);
  assert.match(html, /<h3 id="ask-your-agent">Ask your agent<\/h3>/);
  assert.match(html, /<ol><li>First step continued<\/li><li>Second<\/li><\/ol>/);
  assert.match(html, /<ul><li>a<\/li><li>b<\/li><\/ul>/);
  assert.match(html, /<th>A<\/th><th>B<\/th><\/tr><\/thead><tbody><tr><td>1<\/td><td><code>x<\/code><\/td>/);
  assert.match(html, /<blockquote>a note<\/blockquote>/);
});

test("the Docs list says where to read the same guides without Graftdeck installed", async () => {
  const pages = {}, els = {"#page": {}, "#docBody": {}};
  panel({
    page: (name, def) => { pages[name] = def; }, $: sel => els[sel], phead: t => t, skel: () => "", empty: t => t,
    api: async () => ({guides: [{name: "getting-started", title: "Getting started"}]}),
  });
  await pages.docs.render([]);
  assert.match(els["#docBody"].innerHTML, /href="#\/docs\/getting-started"/);
  assert.match(els["#docBody"].innerHTML, /<a href="https:\/\/graftdeck.github.io\/graftdeck\/" target="_blank" rel="noopener noreferrer">graftdeck.github.io\/graftdeck<\/a>/);
});

test("numbered steps split by code blocks keep their numbers, and <https://...> becomes a link", () => {
  const run = panel({esc: coreEsc, allowed: () => true});
  const html = run(`renderGuide(${JSON.stringify([
    "1. Check", "", "   ```bash", "   graftdeck init", "   ```", "", "2. Preview", "", "   ```bash", "   x", "   ```", "", "3. Apply",
    "", "Full text (<https://developer.android.com/studio/terms?a=1&b=2>) and `<https://not.a/link>`, not <javascript:alert(1)>.",
  ].join("\n"))})`);
  assert.match(html, /<ol><li>Check<\/li><\/ol>/);
  assert.match(html, /<ol start="2"><li>Preview<\/li><\/ol>/);
  assert.match(html, /<ol start="3"><li>Apply<\/li><\/ol>/);
  assert.match(html, /\(<a href="https:\/\/developer.android.com\/studio\/terms\?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">https:\/\/developer.android.com\/studio\/terms\?a=1&amp;b=2<\/a>\)/);
  assert.match(html, /<code>&lt;https:\/\/not.a\/link&gt;<\/code>/);
  assert.match(html, /not &lt;javascript:alert\(1\)&gt;/);
  assert.doesNotMatch(html, /href="javascript/);
});

test("Platforms offers a guide's Ask-your-agent prompts, copyable as written, with the guide's link", async () => {
  const md = "# Installing Xcode\n\n```bash\nnot a prompt\n```\n\n## Ask your agent\n\nPaste this:\n\n```text\nInstall <the newest> Xcode & tell me\n```\n\nOr:\n\n```text\nSecond prompt\n```\n\n## Later\n\n```text\nnot this either\n```\n";
  const box = {isConnected: true, innerHTML: ""};
  const run = panel({esc: coreEsc, allowed: () => true, box, api: async url => {
    assert.equal(url, "/api/docs/xcode");
    return {name: "xcode", title: "Installing Xcode", markdown: md};
  }});
  assert.deepEqual(JSON.parse(run(`JSON.stringify(guidePrompts(${JSON.stringify(md)}))`)), ["Install <the newest> Xcode & tell me", "Second prompt"]);
  await run(`agentHelp(box, ["xcode"])`);
  assert.match(box.innerHTML, /<a href="#\/docs\/xcode">Read the guide<\/a>/);
  assert.match(box.innerHTML, /data-copy="Install &lt;the newest&gt; Xcode &amp; tell me"/);
  assert.match(box.innerHTML, /data-copy="Second prompt"/);
  assert.doesNotMatch(box.innerHTML, /not a prompt|not this either/);
  // a guide that cannot be read leaves the page as it was
  const quiet = {isConnected: true, innerHTML: "before"};
  await panel({esc: coreEsc, box: quiet, api: async () => { throw new Error("offline"); }})(`agentHelp(box, ["xcode"])`);
  assert.equal(quiet.innerHTML, "before");
});
