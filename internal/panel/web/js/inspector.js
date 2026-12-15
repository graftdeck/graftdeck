"use strict";
// Device inspector pane (screenshot overlay, element tree, attributes, locators, actions,
// page source and test export) and the Biometrics toolbar menu.

const INSP_MASK = "••••";
const BIOMETRIC_BUSY = new Map();

function inspShort(s, max = 48) {
  const clean = String(s ?? "").replace(/\s+/g, " ").trim();
  return clean.length > max ? clean.slice(0, max - 1) + "…" : clean;
}

function inspDepths(elements) {
  const byIndex = new Map();
  elements.forEach((item, pos) => {
    const idx = item && item.index != null ? item.index : pos;
    byIndex.set(idx, item);
  });
  const cache = new Map();
  const depthOf = start => {
    let idx = start;
    const path = [];
    const seen = new Set();
    while (!cache.has(idx)) {
      if (seen.has(idx)) {
        // Treat nodes in a malformed cycle as roots.
        let cyclic;
        do {
          cyclic = path.pop();
          cache.set(cyclic, 0);
        } while (cyclic !== idx);
        break;
      }
      const parent = byIndex.get(idx)?.parent;
      if (parent == null || parent < 0 || parent === idx || !byIndex.has(parent)) {
        cache.set(idx, 0);
        break;
      }
      seen.add(idx);
      path.push(idx);
      idx = parent;
    }
    let depth = cache.get(idx);
    while (path.length) cache.set(path.pop(), ++depth);
    return cache.get(start);
  };
  return elements.map((item, pos) => depthOf(item && item.index != null ? item.index : pos));
}

function inspSummary(item) {
  if (!item) return "";
  if (item.password) {
    const safe = inspShort(item.name || item.label || "");
    return safe ? `${safe} ${INSP_MASK}` : INSP_MASK;
  }
  return inspShort(item.name || item.label || item.text || "");
}

function inspFmt(n, unit, places) {
  const factor = 10 ** places;
  return (Math.round(n * factor) / factor) + unit;
}

function inspBoxCoords(rect, data, img) {
  if (!rect || !(rect.w > 0 && rect.h > 0)) return null;
  const scale = Number(data?.scale) > 0 ? Number(data.scale) : 1;
  const natW = img && img.naturalWidth > 0 ? img.naturalWidth : (Number(data?.width) > 0 ? Number(data.width) * scale : 0);
  const natH = img && img.naturalHeight > 0 ? img.naturalHeight : (Number(data?.height) > 0 ? Number(data.height) * scale : 0);
  if (!(natW > 0 && natH > 0)) return null;
  const r = img && typeof img.getBoundingClientRect === "function" ? img.getBoundingClientRect() : null;
  const dispW = (img && img.clientWidth > 0 ? img.clientWidth : 0) || (r && r.width > 0 ? r.width : 0);
  const dispH = (img && img.clientHeight > 0 ? img.clientHeight : 0) || (r && r.height > 0 ? r.height : 0);
  if (dispW > 0 && dispH > 0) {
    const kx = (scale * dispW) / natW;
    const ky = (scale * dispH) / natH;
    return {
      left: inspFmt(rect.x * kx, "px", 2),
      top: inspFmt(rect.y * ky, "px", 2),
      width: inspFmt(rect.w * kx, "px", 2),
      height: inspFmt(rect.h * ky, "px", 2),
    };
  }
  return {
    left: inspFmt((rect.x * scale / natW) * 100, "%", 4),
    top: inspFmt((rect.y * scale / natH) * 100, "%", 4),
    width: inspFmt((rect.w * scale / natW) * 100, "%", 4),
    height: inspFmt((rect.h * scale / natH) * 100, "%", 4),
  };
}

function inspDetailHTML(item, canDrive) {
  if (!item) {
    return '<div class="empty small"><b>No element selected</b><div>Click a box on the screenshot or an element in the tree.</div></div>';
  }
  const masked = Boolean(item.password);
  const str = v => v ? esc(v) : '<span class="faint">—</span>';
  const secret = () => `<span class="mono">${INSP_MASK}</span>`;
  const bool = v => v == null ? '<span class="faint">—</span>' : v ? "true" : "false";
  const rectStr = item.rect ? `x: ${item.rect.x}, y: ${item.rect.y}, w: ${item.rect.w}, h: ${item.rect.h}` : "";
  const attrEntries = item.attrs && typeof item.attrs === "object" ? Object.entries(item.attrs) : [];
  const attrsHTML = attrEntries.length
    ? `<dl class="insp-attrs-map">${attrEntries.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${masked && /^(text|value)$/i.test(k) ? INSP_MASK : esc(v)}</dd>`).join("")}</dl>`
    : '<span class="faint">—</span>';
  const canTap = item.visible !== false && Boolean(item.ref || (item.rect && item.rect.w > 0 && item.rect.h > 0));
  const actionsHTML = canDrive ? `<div class="insp-actions" id="inspActions">
    <button class="btn sm primary" type="button" id="inspTap"${canTap ? "" : " disabled"}>Tap</button>
    <form class="insp-type-form" id="inspTypeForm">
      <input class="input insp-type-input" id="inspTypeInput" ${masked ? 'type="password" autocomplete="off"' : 'type="text"'} placeholder="Type text…" aria-label="Text to type">
      <button class="btn sm" type="submit" id="inspTypeBtn">Type text</button>
    </form>
  </div>` : "";
  const rows = [
    ["type", str(item.type)],
    ["name", str(item.name)],
    ["label", str(item.label)],
    ["text", masked ? secret() : str(item.text)],
    ["value", masked ? secret() : str(item.value)],
    ["id", str(item.id)],
    ["rect", str(rectStr)],
    ["enabled", bool(item.enabled)],
    ["visible", bool(item.visible)],
    ["selected", bool(item.selected)],
    ["focused", bool(item.focused)],
    ["checked", bool(item.checked)],
    ["clickable", bool(item.clickable)],
    ["attrs", attrsHTML],
  ];
  const locators = Array.isArray(item.locators) ? item.locators : [];
  const locHTML = locators.length
    ? `<div class="insp-locators">${locators.map(loc => {
        const val = String(loc?.value ?? "");
        return `<div class="insp-loc"><div class="insp-loc-head"><b>${esc(loc?.tool || "")}</b>${loc?.strategy ? `<span class="muted small">${esc(loc.strategy)}</span>` : ""}</div>${copyable(val, val.includes("\n"))}</div>`;
      }).join("")}</div>`
    : '<p class="muted small">No locators for this element.</p>';
  return `<div class="insp-detail-head"><h3 class="trunc">${esc(item.type || "Element")}</h3>${item.ref ? `<span class="chip plain mono">${esc(item.ref)}</span>` : ""}${masked ? '<span class="chip warn">password</span>' : ""}</div>
    ${actionsHTML}
    <h4 class="insp-sub">Attributes</h4>
    <table class="insp-attrs"><tbody>${rows.map(([k, v]) => `<tr><th>${esc(k)}</th><td>${v}</td></tr>`).join("")}</tbody></table>
    <h4 class="insp-sub">Locators</h4>
    ${locHTML}`;
}

function paneInspect(id, d, el) {
  if (typeof el._inspCleanup === "function") el._inspCleanup();
  const sid = encodeURIComponent(id);
  const base = `/api/sessions/${sid}`;
  const canDrive = Boolean(d && d.can_drive);
  const exportMaestro = `${base}/test-export?format=maestro`;
  const exportAppium = `${base}/test-export?format=appium`;
  const exportGraftdeck = `${base}/test-export?format=graftdeck`;

  let data = null;
  let selected = -1;
  let hovered = -1;
  let sourceOpen = false;
  let reqSeq = 0;
  let autoTimer = null;
  let ro = null;
  let disposed = false;

  const alive = () => !disposed && el.isConnected !== false;

  const layoutBoxes = () => {
    if (!alive() || !data) return;
    const img = $("#inspImg", el);
    const elements = data.elements || [];
    $$("[data-insp-box]", el).forEach(box => {
      const pos = Number(box.dataset.inspBox);
      const item = elements[pos];
      const coords = inspBoxCoords(item && item.rect, data, img);
      if (!coords || !box.style) return;
      box.style.left = coords.left;
      box.style.top = coords.top;
      box.style.width = coords.width;
      box.style.height = coords.height;
    });
  };

  const cleanup = () => {
    if (disposed) return;
    disposed = true;
    if (autoTimer) { clearTimeout(autoTimer); autoTimer = null; }
    if (ro) { ro.disconnect(); ro = null; }
    if (typeof removeEventListener === "function") removeEventListener("resize", layoutBoxes);
  };
  el.innerHTML = `<div class="insp">
    <div class="insp-bar">
      <div class="insp-meta muted small trunc" id="inspMeta"></div>
      <div class="insp-bar-act">
        ${canDrive ? `<button class="btn sm" type="button" id="inspRefresh">${ic("refresh")}Refresh</button>
        <button class="btn sm" type="button" id="inspSourceBtn" aria-expanded="false">${ic("file")}Page source</button>` : ""}
        <span class="insp-export">
          <span class="muted small">Export as test</span>
          <a class="btn sm" id="inspExportMaestro" href="${esc(exportMaestro)}" download>${ic("download")}Maestro</a>
          <a class="btn sm" id="inspExportAppium" href="${esc(exportAppium)}" download>${ic("download")}Appium</a>
          <a class="btn sm" id="inspExportGraftdeck" href="${esc(exportGraftdeck)}" download>${ic("download")}Graftdeck</a>
        </span>
      </div>
    </div>
    <div id="inspErr" hidden></div>
    <div class="insp-source" id="inspSource" hidden></div>
    <div class="insp-body" id="inspBody"><div class="empty small">${canDrive ? '<span class="spin"></span>' : "Inspect needs control of the session"}</div></div>
  </div>`;

  if (!canDrive) return;
  el._inspCleanup = cleanup;
  if (typeof onLeave === "function") onLeave(cleanup);
  if (typeof addEventListener === "function") addEventListener("resize", layoutBoxes);

  const metaEl = $("#inspMeta", el);
  const refreshBtn = $("#inspRefresh", el);
  const sourceBtn = $("#inspSourceBtn", el);
  const errEl = $("#inspErr", el);
  const sourceEl = $("#inspSource", el);
  const bodyEl = $("#inspBody", el);

  const scheduleRefresh = () => {
    if (autoTimer) clearTimeout(autoTimer);
    autoTimer = setTimeout(() => {
      autoTimer = null;
      return alive() ? load() : undefined;
    }, 1000);
  };

  const syncClasses = () => {
    $$("[data-insp-box]", el).forEach(box => {
      const pos = Number(box.dataset.inspBox);
      if (box.classList) {
        box.classList.toggle("is-hover", pos === hovered);
        box.classList.toggle("is-selected", pos === selected);
      }
    });
    $$("[data-insp-node]", el).forEach(node => {
      const pos = Number(node.dataset.inspNode);
      if (node.classList) {
        node.classList.toggle("is-hover", pos === hovered);
        node.classList.toggle("is-selected", pos === selected);
      }
      if (typeof node.setAttribute === "function") node.setAttribute("aria-selected", String(pos === selected));
    });
  };

  const setHover = pos => {
    hovered = pos;
    syncClasses();
  };

  const renderDetail = () => {
    const detail = $("#inspDetail", el);
    if (!detail) return;
    const item = selected >= 0 && data && Array.isArray(data.elements) ? data.elements[selected] : null;
    detail.innerHTML = inspDetailHTML(item, canDrive);
    if (!item || !canDrive) return;

    const tapBtn = $("#inspTap", detail);
    if (tapBtn) {
      tapBtn.onclick = async () => {
        if (tapBtn.disabled) return;
        const body = item.ref
          ? {ref: item.ref}
          : item.rect ? {x: Math.round(item.rect.x + item.rect.w / 2), y: Math.round(item.rect.y + item.rect.h / 2)} : null;
        if (!body) return;
        tapBtn.disabled = true;
        try {
          await api(`${base}/inspect/tap`, {method: "POST", body});
          toast("Tapped");
          scheduleRefresh();
        } catch (e) {
          toast((e && e.message) || String(e), "bad");
        } finally {
          if (alive()) tapBtn.disabled = false;
        }
      };
    }

    const typeForm = $("#inspTypeForm", detail);
    if (typeForm) {
      typeForm.onsubmit = async e => {
        if (e && typeof e.preventDefault === "function") e.preventDefault();
        const input = $("#inspTypeInput", detail);
        const btn = $("#inspTypeBtn", detail);
        const text = input ? String(input.value) : "";
        if (!text || (btn && btn.disabled)) return;
        const body = item.ref ? {ref: item.ref, text} : {text};
        if (btn) btn.disabled = true;
        try {
          await api(`${base}/inspect/type`, {method: "POST", body});
          if (input) input.value = "";
          toast("Typed text");
          scheduleRefresh();
        } catch (err) {
          toast((err && err.message) || String(err), "bad");
        } finally {
          if (alive() && btn) btn.disabled = false;
        }
      };
    }
  };

  const select = (pos, fromBox) => {
    selected = pos;
    syncClasses();
    renderDetail();
    if (fromBox) {
      const node = $(`[data-insp-node="${pos}"]`, el);
      if (node && typeof node.scrollIntoView === "function") node.scrollIntoView({block: "nearest"});
    }
  };

  const renderData = () => {
    const elements = Array.isArray(data.elements) ? data.elements : [];
    const depths = inspDepths(elements);
    const plat = data.platform === "ios" ? "iOS" : data.platform === "android" ? "Android" : (data.platform || "");
    if (metaEl) metaEl.textContent = [plat, data.app].filter(Boolean).join(" · ");
    if (sourceEl) {
      sourceEl.innerHTML = data.source ? copyable(data.source, true) : '<p class="muted small">No page source returned.</p>';
      sourceEl.hidden = !sourceOpen;
    }
    const boxesHTML = elements.map((item, pos) => {
      const coords = inspBoxCoords(item && item.rect, data, null);
      if (!coords) return "";
      const summary = inspSummary(item);
      const title = [item.type || "Element", summary].filter(Boolean).join(" — ");
      const cls = `insp-box${item.visible === false ? " is-hidden" : ""}${pos === selected ? " is-selected" : ""}`;
      return `<button type="button" class="${cls}" data-insp-box="${pos}" style="left:${coords.left};top:${coords.top};width:${coords.width};height:${coords.height}" title="${esc(title)}" aria-label="${esc(title)}"></button>`;
    }).join("");

    const treeHTML = elements.length
      ? elements.map((item, pos) => {
          const depth = depths[pos] || 0;
          const summary = inspSummary(item);
          return `<button type="button" role="treeitem" class="insp-node${pos === selected ? " is-selected" : ""}" data-insp-node="${pos}" data-depth="${depth}" aria-selected="${pos === selected}" style="padding-left:${8 + depth * 14}px"><span class="insp-type">${esc(item.type || "Element")}</span>${summary ? `<span class="insp-lbl">${esc(summary)}</span>` : ""}${item.ref ? `<span class="insp-ref">${esc(item.ref)}</span>` : ""}</button>`;
        }).join("")
      : '<div class="empty small"><b>No elements found</b><div>The device returned an empty element tree.</div></div>';

    bodyEl.innerHTML = `<div class="insp-grid">
      <div class="insp-stage">
        <div class="insp-shot-wrap">
          <img class="insp-shot" id="inspImg" src="${esc(data.screenshot || "")}" alt="Device screen">
          <div class="insp-overlay" id="inspOverlay">${boxesHTML}</div>
        </div>
      </div>
      <div class="insp-side">
        <div class="insp-tree-wrap">
          <div class="insp-tree-head"><h3>Elements</h3><span class="muted small">${elements.length}</span></div>
          <div class="insp-tree" id="inspTree" role="tree">${treeHTML}</div>
        </div>
        <div class="insp-detail" id="inspDetail"></div>
      </div>
    </div>`;

    const img = $("#inspImg", el);
    if (ro) { ro.disconnect(); ro = null; }
    if (img) {
      img.onload = layoutBoxes;
      if (typeof ResizeObserver === "function") {
        ro = new ResizeObserver(layoutBoxes);
        ro.observe(img);
      }
    }

    $$("[data-insp-box]", el).forEach(box => {
      const pos = Number(box.dataset.inspBox);
      box.onmouseenter = () => setHover(pos);
      box.onmouseleave = () => { if (hovered === pos) setHover(-1); };
      box.onclick = () => select(pos, true);
    });
    $$("[data-insp-node]", el).forEach(node => {
      const pos = Number(node.dataset.inspNode);
      node.onmouseenter = () => setHover(pos);
      node.onmouseleave = () => { if (hovered === pos) setHover(-1); };
      node.onclick = () => select(pos, false);
    });

    layoutBoxes();
    renderDetail();
  };

  const showError = msg => {
    const html = `<div class="banner bad insp-error" role="alert">${ic("warn")}<span>${esc(msg)}</span><button class="btn sm" type="button" id="inspRetry">Retry</button></div>`;
    if (data) {
      errEl.hidden = false;
      errEl.innerHTML = html;
      const retry = $("#inspRetry", errEl);
      if (retry) retry.onclick = load;
    } else {
      errEl.hidden = true;
      errEl.innerHTML = "";
      bodyEl.innerHTML = html;
      const retry = $("#inspRetry", bodyEl);
      if (retry) retry.onclick = load;
    }
  };

  const load = async () => {
    const seq = ++reqSeq;
    if (autoTimer) { clearTimeout(autoTimer); autoTimer = null; }
    if (refreshBtn) refreshBtn.disabled = true;
    try {
      const next = await api(`${base}/inspect`);
      if (!alive() || seq !== reqSeq) return;
      const prev = selected >= 0 && data && Array.isArray(data.elements) ? data.elements[selected] : null;
      data = next || {elements: []};
      hovered = -1;
      if (prev && Array.isArray(data.elements)) {
        const match = prev.ref
          ? data.elements.findIndex(x => x && x.ref === prev.ref)
          : prev.id ? data.elements.findIndex(x => x && x.id === prev.id && x.type === prev.type) : -1;
        selected = match;
      } else {
        selected = -1;
      }
      errEl.hidden = true;
      errEl.innerHTML = "";
      renderData();
    } catch (e) {
      if (!alive() || seq !== reqSeq) return;
      showError((e && e.message) || String(e) || "Could not load inspector data.");
    } finally {
      if (alive() && seq === reqSeq && refreshBtn) refreshBtn.disabled = false;
    }
  };

  if (refreshBtn) refreshBtn.onclick = load;
  if (sourceBtn) {
    sourceBtn.onclick = () => {
      sourceOpen = !sourceOpen;
      sourceEl.hidden = !sourceOpen;
      if (typeof sourceBtn.setAttribute === "function") sourceBtn.setAttribute("aria-expanded", String(sourceOpen));
    };
  }

  return load();
}

// ---------- biometrics toolbar menu ----------

function biometricKinds(d) {
  if (d?.session?.backend === "android") return ["android"];
  const dev = String(d?.session?.device || "");
  const kinds = [];
  if (/vision/i.test(dev)) kinds.push("optic");
  if (/\biphone\s*(se|5s|[678])\b/i.test(dev) || /\bipad\s*(mini|air)\b/i.test(dev) || (/\bipad\b/i.test(dev) && !/\bipad\s*pro\b/i.test(dev))) {
    kinds.push("touch");
  }
  kinds.push("face");
  return kinds;
}

function setBiometricBusy(el, busyText) {
  if (!el) return;
  el.disabled = Boolean(busyText);
  if (el.dataset) {
    if (busyText) el.dataset.busy = "1";
    else delete el.dataset.busy;
  }
  if (typeof el.setAttribute === "function") {
    if (busyText) el.setAttribute("aria-busy", "true");
    else if (typeof el.removeAttribute === "function") el.removeAttribute("aria-busy");
  }
  el.innerHTML = busyText
    ? `<span class="spin" aria-hidden="true"></span><span class="lbl">${esc(busyText)}</span>`
    : `${ic("key")}<span class="lbl">Biometrics</span>`;
}

async function runBiometric(id, button, action, kind, busyText = "Biometrics…") {
  if (BIOMETRIC_BUSY.has(id)) return;
  BIOMETRIC_BUSY.set(id, busyText);
  setBiometricBusy(button, busyText);
  try {
    const res = await api(`/api/sessions/${encodeURIComponent(id)}/biometric`, {
      method: "POST",
      body: {action, kind},
    });
    toast((res && res.message) || "Done");
  } catch (e) {
    toast((e && e.message) || String(e), "bad");
  } finally {
    BIOMETRIC_BUSY.delete(id);
    const current = (typeof $ === "function" && $("#aBiometric")) || button;
    setBiometricBusy(current, "");
    if (button && button !== current) setBiometricBusy(button, "");
  }
}

function biometricItems(id, d, button) {
  const kinds = biometricKinds(d);
  if (kinds[0] === "android") {
    return [
      {head: "Fingerprint"},
      {label: "Enroll fingerprint", run: () => runBiometric(id, button, "enroll", "", "Enrolling…")},
      {label: "Matching finger", run: () => runBiometric(id, button, "match", "")},
      {label: "Non-matching finger", run: () => runBiometric(id, button, "nomatch", "")},
      "-",
      {label: "Unenroll", run: () => runBiometric(id, button, "unenroll", "")},
    ];
  }
  const sections = {
    face: [
      {head: "Face ID"},
      {label: "Enroll Face ID", run: () => runBiometric(id, button, "enroll", "face", "Enrolling…")},
      {label: "Matching face", run: () => runBiometric(id, button, "match", "face")},
      {label: "Non-matching face", run: () => runBiometric(id, button, "nomatch", "face")},
      {label: "Unenroll", run: () => runBiometric(id, button, "unenroll", "face")},
    ],
    touch: [
      {head: "Touch ID"},
      {label: "Enroll Touch ID", run: () => runBiometric(id, button, "enroll", "touch", "Enrolling…")},
      {label: "Matching finger", run: () => runBiometric(id, button, "match", "touch")},
      {label: "Non-matching finger", run: () => runBiometric(id, button, "nomatch", "touch")},
      {label: "Unenroll", run: () => runBiometric(id, button, "unenroll", "touch")},
    ],
    optic: [
      {head: "Optic ID"},
      {label: "Enroll Optic ID", run: () => runBiometric(id, button, "enroll", "optic", "Enrolling…")},
      {label: "Matching optic", run: () => runBiometric(id, button, "match", "optic")},
      {label: "Non-matching optic", run: () => runBiometric(id, button, "nomatch", "optic")},
      {label: "Unenroll", run: () => runBiometric(id, button, "unenroll", "optic")},
    ],
  };
  const out = [];
  kinds.forEach((k, i) => {
    if (i > 0) out.push("-");
    out.push(...sections[k]);
  });
  return out;
}

function biometricButton(d) {
  if (!d || !d.can_drive) return "";
  const busy = d.session?.id ? BIOMETRIC_BUSY.get(d.session.id) : "";
  return `<button class="btn" id="aBiometric" type="button" title="Biometrics" aria-haspopup="menu"${busy ? ' disabled data-busy="1" aria-busy="true"' : ""}>${busy ? `<span class="spin" aria-hidden="true"></span><span class="lbl">${esc(busy)}</span>` : `${ic("key")}<span class="lbl">Biometrics</span>`}</button>`;
}

function bindBiometric(id, d, button) {
  if (!button || !d || !d.can_drive) return;
  const make = btn => biometricItems(id, d, btn || button);
  if (typeof MENUS !== "undefined") MENUS.biometric = make;
  button.onclick = e => {
    if (e && typeof e.preventDefault === "function") e.preventDefault();
    if (e && typeof e.stopPropagation === "function") e.stopPropagation();
    if (button.disabled || BIOMETRIC_BUSY.has(id)) return;
    openMenu(button, make(button));
  };
}
