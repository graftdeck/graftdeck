"use strict";
// viewer.js against a small stand-in DOM and a stand-in of x86sim's engine.js (X86simEngine): the device buttons and
// the Sound button for control and watch-only links, with an engine that plays sound (x86sim 0.13: soundStart /
// soundStop / onAudio) and one that does not.
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const html = fs.readFileSync(path.join(__dirname, "viewer/index.html"), "utf8");
const source = fs.readFileSync(path.join(__dirname, "viewer/viewer.js"), "utf8");

function element(id, attrs = {}) {
  const listeners = {};
  return {
    id, attrs: {...attrs}, hidden: "hidden" in attrs, dataset: {}, disabled: false, title: attrs.title || "", tabIndex: 0,
    classList: {toggle() {}}, style: {},
    addEventListener(type, f) { (listeners[type] ||= []).push(f); },
    fire(type, e = {}) { (listeners[type] || []).forEach(f => f({preventDefault() {}, ...e})); },
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
    hasAttribute(k) { return k in this.attrs; },
    appendChild() {}, focus() {}, setPointerCapture() {}, remove() {},
    set textContent(v) { this._text = v; }, get textContent() { return this._text || ""; },
  };
}

// the bar's children as index.html declares them: tag, id and attributes
function barChildren() {
  const bar = html.slice(html.indexOf('id="bar"'), html.indexOf("</div>", html.indexOf('id="bar"')));
  return [...bar.matchAll(/<(button|span)\b([^>]*)>/g)].map(([, tag, rest]) => {
    const attrs = {};
    for (const [, k, v] of rest.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) attrs[k] = v ?? "";
    const e = element(attrs.id || "", attrs);
    e.tag = tag;
    for (const k of Object.keys(attrs)) if (k.startsWith("data-")) e.dataset[k.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())] = attrs[k];
    return e;
  });
}

function matches(e, sel) {
  if (sel === "button") return e.tag === "button";
  const not = sel.match(/^\[([\w-]+)\]:not\(\[([\w-]+)\]\)$/);
  if (not) return e.hasAttribute(not[1]) && !e.hasAttribute(not[2]);
  const has = sel.match(/^\[([\w-]+)\]$/);
  if (has) return e.hasAttribute(has[1]);
  throw new Error("selector not handled: " + sel);
}

async function viewer({role, sound}) {
  const kids = barChildren();
  const byId = Object.fromEntries(kids.filter(k => k.id).map(k => [k.id, k]));
  const bar = element("bar", {hidden: ""});
  bar.querySelectorAll = sel => kids.filter(k => matches(k, sel));
  for (const id of ["stage", "wrap", "screen", "overlay", "spin", "overlayText", "dots", "pill", "toast", "type", "typeText", "typeCancel"]) byId[id] ||= element(id);
  byId.bar = bar;
  let engine;
  class X86simEngine {
    constructor(o) { this.o = o; this.soundOn = false; this.sent = []; engine = this; }
    fit() {} close() {} send(m) { this.sent.push(m); }
    typeText() {}
  }
  if (sound) {
    X86simEngine.prototype.soundStart = function () { this.soundOn = true; this.o.onAudio(true, false); };
    X86simEngine.prototype.soundStop = function () { this.soundOn = false; this.o.onAudio(false, false); };
  }
  const body = {dataset: {}, classList: {toggle(name, on) { body[name] = on; }}};
  const ctx = {
    document: {getElementById: id => byId[id], documentElement: {dataset: {}}, body, createElement: () => element(""), title: ""},
    location: {search: "?t=link-token&phone=gd-1"}, URLSearchParams, matchMedia: () => ({matches: false, addEventListener() {}}),
    fetch: async () => ({ok: true, status: 200, json: async () => ({role, phone: "gd-1"})}),
    requestAnimationFrame: f => f(), setTimeout, addEventListener() {}, console,
    X86simEngine,
  };
  ctx.window = ctx; ctx.window.parent = ctx;
  vm.runInNewContext(source, ctx);
  for (let i = 0; i < 5 && !engine; i++) await new Promise(r => setImmediate(r));
  assert.ok(engine, "the viewer did not start the engine");
  engine.o.onHello({model: "iPhone 17 Pro", platform: "ios"});
  return {engine, bar, byId, kids, body};
}

test("a control link gets the device buttons and Sound, which starts and stops the device's audio", async () => {
  const {engine, bar, byId, kids, body} = await viewer({role: "control", sound: true});
  assert.equal(bar.hidden, false);
  assert.equal(body["has-bar"], true);
  assert.equal(byId.typeBtn.hidden, false);
  assert.ok(kids.filter(k => k.dataset.hold === "home").every(k => !k.hidden), "Home is hidden");
  const sound = byId.soundBtn;
  assert.equal(sound.hidden, false);
  assert.equal(sound.getAttribute("aria-pressed"), "false");
  sound.fire("click");
  assert.equal(engine.soundOn, true);
  assert.equal(sound.getAttribute("aria-pressed"), "true");
  assert.equal(sound.getAttribute("aria-label"), "Sound off");
  sound.fire("click");
  assert.equal(engine.soundOn, false);
  assert.equal(sound.getAttribute("aria-pressed"), "false");
  assert.equal(sound.title, "Sound on");
});

test("a watch-only link hears the device but gets no device buttons", async () => {
  const {bar, byId, kids} = await viewer({role: "view", sound: true});
  assert.equal(bar.hidden, false);
  assert.equal(byId.soundBtn.hidden, false);
  assert.equal(byId.typeBtn.hidden, true);
  assert.ok(kids.filter(k => "data-ios" in k.attrs || "data-control" in k.attrs).every(k => k.hidden), "a control button shows");
});

test("an engine without sound (x86sim before 0.13) shows no Sound button", async () => {
  const control = await viewer({role: "control", sound: false});
  assert.equal(control.byId.soundBtn.hidden, true);
  assert.equal(control.bar.hidden, false);
  const watch = await viewer({role: "view", sound: false});
  assert.equal(watch.bar.hidden, true);
});
