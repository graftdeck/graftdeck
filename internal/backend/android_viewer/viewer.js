"use strict";

const screen = document.querySelector("#screen");
const status = document.querySelector("#status");
const form = document.querySelector("form");
const text = document.querySelector("#text");
const query = new URLSearchParams(location.search);
query.delete("theme");
const endpoint = name => name + "?" + query;
let frameURL, driving = false, start, pending = Promise.resolve();

async function refresh() {
  let next;
  try {
    const r = await fetch(endpoint("screen"), {signal: AbortSignal.timeout(12000)});
    if (r.status === 404) {
      screen.hidden = form.hidden = true;
      status.hidden = false;
      status.textContent = "This screen link expired or was revoked.";
      return;
    }
    if (!r.ok) throw new Error("Waiting for the Android screen…");
    driving = r.headers.get("X-Graftdeck-Control") === "1";
    next = URL.createObjectURL(await r.blob());
    const probe = new Image();
    probe.src = next;
    await probe.decode();
    screen.src = next;
    screen.hidden = false;
    form.hidden = !driving;
    if (!frameURL) {
      status.hidden = true;
      const parentOrigin = document.referrer ? new URL(document.referrer).origin : "*";
      if (parent !== window) parent.postMessage("graftdeck-live", parentOrigin);
    }
    if (frameURL) URL.revokeObjectURL(frameURL);
    frameURL = next;
  } catch (err) {
    if (next) URL.revokeObjectURL(next);
    if (!frameURL) status.textContent = err.message;
  }
  setTimeout(refresh, document.hidden ? 1000 : 350);
}

function send(event) {
  if (!driving) return;
  const dispatch = async () => {
    try {
      const r = await fetch(endpoint("input"), {
        method: "POST", headers: {"Content-Type": "application/json"},
        body: JSON.stringify(event), signal: AbortSignal.timeout(12000),
      });
      if (!r.ok) throw new Error(await r.text());
      status.hidden = true;
    } catch (err) {
      status.textContent = err.message;
      status.hidden = false;
    }
  };
  pending = pending.then(dispatch);
}

function point(e) {
  const p = screen.getBoundingClientRect();
  const coord = (x, size, pixels) => Math.min(pixels - 1, Math.max(0, Math.floor(x * pixels / size)));
  return [coord(e.clientX - p.left, p.width, screen.naturalWidth), coord(e.clientY - p.top, p.height, screen.naturalHeight)];
}
screen.addEventListener("pointerdown", e => {
  if (!driving || !e.isPrimary || e.button !== 0 || !screen.naturalWidth) return;
  start = {id: e.pointerId, point: point(e), time: performance.now()};
  screen.setPointerCapture(e.pointerId);
});
screen.addEventListener("pointerup", e => {
  if (!start || e.pointerId !== start.id) return;
  const [x1, y1] = start.point, [x2, y2] = point(e);
  const duration = Math.max(1, Math.min(5000, Math.round(performance.now() - start.time)));
  start = undefined;
  if (Math.hypot(x2 - x1, y2 - y1) <= 8 && duration < 500) send({type: "tap", x: x1, y: y1});
  else send({type: "swipe", x1, y1, x2, y2, duration_ms: duration});
});
screen.addEventListener("pointercancel", e => { if (start?.id === e.pointerId) start = undefined; });
form.querySelectorAll("[data-key]").forEach(b => b.addEventListener("click", () => send({type: "key", key: b.dataset.key})));
form.addEventListener("submit", e => {
  e.preventDefault();
  if (text.value) send({type: "type", text: text.value});
  text.value = "";
});
window.addEventListener("keydown", e => {
  if (!driving || e.target === text || e.target.matches?.("button") || e.metaKey || e.ctrlKey || e.altKey) return;
  if (e.key.length === 1) send({type: "type", text: e.key});
  else if (["Enter", "Escape", "Backspace", "Delete", "Tab", "Home", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].includes(e.key)) send({type: "key", key: e.key});
  else return;
  e.preventDefault();
});
refresh();
