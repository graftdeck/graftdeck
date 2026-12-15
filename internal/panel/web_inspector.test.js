"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const script = name => fs.readFileSync(`${__dirname}/web/js/${name}.js`, "utf8");

function parseAttrs(raw) {
  const attrs = {};
  const dataset = {};
  const style = {};
  const classes = new Set();
  for (const [, name, val] of raw.matchAll(/\b([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
    const v = val === undefined ? "" : val;
    attrs[name] = v;
    if (name === "class") {
      for (const c of v.split(/\s+/).filter(Boolean)) classes.add(c);
    } else if (name === "style") {
      for (const part of v.split(";")) {
        const i = part.indexOf(":");
        if (i > 0) style[part.slice(0, i).trim()] = part.slice(i + 1).trim();
      }
    } else if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      dataset[key] = v;
    }
  }
  return {attrs, dataset, style, classes};
}

function fakeEl(tag = "div", parsed = null) {
  const {attrs = {}, dataset = {}, style = {}, classes = new Set()} = parsed || {};
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    attrs: {...attrs},
    dataset: {...dataset},
    style: {...style},
    hidden: Object.hasOwn(attrs, "hidden"),
    disabled: Object.hasOwn(attrs, "disabled"),
    value: attrs.value || "",
    textContent: "",
    naturalWidth: 0,
    naturalHeight: 0,
    clientWidth: 0,
    clientHeight: 0,
    scrolledIntoView: false,
    _innerHTML: "",
    _byId: Object.create(null),
    _boxes: [],
    _nodes: [],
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
    getBoundingClientRect() {
      return {left: 0, top: 0, right: node.clientWidth, bottom: node.clientHeight, width: node.clientWidth, height: node.clientHeight};
    },
    scrollIntoView() { node.scrolledIntoView = true; },
    querySelector(sel) {
      if (sel.startsWith("#")) {
        const id = sel.slice(1);
        if (node._byId[id]) return node._byId[id];
        for (const child of Object.values(node._byId)) {
          const found = child.querySelector(sel);
          if (found) return found;
        }
        return null;
      }
      const boxMatch = /^\[data-insp-box="([^"]+)"\]$/.exec(sel);
      if (boxMatch) return node.querySelectorAll("[data-insp-box]").find(b => b.dataset.inspBox === boxMatch[1]) || null;
      const nodeMatch = /^\[data-insp-node="([^"]+)"\]$/.exec(sel);
      if (nodeMatch) return node.querySelectorAll("[data-insp-node]").find(n => n.dataset.inspNode === nodeMatch[1]) || null;
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      const collect = cur => {
        if (sel === "[data-insp-box]") out.push(...cur._boxes);
        else if (sel === "[data-insp-node]") out.push(...cur._nodes);
        for (const child of Object.values(cur._byId)) collect(child);
      };
      collect(node);
      return out;
    },
  };
  Object.defineProperty(node, "innerHTML", {
    get() { return node._innerHTML; },
    set(html) {
      node._innerHTML = String(html ?? "");
      node._byId = Object.create(null);
      node._boxes = [];
      node._nodes = [];
      for (const [, t, raw] of node._innerHTML.matchAll(/<([a-z][a-z0-9]*)\b([^>]*)>/gi)) {
        const p = parseAttrs(raw);
        let child = null;
        if (p.attrs.id) {
          child = fakeEl(t, p);
          node._byId[p.attrs.id] = child;
        }
        if (Object.hasOwn(p.dataset, "inspBox")) {
          child = child || fakeEl(t, p);
          node._boxes.push(child);
        }
        if (Object.hasOwn(p.dataset, "inspNode")) {
          child = child || fakeEl(t, p);
          node._nodes.push(child);
        }
      }
    },
  });
  return node;
}

function createEnv(apiHandler) {
  const calls = [];
  const toasts = [];
  const menus = [];
  const timers = new Map();
  const observers = [];
  const winListeners = new Map();
  const docNodes = {"#meBtn": fakeEl("button")};
  let nextTimer = 1;

  class FakeResizeObserver {
    constructor(cb) { this.cb = cb; this.targets = []; this.disconnected = false; observers.push(this); }
    observe(target) { this.targets.push(target); }
    disconnect() { this.disconnected = true; this.targets = []; }
    trigger() { if (!this.disconnected) this.cb(); }
  }

  const ui = {
    document: {
      addEventListener() {},
      removeEventListener() {},
      documentElement: {dataset: {}, classList: {remove() {}}},
      querySelector: sel => docNodes[sel] || null,
      querySelectorAll: () => [],
    },
    URLSearchParams,
    ResizeObserver: FakeResizeObserver,
    addEventListener(name, fn) {
      if (!winListeners.has(name)) winListeners.set(name, new Set());
      winListeners.get(name).add(fn);
    },
    removeEventListener(name, fn) {
      winListeners.get(name)?.delete(fn);
    },
    setTimeout(fn, ms) {
      const id = nextTimer++;
      timers.set(id, {fn, ms});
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
    _openMenu(anchor, items) { menus.push({anchor, items}); },
  };
  vm.createContext(ui);
  for (const name of ["core", "inspector"]) {
    vm.runInContext(script(name), ui, {filename: `${name}.js`});
  }
  // Ignore core.js's initial refreshInfo timer so timers only tracks inspector timers.
  timers.clear();
  vm.runInContext("api = async (p, o) => _api(p, o); toast = (m, k) => _toast(m, k); openMenu = (a, i) => _openMenu(a, i);", ui);

  return {
    ui, calls, toasts, menus, timers, observers, winListeners, docNodes,
    fireResize() {
      for (const fn of winListeners.get("resize") || []) fn();
    },
  };
}

function sampleInspect(overrides = {}) {
  return {
    platform: "ios",
    app: "dev.graftdeck.helloagent",
    width: 402,
    height: 874,
    screenshot: "/api/sessions/s1/inspect/shot.png",
    scale: 3,
    elements: [
      {
        index: 0, parent: -1, ref: "", type: "XCUIElementTypeApplication",
        name: "Hello Agent", label: "Hello Agent", text: "", value: "", id: "",
        rect: {x: 0, y: 0, w: 402, h: 874},
        enabled: true, visible: true, selected: false, focused: false, checked: false, clickable: false, password: false,
        attrs: {layer: "app"}, locators: [],
      },
      {
        index: 1, parent: 0, ref: "", type: "XCUIElementTypeWindow",
        name: "", label: "", text: "", value: "", id: "",
        rect: {x: 0, y: 0, w: 402, h: 874},
        enabled: true, visible: true, selected: false, focused: false, checked: false, clickable: false, password: false,
        attrs: {}, locators: [],
      },
      {
        index: 2, parent: 1, ref: "@e5", type: "XCUIElementTypeButton",
        name: "tap", label: "Tap me", text: "Tap me", value: "", id: "tap",
        rect: {x: 140, y: 505, w: 122, h: 40},
        enabled: true, visible: true, selected: false, focused: false, checked: false, clickable: true, password: false,
        attrs: {layer: "app", hint: "Activates button"},
        locators: [
          {tool: "Appium", strategy: "accessibility id", value: "tap"},
          {tool: "Maestro", strategy: "tapOn", value: 'tapOn:\n    id: "tap"'},
        ],
      },
      {
        index: 3, parent: 1, ref: "", type: "XCUIElementTypeOther",
        name: "panel", label: "Panel", text: "", value: "", id: "panel",
        rect: {x: 100, y: 200, w: 50, h: 40},
        enabled: true, visible: true, selected: false, focused: false, checked: false, clickable: false, password: false,
        attrs: {}, locators: [],
      },
    ],
    source: '<?xml version="1.0" encoding="UTF-8"?>\n<XCUIElementTypeApplication name="Hello Agent"/>',
    ...overrides,
  };
}

test("overlay boxes use scaled coordinates and recalculate on image load and resize", async () => {
  const data = sampleInspect();
  const env = createEnv((method, path) => {
    assert.equal(`${method} ${path}`, "GET /api/sessions/s1/inspect");
    return data;
  });
  const el = fakeEl("div");
  await env.ui.paneInspect("s1", {session: {backend: "x86sim", device: "iPhone 16 Pro"}, can_drive: true}, el);

  const img = el.querySelector("#inspImg");
  const boxes = el.querySelectorAll("[data-insp-box]");
  assert.equal(boxes.length, 4);
  // Before the image reports pixel dimensions, boxes fall back to percentage positioning.
  assert.equal(boxes[2].style.left, "34.8259%");
  assert.equal(boxes[2].style.width, "30.3483%");

  // PNG is 402*3 x 874*3 = 1206x2622, displayed at half point size (201x437): kx = ky = 0.5.
  img.naturalWidth = 1206;
  img.naturalHeight = 2622;
  img.clientWidth = 201;
  img.clientHeight = 437;
  img.onload();

  assert.equal(boxes[2].style.left, "70px");
  assert.equal(boxes[2].style.top, "252.5px");
  assert.equal(boxes[2].style.width, "61px");
  assert.equal(boxes[2].style.height, "20px");

  // Pane resizes to 301.5x655.5 (kx = ky = 0.75): ResizeObserver recalculates coordinates.
  assert.equal(env.observers.length, 1);
  assert.equal(env.observers[0].targets[0], img);
  img.clientWidth = 301.5;
  img.clientHeight = 655.5;
  env.observers[0].trigger();

  assert.equal(boxes[2].style.left, "105px");
  assert.equal(boxes[2].style.top, "378.75px");
  assert.equal(boxes[2].style.width, "91.5px");
  assert.equal(boxes[2].style.height, "30px");

  // Window resize event also recalculates coordinates.
  img.clientWidth = 402;
  img.clientHeight = 874;
  env.fireResize();
  assert.equal(boxes[2].style.left, "140px");
  assert.equal(boxes[2].style.top, "505px");

  // Tree indentation reflects parent depth and hover/click sync both sides.
  const nodes = el.querySelectorAll("[data-insp-node]");
  assert.deepEqual(nodes.map(n => n.dataset.depth), ["0", "1", "2", "2"]);
  boxes[2].onmouseenter();
  assert.equal(boxes[2].classList.contains("is-hover"), true);
  assert.equal(nodes[2].classList.contains("is-hover"), true);
  boxes[2].onmouseleave();
  assert.equal(nodes[2].classList.contains("is-hover"), false);

  boxes[2].onclick();
  assert.equal(boxes[2].classList.contains("is-selected"), true);
  assert.equal(nodes[2].classList.contains("is-selected"), true);
  assert.equal(nodes[2].scrolledIntoView, true);

  // Details show attributes table and copyable locators; export links exist.
  const detailHTML = el.querySelector("#inspDetail").innerHTML;
  for (const attr of ["type", "name", "label", "text", "value", "id", "rect", "enabled", "visible", "selected", "focused", "checked", "clickable", "attrs"]) {
    assert.match(detailHTML, new RegExp(`<th>${attr}</th>`));
  }
  assert.match(detailHTML, /data-copy="tap"/);
  assert.match(detailHTML, /<pre>tapOn:\n    id: &quot;tap&quot;<\/pre>/);
  assert.match(el.innerHTML, /href="\/api\/sessions\/s1\/test-export\?format=maestro" download/);
  assert.match(el.innerHTML, /id="inspExportAppium" href="\/api\/sessions\/s1\/test-export\?format=appium" download/);
  assert.match(el.innerHTML, /href="\/api\/sessions\/s1\/test-export\?format=graftdeck" download/);

  // Cleanup disconnects observer and window resize listener.
  el._inspCleanup();
  assert.equal(env.observers[0].disconnected, true);
  assert.equal(env.winListeners.get("resize").size, 0);
});

test("HTML in element labels, attributes, locators and page source is escaped everywhere", async () => {
  const xss = '<img src=x onerror=alert(1)>';
  const data = sampleInspect({
    elements: [
      {
        index: 0, parent: -1, ref: "@e1", type: "XCUIElementTypeButton",
        name: xss, label: xss, text: xss, value: xss, id: xss,
        rect: {x: 10, y: 20, w: 100, h: 40},
        enabled: true, visible: true, selected: false, focused: false, checked: false, clickable: true, password: false,
        attrs: {hint: xss},
        locators: [{tool: "Appium", strategy: "accessibility id", value: xss}],
      },
    ],
    source: `<XCUIElementTypeButton label="${xss}"/>`,
  });
  const env = createEnv(() => data);
  const el = fakeEl("div");
  await env.ui.paneInspect("s1", {session: {backend: "x86sim"}, can_drive: true}, el);

  const bodyHTML = el.querySelector("#inspBody").innerHTML;
  assert.doesNotMatch(bodyHTML, /<img\s+src=x/i, "raw HTML must never appear in tree or overlay");
  assert.match(bodyHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);

  el.querySelectorAll("[data-insp-node]")[0].onclick();
  const detailHTML = el.querySelector("#inspDetail").innerHTML;
  assert.doesNotMatch(detailHTML, /<img\s+src=x/i, "raw HTML must never appear in details");
  assert.match(detailHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);

  const sourceBtn = el.querySelector("#inspSourceBtn");
  const sourceEl = el.querySelector("#inspSource");
  assert.equal(sourceEl.hidden, true);
  sourceBtn.onclick();
  assert.equal(sourceEl.hidden, false);
  assert.equal(sourceBtn.getAttribute("aria-expanded"), "true");
  assert.doesNotMatch(sourceEl.innerHTML, /<img\s+src=x/i, "raw HTML must never appear in page source");
  assert.match(sourceEl.innerHTML, /<pre>[\s\S]*&lt;img src=x onerror=alert\(1\)&gt;[\s\S]*<\/pre>/);
  assert.match(sourceEl.innerHTML, /data-copy="/);
});

test("password elements mask text and value and never leak them into HTML", async () => {
  const data = sampleInspect({
    elements: [
      {
        index: 0, parent: -1, ref: "@e9", type: "XCUIElementTypeSecureTextField",
        name: "passwordField", label: "Password",
        text: "SuperSecretText42", value: "SuperSecretValue42", id: "passwordField",
        rect: {x: 20, y: 120, w: 240, h: 44},
        enabled: true, visible: true, selected: false, focused: true, checked: false, clickable: true, password: true,
        attrs: {hint: "Enter password", value: "SuperSecretAttr42"},
        locators: [{tool: "Appium", strategy: "accessibility id", value: "passwordField"}],
      },
    ],
  });
  const env = createEnv(() => data);
  const el = fakeEl("div");
  await env.ui.paneInspect("s1", {session: {backend: "x86sim"}, can_drive: true}, el);

  el.querySelectorAll("[data-insp-node]")[0].onclick();
  const allHTML = el.innerHTML + el.querySelector("#inspBody").innerHTML + el.querySelector("#inspDetail").innerHTML;
  assert.doesNotMatch(allHTML, /SuperSecretText42|SuperSecretValue42|SuperSecretAttr42/);
  const detailHTML = el.querySelector("#inspDetail").innerHTML;
  assert.match(detailHTML, /<th>text<\/th><td><span class="mono">••••<\/span><\/td>/);
  assert.match(detailHTML, /<th>value<\/th><td><span class="mono">••••<\/span><\/td>/);
  assert.match(detailHTML, /<dt>value<\/dt><dd>••••<\/dd>/);
  const input = el.querySelector("#inspTypeInput");
  assert.equal(input.getAttribute("type"), "password");
  assert.equal(input.getAttribute("autocomplete"), "off");
});

test("inspector depth handles a deep leaf-first tree and malformed parent links", () => {
  const {ui} = createEnv();
  const count = 30000;
  const deep = Array.from({length: count}, (_, pos) => ({index: count - pos - 1, parent: count - pos - 2}));
  const depths = ui.inspDepths(deep);
  assert.equal(depths.length, count);
  assert.ok(depths.every((depth, pos) => depth === deep[pos].index));
  const malformed = [{index: 5, parent: 3}, {index: 3, parent: 4}, {index: 4, parent: 3}, {index: 9, parent: 10}];
  assert.deepEqual(Array.from(ui.inspDepths(malformed)), [1, 0, 0, 0]);
});

test("Tap posts {ref} or center {x, y}, Type posts {ref, text}, and both schedule auto-refresh", async () => {
  const data = sampleInspect();
  const env = createEnv((method, path) => {
    if (method === "GET" && path === "/api/sessions/s%201/inspect") return data;
    if (method === "POST" && path === "/api/sessions/s%201/inspect/tap") return {ok: true};
    if (method === "POST" && path === "/api/sessions/s%201/inspect/type") return {ok: true};
    assert.fail(`unexpected API call: ${method} ${path}`);
  });
  const el = fakeEl("div");
  await env.ui.paneInspect("s 1", {session: {backend: "x86sim"}, can_drive: true}, el);

  // Select element with ref "@e5" and tap it.
  el.querySelectorAll("[data-insp-box]")[2].onclick();
  await el.querySelector("#inspTap").onclick();
  assert.deepEqual(env.calls.at(-1), {
    method: "POST",
    path: "/api/sessions/s%201/inspect/tap",
    body: {ref: "@e5"},
  });
  assert.equal(env.timers.size, 1);
  const [[tapTimerId, tapTimer]] = env.timers;
  assert.equal(tapTimer.ms, 1000);
  env.timers.delete(tapTimerId);
  await tapTimer.fn();
  assert.equal(env.calls.at(-1).method, "GET");
  assert.equal(env.calls.at(-1).path, "/api/sessions/s%201/inspect");

  // Type text into the selected ref element.
  const input = el.querySelector("#inspTypeInput");
  assert.equal(input.getAttribute("type"), "text");
  input.value = "hello world";
  await el.querySelector("#inspTypeForm").onsubmit({preventDefault() {}});
  assert.deepEqual(env.calls.at(-1), {
    method: "POST",
    path: "/api/sessions/s%201/inspect/type",
    body: {ref: "@e5", text: "hello world"},
  });
  assert.equal(input.value, "");
  assert.equal(env.timers.size, 1);

  // Select element without a ref (rect 100, 200, 50, 40 -> center 125, 220) and tap it.
  el.querySelectorAll("[data-insp-box]")[3].onclick();
  await el.querySelector("#inspTap").onclick();
  assert.deepEqual(env.calls.at(-1), {
    method: "POST",
    path: "/api/sessions/s%201/inspect/tap",
    body: {x: 125, y: 220},
  });
});

test("hidden elements cannot be tapped by ref or by coordinates", async () => {
  const data = sampleInspect();
  data.elements[2].visible = false;
  data.elements[3].visible = false;
  const env = createEnv((method, path) => {
    assert.equal(method, "GET");
    assert.equal(path, "/api/sessions/s1/inspect");
    return data;
  });
  const el = fakeEl("div");
  await env.ui.paneInspect("s1", {session: {backend: "android"}, can_drive: true}, el);
  for (const pos of [2, 3]) {
    el.querySelectorAll("[data-insp-box]")[pos].onclick();
    const tap = el.querySelector("#inspTap");
    assert.equal(tap.disabled, true);
    await tap.onclick();
  }
  assert.equal(env.calls.length, 1);
});

test("viewer sees why Inspect needs control without requesting a snapshot", async () => {
  const env = createEnv(() => assert.fail("viewer requested Inspect"));
  const el = fakeEl("div");
  const viewer = {session: {backend: "x86sim", device: "iPhone 16"}, can_drive: false};
  await env.ui.paneInspect("s1", viewer, el);

  assert.deepEqual(env.calls, []);
  assert.equal(el.querySelector("#inspActions"), null);
  assert.equal(el.querySelector("#inspTap"), null);
  assert.equal(el.querySelector("#inspTypeForm"), null);
  assert.equal(el.querySelector("#inspTypeBtn"), null);
  assert.equal(el.querySelector("#inspRefresh"), null);
  assert.equal(el.querySelector("#inspSourceBtn"), null);
  assert.equal(el.querySelector("#inspExportMaestro").getAttribute("href"), "/api/sessions/s1/test-export?format=maestro");
  assert.equal(el.querySelector("#inspExportAppium").getAttribute("href"), "/api/sessions/s1/test-export?format=appium");
  assert.match(el.innerHTML, /Inspect needs control of the session/);

  assert.equal(env.ui.biometricButton(viewer), "");
  const btn = fakeEl("button");
  env.ui.bindBiometric("s1", viewer, btn);
  assert.equal(btn.onclick, undefined);
});

test("biometric menu posts the right {action, kind} per platform, shows busy state and handles errors", async () => {
  let pendingResolve = null;
  let failNext = null;
  const env = createEnv((method, path, body) => {
    assert.equal(method, "POST");
    assert.match(path, /^\/api\/sessions\/[^/]+\/biometric$/);
    if (failNext) {
      const err = failNext;
      failNext = null;
      throw err;
    }
    if (body.action === "enroll" && path.includes("/and1/")) {
      return new Promise(resolve => { pendingResolve = resolve; });
    }
    return {ok: true, message: `${body.action}:${body.kind}`};
  });

  // 1. Standard iOS Face ID device: only Face ID offered.
  const ios = {session: {id: "ios1", backend: "x86sim", device: "iPhone 16 Pro"}, can_drive: true};
  const iosHTML = env.ui.biometricButton(ios);
  assert.match(iosHTML, /class="btn"[^>]*id="aBiometric"/);
  assert.match(iosHTML, /<svg[\s\S]*Biometrics/);
  const iosBtn = fakeEl("button");
  env.ui.bindBiometric("ios1", ios, iosBtn);
  iosBtn.onclick();
  const iosItems = env.menus.at(-1).items.filter(it => it && typeof it === "object" && it.run);
  assert.deepEqual([...iosItems.map(it => it.label)], ["Enroll Face ID", "Matching face", "Non-matching face", "Unenroll"]);
  for (const item of iosItems) await item.run();
  assert.deepEqual(env.calls.slice(-4).map(c => c.body), [
    {action: "enroll", kind: "face"},
    {action: "match", kind: "face"},
    {action: "nomatch", kind: "face"},
    {action: "unenroll", kind: "face"},
  ]);
  assert.deepEqual(env.toasts.slice(-4), [
    {msg: "enroll:face", kind: ""},
    {msg: "match:face", kind: ""},
    {msg: "nomatch:face", kind: ""},
    {msg: "unenroll:face", kind: ""},
  ]);

  // 2. Touch ID iOS device (iPhone SE): offers Touch ID items with kind "touch".
  const se = {session: {id: "ios2", backend: "x86sim", device: "iPhone SE (3rd generation)"}, can_drive: true};
  const seBtn = fakeEl("button");
  env.ui.bindBiometric("ios2", se, seBtn);
  seBtn.onclick();
  const seItems = env.menus.at(-1).items.filter(it => it && typeof it === "object" && it.run);
  const enrollTouch = seItems.find(it => it.label === "Enroll Touch ID");
  assert.ok(enrollTouch, "iPhone SE must offer Touch ID");
  await enrollTouch.run();
  assert.deepEqual(env.calls.at(-1).body, {action: "enroll", kind: "touch"});

  // 3. Optic ID device (Apple Vision Pro): offers Optic ID items with kind "optic".
  const vision = {session: {id: "ios3", backend: "x86sim", device: "Apple Vision Pro"}, can_drive: true};
  const visionBtn = fakeEl("button");
  env.ui.bindBiometric("ios3", vision, visionBtn);
  visionBtn.onclick();
  const visionItems = env.menus.at(-1).items.filter(it => it && typeof it === "object" && it.run);
  const matchOptic = visionItems.find(it => it.label === "Matching optic");
  assert.ok(matchOptic, "Vision Pro must offer Optic ID");
  await matchOptic.run();
  assert.deepEqual(env.calls.at(-1).body, {action: "match", kind: "optic"});

  // 4. Android device: fingerprint labels, kind "", busy state during slow enroll, and error toast.
  const android = {session: {id: "and1", backend: "android", device: "Pixel 8"}, can_drive: true};
  const andBtn = fakeEl("button");
  env.ui.bindBiometric("and1", android, andBtn);
  andBtn.onclick();
  const andItems = env.menus.at(-1).items.filter(it => it && typeof it === "object" && it.run);
  assert.deepEqual([...andItems.map(it => it.label)], ["Enroll fingerprint", "Matching finger", "Non-matching finger", "Unenroll"]);

  const enrolling = andItems[0].run();
  assert.equal(andBtn.disabled, true);
  assert.equal(andBtn.getAttribute("aria-busy"), "true");
  assert.match(andBtn.innerHTML, /class="spin"[\s\S]*Enrolling…/);
  // Clicking while busy does not open another menu.
  const menusBefore = env.menus.length;
  andBtn.onclick();
  assert.equal(env.menus.length, menusBefore);

  pendingResolve({ok: true, message: "Fingerprint enrolled"});
  await enrolling;
  assert.equal(andBtn.disabled, false);
  assert.equal(andBtn.getAttribute("aria-busy"), null);
  assert.match(andBtn.innerHTML, /Biometrics/);
  assert.deepEqual(env.calls.at(-1).body, {action: "enroll", kind: ""});
  assert.deepEqual(env.toasts.at(-1), {msg: "Fingerprint enrolled", kind: ""});

  await andItems[1].run();
  assert.deepEqual(env.calls.at(-1).body, {action: "match", kind: ""});
  await andItems[2].run();
  assert.deepEqual(env.calls.at(-1).body, {action: "nomatch", kind: ""});
  await andItems[3].run();
  assert.deepEqual(env.calls.at(-1).body, {action: "unenroll", kind: ""});

  failNext = new Error("Biometrics unsupported on this engine");
  await andItems[1].run();
  assert.deepEqual(env.toasts.at(-1), {msg: "Biometrics unsupported on this engine", kind: "bad"});
  assert.equal(andBtn.disabled, false);
});

test("failing inspect API shows escaped error text in the pane and allows retry", async () => {
  let fail = true;
  const env = createEnv(() => {
    if (fail) throw new Error("Engine unavailable <503>");
    return sampleInspect();
  });
  const el = fakeEl("div");
  await env.ui.paneInspect("s1", {session: {backend: "x86sim"}, can_drive: true}, el);

  const bodyHTML = el.querySelector("#inspBody").innerHTML;
  assert.match(bodyHTML, /role="alert"/);
  assert.match(bodyHTML, /Engine unavailable &lt;503&gt;/);
  assert.doesNotMatch(bodyHTML, /<503>/);

  // Retry loads the inspector cleanly.
  fail = false;
  await el.querySelector("#inspRetry").onclick();
  assert.equal(el.querySelectorAll("[data-insp-box]").length, 4);

  // Subsequent refresh error keeps existing view and displays error banner.
  fail = true;
  await el.querySelector("#inspRefresh").onclick();
  const errEl = el.querySelector("#inspErr");
  assert.equal(errEl.hidden, false);
  assert.match(errEl.innerHTML, /Engine unavailable &lt;503&gt;/);
  assert.equal(el.querySelectorAll("[data-insp-box]").length, 4);
});
