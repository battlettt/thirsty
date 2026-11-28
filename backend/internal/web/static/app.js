"use strict";
// Dashboard: plant cards, a history chart with the forecast drawn forward to
// the dry line, and the notification log. Plain SVG, no chart library.

const $ = (s) => document.querySelector(s);
const state = { devices: [], selected: null, hours: 96 };

const fmtTime = (t) =>
  new Date(t).toLocaleString(undefined, { weekday: "short", hour: "numeric", minute: "2-digit" });

function ago(t) {
  const m = Math.round((Date.now() - new Date(t)) / 60000);
  if (m < 2) return "just now";
  if (m < 90) return `${m} min ago`;
  const h = Math.round(m / 60);
  return h < 48 ? `${h} h ago` : `${Math.round(h / 24)} d ago`;
}

function status(d) {
  const f = d.forecast;
  if (f.state === "dry") return { cls: "dry", text: "Dry: water today" };
  if (f.state === "learning") return { cls: "learn", text: "Learning this plant" };
  if (f.state === "steady" || !f.cross_at) return { cls: "ok", text: "Not drying" };
  const h = (new Date(f.cross_at) - new Date(f.at)) / 3.6e6;
  if (h <= 24) return { cls: "soon", text: h < 1.5 ? "Water within the hour" : `Water in ~${Math.round(h)} h` };
  return { cls: "ok", text: `Fine for ~${(h / 24).toFixed(h < 72 ? 1 : 0)} days` };
}

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  for (const k of kids) e.append(k);
  return e;
}

function renderCards() {
  const box = $("#plants");
  box.replaceChildren();
  for (const d of state.devices) {
    const s = status(d);
    const m = d.moisture ?? d.forecast.level;
    const b = el("button", { class: "plant", "aria-pressed": String(d.id === state.selected) });
    const gauge = el("div", { class: "gauge" }, el("i"), el("b"));
    gauge.querySelector("i").style.width = `${Math.max(0, Math.min(100, m))}%`;
    gauge.querySelector("b").style.left = `${d.forecast.threshold}%`;
    const pct = el("div", { class: "pct" }, `${m == null ? "?" : Math.round(m)}`, el("small", {}, "% moist"));
    b.append(
      el("div", { class: "row" }, el("span", { class: "name" }, d.id), el("span", { class: `chip ${s.cls}` }, s.text)),
      pct,
      gauge,
      el("div", { class: "foot" },
        el("span", {}, `${d.temp_c == null ? "?" : d.temp_c.toFixed(1)} °C · ${d.lux ?? "?"} lux`),
        el("span", {}, ago(d.last_upload_at))),
    );
    b.addEventListener("click", () => select(d.id));
    box.append(b);
  }
  const thirsty = state.devices.filter((d) => ["soon", "dry"].includes(status(d).cls)).length;
  $("#summary").textContent =
    state.devices.length === 0
      ? "No plants yet. Start a device or the simulator (make sim)."
      : thirsty === 0
        ? `${state.devices.length} plants, none need water in the next day.`
        : `${state.devices.length} plants, ${thirsty} need${thirsty === 1 ? "s" : ""} water within a day.`;
}

const NS = "http://www.w3.org/2000/svg";
function svg(tag, attrs) {
  const e = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

function drawChart(d, hist) {
  const g = $("#chart");
  g.replaceChildren();
  const W = g.clientWidth || 800, H = 280, L = 42, R = 10, T = 10, B = 24;
  g.setAttribute("viewBox", `0 0 ${W} ${H}`);
  const f = d.forecast;
  const last = new Date(f.at).getTime();
  const t0 = last - state.hours * 3.6e6;
  let t1 = last;
  const cross = f.cross_at ? new Date(f.cross_at).getTime() : null;
  if (cross && cross - last < 4 * 86400e3) t1 = Math.max(last + 6 * 3.6e6, cross + 3 * 3.6e6);
  const x = (t) => L + ((t - t0) / (t1 - t0)) * (W - L - R);
  const y = (m) => T + (1 - m / 100) * (H - T - B);
  const css = (v) => getComputedStyle(document.documentElement).getPropertyValue(v).trim();

  // light as soft bars behind everything
  const maxLux = Math.max(1000, ...hist.map((p) => p.l || 0));
  const step = hist.length > 1 ? x(new Date(hist[1].t)) - x(new Date(hist[0].t)) : 2;
  for (const p of hist) {
    if (!p.l) continue;
    const h = (p.l / maxLux) * 50;
    g.append(svg("rect", { x: x(new Date(p.t)), y: H - B - h, width: Math.max(1, step), height: h, fill: css("--sun") }));
  }
  for (const m of [0, 25, 50, 75, 100]) {
    g.append(svg("line", { x1: L, x2: W - R, y1: y(m), y2: y(m), stroke: css("--grid") }));
    const t = svg("text", { x: L - 6, y: y(m) + 4, "text-anchor": "end" });
    t.textContent = `${m}%`;
    g.append(t);
  }
  for (let t = Math.ceil(t0 / 86400e3) * 86400e3; t < t1; t += 86400e3) {
    const lbl = svg("text", { x: x(t) + 3, y: H - 6 });
    lbl.textContent = new Date(t).toLocaleDateString(undefined, { weekday: "short", day: "numeric" });
    g.append(svg("line", { x1: x(t), x2: x(t), y1: T, y2: H - B, stroke: css("--grid") }), lbl);
  }
  if (last < t1) {
    g.append(svg("rect", { x: x(last), y: T, width: x(t1) - x(last), height: H - T - B, fill: css("--grid"), opacity: 0.45 }));
  }
  g.append(svg("line", { x1: L, x2: W - R, y1: y(f.threshold), y2: y(f.threshold), stroke: css("--dry"), "stroke-width": 1.5 }));

  const pts = hist.filter((p) => p.m != null).map((p) => `${x(new Date(p.t)).toFixed(1)},${y(p.m).toFixed(1)}`);
  if (pts.length) g.append(svg("polyline", { points: pts.join(" "), fill: "none", stroke: css("--water"), "stroke-width": 2, "stroke-linejoin": "round" }));

  if (cross && f.lambda_per_hour > 0 && f.basis) {
    const fc = [];
    for (let t = last; t <= Math.min(cross, t1); t += 1800e3) {
      // level at "last" back-solved from the crossing, so the curve ends on the line
      const m = f.residual + (f.threshold - f.residual) * Math.exp(f.lambda_per_hour * ((cross - t) / 3.6e6));
      fc.push(`${x(t).toFixed(1)},${y(Math.min(100, m)).toFixed(1)}`);
    }
    g.append(svg("polyline", { points: fc.join(" "), fill: "none", stroke: css("--water"), "stroke-width": 2, "stroke-dasharray": "5 4" }));
    if (cross <= t1) {
      g.append(svg("circle", { cx: x(cross), cy: y(f.threshold), r: 4.5, fill: css("--dry") }));
    }
  }
}

function renderFacts(d) {
  const f = d.forecast;
  const facts = [
    ["Dry around", f.cross_at ? fmtTime(f.cross_at) : f.state === "dry" ? "now" : "not yet known"],
    ["Forecast from", f.basis === "fit" ? "this watering cycle" : f.basis === "prior" ? "last cycle's rate" : "not enough data"],
    ["Readings, last 24 h", `${d.readings_24h} of 96`],
    ["Battery", d.battery_mv ? `${(d.battery_mv / 1000).toFixed(2)} V` : "?"],
    ["Lost to full buffer", String(d.dropped)],
    ["Firmware", d.firmware],
  ];
  $("#facts").replaceChildren(...facts.map(([k, v]) => el("div", { class: "fact" }, el("span", {}, k), el("strong", {}, v))));
}

async function select(id) {
  state.selected = id;
  renderCards();
  const d = state.devices.find((x) => x.id === id);
  if (!d) return;
  $("#detail").hidden = false;
  $("#d-name").textContent = d.id;
  $("#d-meta").textContent = `Last reading ${fmtTime(d.last_seen)}, uploaded ${ago(d.last_upload_at)}`;
  const hist = await fetch(`api/devices/${encodeURIComponent(id)}/history?hours=${state.hours}&to=${encodeURIComponent(d.last_seen)}`).then((r) => r.json());
  drawChart(d, hist || []);
  renderFacts(d);
}

async function loadAlerts() {
  const list = await fetch("api/alerts").then((r) => r.json());
  const ol = $("#alerts");
  if (!list || !list.length) {
    ol.replaceChildren(el("li", { class: "empty" }, "Nothing yet. Alerts appear here and on your phone."));
    return;
  }
  ol.replaceChildren(
    ...list.map((a) =>
      el("li", { class: a.kind },
        el("span", {}, a.message),
        el("time", { datetime: a.at }, `${fmtTime(a.at)}${a.delivered_at ? " · sent" : a.delivery_error ? " · not delivered" : ""}`))),
  );
}

async function refresh() {
  try {
    state.devices = (await fetch("api/devices").then((r) => r.json())) || [];
    if (!state.selected && state.devices.length) {
      const urgent = state.devices.find((d) => ["soon", "dry"].includes(status(d).cls));
      state.selected = (urgent || state.devices[0]).id;
    }
    renderCards();
    if (state.selected) await select(state.selected);
    await loadAlerts();
  } catch (e) {
    $("#summary").textContent = "Cannot reach the backend.";
  }
}

document.querySelectorAll(".ranges button").forEach((b) =>
  b.addEventListener("click", () => {
    document.querySelectorAll(".ranges button").forEach((x) => x.classList.toggle("on", x === b));
    state.hours = Number(b.dataset.h);
    if (state.selected) select(state.selected);
  }),
);
window.addEventListener("resize", () => state.selected && select(state.selected));
refresh();
setInterval(refresh, 30000);
