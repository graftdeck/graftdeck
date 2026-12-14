"use strict";
// Graftdeck's device viewer. The page is opened as <viewer path>/?t=<link token>&phone=<device>[&theme=light|dark].
// It draws one device's screen with x86sim's own screen engine (/engine.js: the socket, the decoder, touches and keys)
// and adds a slim bar of device buttons. What a button sends was read from x86sim's own page (x86sim 0.12.6):
// {t:"button", n:"home"|"lock"|"volup"|"voldown", d:true|false} and {t:"rotate", dir:"left"|"right"}.
(() => {
  const TAP_MS = 120; // how long a button stays down when it is pressed from the keyboard
  const RETRY_MS = [1000, 2000, 4000, 8000]; // waits before asking again when the device server does not answer at the start
  const NARROW = "(max-width: 560px)"; // the frame width under which the bar lies under the screen (viewer.css has the same)
  const TOAST_MS = 4000;
  const TEXT = {connecting: "Connecting…", reconnecting: "Reconnecting…", off: "The device is off.",
    expired: "This link has expired. Open the simulator again from the panel.", gone: "The device server does not answer.",
    engine: "This device server has no screen engine this viewer can use."};

  const el = id => document.getElementById(id);
  const q = new URLSearchParams(location.search);
  const token = q.get("t") || "", phone = q.get("phone") || "";
  const theme = q.get("theme");
  if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;

  const stage = el("stage"), wrap = el("wrap"), canvas = el("screen"), overlay = el("overlay"), bar = el("bar");
  const narrow = matchMedia(NARROW);
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  let engine = null, screen = "connecting";

  function toast(msg) {
    const d = document.createElement("div"); d.textContent = msg; el("toast").appendChild(d);
    setTimeout(() => d.remove(), TOAST_MS);
  }
  // show is the screen's state: connecting | live | reconnecting | off | expired (the engine's), gone | engine (ours)
  function show(state) {
    screen = state;
    const t = TEXT[state] || "";
    overlay.hidden = !t;
    el("overlayText").textContent = t;
    el("spin").hidden = state !== "connecting" && state !== "reconnecting";
    document.body.dataset.screen = state;
    bar.querySelectorAll("button").forEach(b => { b.disabled = state !== "live"; });
    if (state !== "live") closeType();
    else if (window.parent !== window) {
      // No link data crosses origins. Let the panel keep its old frame until this one is live.
      requestAnimationFrame(() => {
        if (screen === "live") window.parent.postMessage("graftdeck-live", "*");
      });
    }
  }

  // who the link is: null when the device server refuses it
  async function whoAmI() {
    for (let i = 0; ; i++) {
      try {
        const r = await fetch("../api/me", {headers: {Authorization: "Bearer " + token}, cache: "no-store", credentials: "omit"});
        if (r.status === 401 || r.status === 403) return null;
        if (r.ok) return await r.json();
        throw new Error("status " + r.status);
      } catch (e) {
        if (i >= RETRY_MS.length) throw e;
        show("reconnecting");
        await sleep(RETRY_MS[i]);
      }
    }
  }

  // ---- the bar
  // A control link gets the device buttons; anyone gets Sound when the device server's engine plays sound (x86sim
  // 0.13 and later: soundStart / soundStop).
  function setBar(control, platform) {
    const sound = !!engine && typeof engine.soundStart === "function";
    const on = control || sound;
    bar.hidden = !on;
    document.body.classList.toggle("has-bar", on);
    // Home, the volume keys and Rotate are an iPhone's and an iPad's; other devices keep "Type text"
    bar.querySelectorAll("[data-ios]").forEach(b => { b.hidden = !control || platform !== "ios"; });
    bar.querySelectorAll("[data-control]:not([data-sound])").forEach(b => { b.hidden = !control; });
    bar.querySelectorAll("[data-sound]").forEach(b => { b.hidden = !sound || (b.hasAttribute("data-control") && !control); });
    if (engine) engine.fit();
  }
  function setSound(on) {
    const b = el("soundBtn"), label = on ? "Sound off" : "Sound on";
    b.setAttribute("aria-pressed", on ? "true" : "false");
    b.title = label; b.setAttribute("aria-label", label);
  }
  function bindBar() {
    bar.querySelectorAll("[data-hold]").forEach(b => {
      const name = b.dataset.hold; let down = false;
      const set = d => { if (down === d || !engine) return; down = d; b.classList.toggle("down", d); engine.send({t: "button", n: name, d}); };
      b.addEventListener("pointerdown", e => { e.preventDefault(); try { b.setPointerCapture(e.pointerId); } catch (x) {} set(true); });
      for (const t of ["pointerup", "pointercancel", "lostpointercapture"]) b.addEventListener(t, () => set(false));
      b.addEventListener("keydown", e => { if ((e.key === "Enter" || e.key === " ") && !e.repeat) { e.preventDefault(); set(true); setTimeout(() => set(false), TAP_MS); } });
      b.addEventListener("click", e => e.preventDefault());
    });
    bar.querySelectorAll("[data-rotate]").forEach(b => b.addEventListener("click", () => { if (engine) engine.send({t: "rotate", dir: b.dataset.rotate}); }));
    el("typeBtn").addEventListener("click", () => (el("type").hidden ? openType() : closeType()));
    el("soundBtn").addEventListener("click", () => {
      if (!engine) return;
      if (engine.soundOn) engine.soundStop(); else engine.soundStart();
      if (canvas.tabIndex === 0) canvas.focus({preventScroll: true});
    });
    el("typeCancel").addEventListener("click", () => { closeType(); canvas.focus({preventScroll: true}); });
    el("type").addEventListener("submit", e => { e.preventDefault(); sendType(); });
    el("typeText").addEventListener("keydown", e => {
      if (e.key === "Escape") { e.preventDefault(); closeType(); canvas.focus({preventScroll: true}); }
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); sendType(); }
    });
  }
  function openType() { el("type").hidden = false; el("typeText").focus(); }
  function closeType() { el("type").hidden = true; }
  function sendType() {
    const t = el("typeText").value;
    if (t && engine && screen === "live") { engine.typeText(t); el("typeText").value = ""; }
    closeType(); canvas.focus({preventScroll: true});
  }

  async function start() {
    show("connecting");
    if (typeof window.X86simEngine !== "function") { show("engine"); return; }
    let me;
    try { me = await whoAmI(); } catch (e) { show("gone"); return; }
    if (!me) { show("expired"); return; }
    const control = me.role === "control";
    el("pill").hidden = control;
    document.body.classList.toggle("watch", !control);
    canvas.tabIndex = control ? 0 : -1;
    window.x86simToken = token; // the engine adds it to its socket's address
    bindBar();
    engine = new window.X86simEngine({
      id: phone || me.phone, canvas, stage, wrap, overlay, dots: el("dots"), control,
      toolsWidth: () => (bar.hidden || narrow.matches ? 0 : bar.offsetWidth),
      onScreen: show,
      onAudio: on => setSound(on),
      onHello: info => {
        const name = info.model || "Device";
        document.title = name; canvas.setAttribute("aria-label", name + " screen");
        setBar(control, info.platform);
      },
      toast,
    });
    narrow.addEventListener("change", () => engine.fit());
    addEventListener("pagehide", () => engine.close());
    if (control) canvas.focus({preventScroll: true});
  }
  start();
})();
