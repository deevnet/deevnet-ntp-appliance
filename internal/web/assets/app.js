// The NTP appliance's console. It reads /api/v1 and draws itself; it changes
// nothing. Data from the API goes into the page with textContent only.
"use strict";

const READING_MS = 16000;
const state = { range: "1h", series: null, table: false };

// ---------- formatting ----------

function fmtSeconds(s, digits = 1) {
  if (s === null || s === undefined || Number.isNaN(s)) return "–";
  const a = Math.abs(s);
  if (a === 0) return "0 ns";
  if (a < 1e-6) return (s * 1e9).toFixed(digits) + " ns";
  if (a < 1e-3) return (s * 1e6).toFixed(digits) + " µs";
  if (a < 1) return (s * 1e3).toFixed(digits) + " ms";
  return s.toFixed(digits) + " s";
}
function fmtPPM(v) { return v === null || v === undefined ? "–" : v.toFixed(3) + " ppm"; }
function fmtUTC(iso, withDate = true) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "–";
  const s = d.toISOString();
  return withDate ? s.slice(0, 10) + " " + s.slice(11, 19) : s.slice(11, 16);
}
function fixName(m) { return m >= 3 ? "3D" : m === 2 ? "2D" : "None"; }
const LEVEL_TEXT = { green: "Good", amber: "Degraded", red: "Bad" };
const LEVEL_ICON = { green: "✓", amber: "!", red: "✕" };

function el(tag, text, cls) {
  const e = document.createElement(tag);
  if (text !== undefined) e.textContent = text;
  if (cls) e.className = cls;
  return e;
}
function fillTable(id, rows) {
  const tb = document.querySelector(`#${id} tbody`);
  tb.replaceChildren();
  for (const cells of rows) {
    const tr = document.createElement("tr");
    for (const c of cells) {
      if (c instanceof Node) { const td = document.createElement("td"); td.appendChild(c); tr.appendChild(td); }
      else tr.appendChild(el("td", String(c)));
    }
    tb.appendChild(tr);
  }
}
function levelCell(level) { return el("span", LEVEL_TEXT[level] || level || "–", "lvl " + (level || "")); }

async function getJSON(path) {
  const r = await fetch(path, { cache: "no-store" });
  if (!r.ok) throw new Error(path + ": " + r.status);
  return r.json();
}
function css(name) { return getComputedStyle(document.querySelector(".viz-root")).getPropertyValue(name).trim(); }

// ---------- now ----------

function renderState(s) {
  const level = s.health.level;
  const badge = document.getElementById("badge");
  badge.dataset.level = level;
  badge.querySelector(".icon").textContent = LEVEL_ICON[level] || "?";
  badge.querySelector(".label").textContent = LEVEL_TEXT[level] || level;
  const ul = document.getElementById("reasons");
  ul.replaceChildren(...(s.health.reasons || []).map((r) => el("li", r)));

  const chain = document.getElementById("chain");
  chain.replaceChildren(...(s.health.chain || []).map((l) => {
    const li = el("li");
    li.className = l.ok ? "ok" : "bad";
    const mark = el("span", l.ok ? "✓" : "✗");
    mark.className = "mark";
    mark.setAttribute("aria-hidden", "true");
    const name = el("strong", l.name);
    const detail = el("span", ": " + (l.ok ? "" : "broken, ") + l.detail);
    detail.className = "detail";
    li.append(mark, name, detail);
    return li;
  }));

  const sm = s.sample;
  document.getElementById("t-offset").textContent = fmtSeconds(sm.offset);
  document.getElementById("t-jitter").textContent = fmtSeconds(sm.jitter);
  document.getElementById("t-edges").textContent =
    s.pulse_rate == null ? "–" : s.pulse_rate.toFixed(s.pulse_rate < 10 ? 2 : 0);
  document.getElementById("t-stratum").textContent = sm.stratum || "–";
  document.getElementById("t-source").textContent = s.health.source || "–";
  document.getElementById("t-fix").textContent = fixName(s.fix);
  document.getElementById("t-sats").textContent = `${sm.sats_used} / ${sm.sats_seen}`;
  document.getElementById("t-freq").textContent = fmtPPM(sm.freq);
  document.getElementById("updated").textContent = "Last reading " + fmtUTC(s.t) + " UTC.";

  const srcs = (s.chrony && s.chrony.sources) || [];
  fillTable("sources", srcs.map((x) => [
    x.name, x.state, x.stratum, x.reach.toString(8),
    fmtSeconds(x.offset_s), x.samples ? fmtSeconds(x.std_dev_s) : "–",
  ]));
}

function renderClients(c) {
  const note = document.getElementById("clients-note");
  if (!c.updated_at || c.updated_at.startsWith("0001")) {
    note.textContent = "The client list has not been written yet; it is refreshed every minute.";
  } else {
    let t = "As of " + fmtUTC(c.updated_at) + " UTC.";
    if (c.server_stats) t += ` ${c.server_stats.ntp_received} NTP requests received, ${c.server_stats.ntp_dropped} dropped.`;
    if (!c.clients.length) t += " No client has asked for time.";
    note.textContent = t;
  }
  fillTable("clients", c.clients.map((x) => [
    x.address, x.hits, x.dropped,
    x.interval_s === null ? "–" : fmtSeconds(x.interval_s, 0),
    x.last_seen_s === null ? "–" : x.last_seen_s + " s ago",
  ]));
}

function renderEvents(e) {
  fillTable("events", e.events.map((x) => {
    const d = el("span", x.detail);
    return [fmtUTC(x.t), x.kind, x.from || "–", x.to || "–", d];
  }));
  document.querySelectorAll("#events td:last-child").forEach((td) => td.classList.add("wrap"));
}

// ---------- charts ----------

// Axis ticks take their unit from the largest tick and their decimals from the
// step, so neighbouring ticks never print the same.
function secondsTicker(ticks) {
  const big = Math.max(...ticks.map(Math.abs));
  const [mul, unit] = big < 1e-6 ? [1e9, "ns"] : big < 1e-3 ? [1e6, "µs"] : big < 1 ? [1e3, "ms"] : [1, "s"];
  const step = ticks.length > 1 ? Math.abs(ticks[1] - ticks[0]) * mul : 1;
  const dp = Math.max(0, Math.min(6, -Math.floor(Math.log10(step) + 1e-9)));
  return (v) => (v * mul).toFixed(dp) + " " + unit;
}
function ppmTicker(ticks) {
  const step = ticks.length > 1 ? Math.abs(ticks[1] - ticks[0]) : 1;
  const dp = Math.max(0, Math.min(6, -Math.floor(Math.log10(step) + 1e-9)));
  return (v) => v.toFixed(dp) + " ppm";
}
const MEASURES = {
  offset: { fmt: (v) => fmtSeconds(v), ticker: secondsTicker, refs: [] },
  jitter: { fmt: (v) => fmtSeconds(v), ticker: secondsTicker, refs: [{ v: 5e-6, name: "Green limit 5 µs" }, { v: 50e-6, name: "Amber limit 50 µs" }] },
  freq: { fmt: (v) => v.toFixed(4) + " ppm", ticker: ppmTicker, refs: [] },
};

function niceTicks(lo, hi, n = 4) {
  if (lo === hi) { const p = Math.abs(lo) || 1; lo -= p * 0.5; hi += p * 0.5; }
  const span = hi - lo;
  const raw = span / n;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = [1, 2, 5, 10].map((m) => m * mag).find((s) => span / s <= n) || 10 * mag;
  const start = Math.floor(lo / step) * step;
  const ticks = [];
  for (let v = start; v <= hi + step * 0.5; v += step) ticks.push(Number(v.toPrecision(12)));
  return ticks;
}

function setupCanvas(canvas) {
  const dpr = window.devicePixelRatio || 1;
  const w = canvas.clientWidth, h = canvas.clientHeight;
  if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
  }
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  return { ctx, w, h };
}

function drawChart(fig, series, hoverIdx) {
  const measure = fig.dataset.measure;
  const spec = MEASURES[measure];
  const canvas = fig.querySelector("canvas");
  const { ctx, w, h } = setupCanvas(canvas);
  ctx.clearRect(0, 0, w, h);
  const pad = { l: 72, r: 12, t: 8, b: 22 };
  const pts = series.points.filter((p) => p[measure]);
  const x0 = new Date(series.from).getTime(), x1 = new Date(series.to).getTime();
  const X = (t) => pad.l + ((t - x0) / (x1 - x0)) * (w - pad.l - pad.r);

  const text2 = css("--text-secondary"), grid = css("--grid"), axis = css("--axis"), color = css("--series-1");
  ctx.font = "11px system-ui, -apple-system, 'Segoe UI', sans-serif";

  if (!pts.length) {
    ctx.fillStyle = text2;
    ctx.fillText("No data in this range yet", pad.l, h / 2);
    fig._geom = null;
    return;
  }
  let lo = Math.min(...pts.map((p) => p[measure].min)), hi = Math.max(...pts.map((p) => p[measure].max));
  for (const r of spec.refs) if (r.v >= lo && r.v <= hi * 1.5) hi = Math.max(hi, r.v);
  const ticks = niceTicks(lo, hi);
  lo = Math.min(lo, ticks[0]); hi = Math.max(hi, ticks[ticks.length - 1]);
  const Y = (v) => pad.t + (1 - (v - lo) / (hi - lo)) * (h - pad.t - pad.b);

  // Grid and y ticks.
  ctx.lineWidth = 1;
  ctx.textAlign = "right"; ctx.textBaseline = "middle";
  const tickText = spec.ticker(ticks);
  for (const t of ticks) {
    const y = Math.round(Y(t)) + 0.5;
    ctx.strokeStyle = grid; ctx.beginPath(); ctx.moveTo(pad.l, y); ctx.lineTo(w - pad.r, y); ctx.stroke();
    ctx.fillStyle = text2; ctx.fillText(tickText(t), pad.l - 6, y);
  }
  // X ticks: about five, in UTC.
  ctx.textAlign = "center"; ctx.textBaseline = "top";
  const longRange = x1 - x0 > 2 * 86400e3;
  for (let i = 0; i <= 4; i++) {
    const t = x0 + ((x1 - x0) * i) / 4;
    const d = new Date(t).toISOString();
    const label = longRange ? d.slice(5, 10) : d.slice(11, 16);
    ctx.textAlign = i === 0 ? "left" : i === 4 ? "right" : "center";
    ctx.fillStyle = text2; ctx.fillText(label, X(t), h - pad.b + 6);
  }
  ctx.strokeStyle = axis; ctx.beginPath(); ctx.moveTo(pad.l, h - pad.b + 0.5); ctx.lineTo(w - pad.r, h - pad.b + 0.5); ctx.stroke();

  // Contiguous runs: a gap longer than three steps breaks the line.
  const stepMs = (series.step_s || READING_MS / 1000) * 1000;
  const runs = [];
  let run = [];
  for (const p of pts) {
    const t = new Date(p.t).getTime();
    if (run.length && t - run[run.length - 1].tm > 3 * stepMs) { runs.push(run); run = []; }
    run.push({ tm: t, a: p[measure] });
  }
  if (run.length) runs.push(run);

  // Range band, a 10% wash.
  ctx.globalAlpha = 0.10; ctx.fillStyle = color;
  for (const r of runs) {
    if (r.length < 2) continue;
    ctx.beginPath();
    r.forEach((q, i) => (i ? ctx.lineTo(X(q.tm), Y(q.a.max)) : ctx.moveTo(X(q.tm), Y(q.a.max))));
    for (let i = r.length - 1; i >= 0; i--) ctx.lineTo(X(r[i].tm), Y(r[i].a.min));
    ctx.closePath(); ctx.fill();
  }
  ctx.globalAlpha = 1;

  // Reference lines, dashed, under the data line, named at the right.
  for (const r of spec.refs) {
    if (r.v < lo || r.v > hi) continue;
    const y = Y(r.v);
    ctx.setLineDash([6, 4]); ctx.lineWidth = 1.5; ctx.strokeStyle = text2;
    ctx.beginPath(); ctx.moveTo(pad.l, y); ctx.lineTo(w - pad.r, y); ctx.stroke();
    ctx.setLineDash([]);
    ctx.fillStyle = text2; ctx.textAlign = "right"; ctx.textBaseline = "bottom";
    ctx.fillText(r.name, w - pad.r - 2, y - 2);
  }

  // Median line, 2px.
  ctx.strokeStyle = color; ctx.lineWidth = 2; ctx.lineJoin = "round"; ctx.lineCap = "round";
  for (const r of runs) {
    ctx.beginPath();
    r.forEach((q, i) => (i ? ctx.lineTo(X(q.tm), Y(q.a.med)) : ctx.moveTo(X(q.tm), Y(q.a.med))));
    if (r.length === 1) { ctx.arc(X(r[0].tm), Y(r[0].a.med), 2, 0, 2 * Math.PI); }
    ctx.stroke();
  }

  fig._geom = { pts, X, Y, measure, spec };

  // Crosshair and marker at the hovered point.
  if (hoverIdx !== null && hoverIdx !== undefined && pts[hoverIdx]) {
    const p = pts[hoverIdx];
    const x = Math.round(X(new Date(p.t).getTime())) + 0.5;
    ctx.strokeStyle = axis; ctx.lineWidth = 1;
    ctx.beginPath(); ctx.moveTo(x, pad.t); ctx.lineTo(x, h - pad.b); ctx.stroke();
    const y = Y(p[measure].med);
    ctx.fillStyle = css("--surface-1"); ctx.beginPath(); ctx.arc(x, y, 6, 0, 2 * Math.PI); ctx.fill();
    ctx.fillStyle = color; ctx.beginPath(); ctx.arc(x, y, 4, 0, 2 * Math.PI); ctx.fill();
  }
}

function nearestIndex(fig, clientX) {
  const g = fig._geom;
  if (!g) return null;
  const rect = fig.querySelector("canvas").getBoundingClientRect();
  const x = clientX - rect.left;
  let best = null, bd = Infinity;
  g.pts.forEach((p, i) => {
    const d = Math.abs(g.X(new Date(p.t).getTime()) - x);
    if (d < bd) { bd = d; best = i; }
  });
  return best;
}

function showTooltip(fig, idx, clientX, clientY) {
  const tip = document.getElementById("tooltip");
  const g = fig._geom;
  if (!g || idx === null) { tip.hidden = true; return; }
  const p = g.pts[idx], a = p[g.measure];
  tip.replaceChildren();
  const v = el("div", ""); v.appendChild(el("span", "", "key")); v.appendChild(el("span", g.spec.fmt(a.med), "tv"));
  tip.appendChild(v);
  if (a.min !== a.max) tip.appendChild(el("div", `range ${g.spec.fmt(a.min)} to ${g.spec.fmt(a.max)}`, "tl"));
  tip.appendChild(el("div", fmtUTC(p.t) + " UTC" + (p.n > 1 ? ` · ${p.n} readings` : ""), "tl"));
  tip.appendChild(el("div", LEVEL_TEXT[p.level] || p.level, "tl"));
  tip.hidden = false;
  const r = tip.getBoundingClientRect();
  let left = clientX + 14, top = clientY + 14;
  if (left + r.width > window.innerWidth - 8) left = clientX - r.width - 14;
  if (top + r.height > window.innerHeight - 8) top = clientY - r.height - 14;
  tip.style.left = left + "px"; tip.style.top = top + "px";
}

function drawAll(hover) {
  if (!state.series) return;
  document.querySelectorAll(".chart").forEach((fig) => drawChart(fig, state.series, hover && hover.fig === fig ? hover.idx : null));
}

function renderSeriesTable(series) {
  const rows = series.points.slice().reverse().map((p) => [
    fmtUTC(p.t),
    p.offset ? fmtSeconds(p.offset.med) : "–",
    p.offset ? `${fmtSeconds(p.offset.min)} to ${fmtSeconds(p.offset.max)}` : "–",
    p.jitter ? fmtSeconds(p.jitter.med) : "–",
    p.freq ? p.freq.med.toFixed(3) : "–",
    levelCell(p.level),
  ]);
  const tb = document.querySelector("#series-table tbody");
  tb.replaceChildren();
  for (const cells of rows) {
    const tr = document.createElement("tr");
    for (const c of cells) { const td = document.createElement("td"); if (c instanceof Node) td.appendChild(c); else td.textContent = c; tr.appendChild(td); }
    tb.appendChild(tr);
  }
}

function wireCharts() {
  document.querySelectorAll(".chart").forEach((fig) => {
    const canvas = fig.querySelector("canvas");
    canvas.tabIndex = 0;
    canvas.setAttribute("role", "img");
    canvas.setAttribute("aria-label", fig.querySelector("figcaption").textContent + ". The table view has every value.");
    canvas.addEventListener("pointermove", (ev) => {
      const idx = nearestIndex(fig, ev.clientX);
      fig._hover = idx;
      drawAll({ fig, idx });
      showTooltip(fig, idx, ev.clientX, ev.clientY);
    });
    canvas.addEventListener("pointerleave", () => { fig._hover = null; drawAll(null); document.getElementById("tooltip").hidden = true; });
    canvas.addEventListener("keydown", (ev) => {
      const g = fig._geom;
      if (!g || !["ArrowLeft", "ArrowRight"].includes(ev.key)) return;
      ev.preventDefault();
      let idx = fig._hover ?? g.pts.length - 1;
      idx = Math.max(0, Math.min(g.pts.length - 1, idx + (ev.key === "ArrowRight" ? 1 : -1)));
      fig._hover = idx;
      drawAll({ fig, idx });
      const rect = canvas.getBoundingClientRect();
      showTooltip(fig, idx, rect.left + g.X(new Date(g.pts[idx].t).getTime()), rect.top + 20);
    });
    canvas.addEventListener("blur", () => { document.getElementById("tooltip").hidden = true; drawAll(null); });
  });
}

// ---------- sky ----------

let skySats = [];
function drawSky(hoverIdx) {
  const canvas = document.getElementById("sky");
  const { ctx, w, h } = setupCanvas(canvas);
  ctx.clearRect(0, 0, w, h);
  const cx = w / 2, cy = h / 2, R = Math.min(w, h) / 2 - 22;
  const text2 = css("--text-secondary"), grid = css("--grid"), color = css("--series-1"), surface = css("--surface-1");
  ctx.font = "11px system-ui, -apple-system, 'Segoe UI', sans-serif";
  ctx.strokeStyle = grid; ctx.lineWidth = 1;
  for (const el2 of [0, 30, 60]) { ctx.beginPath(); ctx.arc(cx, cy, R * (1 - el2 / 90), 0, 2 * Math.PI); ctx.stroke(); }
  ctx.beginPath(); ctx.moveTo(cx - R, cy); ctx.lineTo(cx + R, cy); ctx.moveTo(cx, cy - R); ctx.lineTo(cx, cy + R); ctx.stroke();
  ctx.fillStyle = text2; ctx.textAlign = "center"; ctx.textBaseline = "middle";
  ctx.fillText("N", cx, cy - R - 11); ctx.fillText("S", cx, cy + R + 11);
  ctx.fillText("E", cx + R + 11, cy); ctx.fillText("W", cx - R - 11, cy);
  const pos = (s) => {
    const r = R * (1 - s.elevation / 90), a = (s.azimuth * Math.PI) / 180;
    return { x: cx + r * Math.sin(a), y: cy - r * Math.cos(a) };
  };
  skySats.forEach((s, i) => {
    const p = pos(s);
    s._p = p;
    ctx.fillStyle = surface; ctx.beginPath(); ctx.arc(p.x, p.y, i === hoverIdx ? 8 : 7, 0, 2 * Math.PI); ctx.fill();
    ctx.beginPath(); ctx.arc(p.x, p.y, i === hoverIdx ? 6 : 5, 0, 2 * Math.PI);
    if (s.used) { ctx.fillStyle = color; ctx.fill(); } else { ctx.strokeStyle = text2; ctx.lineWidth = 2; ctx.stroke(); }
    ctx.fillStyle = text2; ctx.textAlign = "left"; ctx.fillText(String(s.prn), p.x + 9, p.y);
  });
  ctx.textAlign = "left"; ctx.fillStyle = text2;
  ctx.fillText("● in fix   ○ seen", 8, h - 10);
}

function wireSky() {
  const canvas = document.getElementById("sky");
  canvas.addEventListener("pointermove", (ev) => {
    const rect = canvas.getBoundingClientRect();
    const x = ev.clientX - rect.left, y = ev.clientY - rect.top;
    let best = null, bd = 14;
    skySats.forEach((s, i) => { if (!s._p) return; const d = Math.hypot(s._p.x - x, s._p.y - y); if (d < bd) { bd = d; best = i; } });
    drawSky(best);
    const tip = document.getElementById("tooltip");
    if (best === null) { tip.hidden = true; return; }
    const s = skySats[best];
    tip.replaceChildren(el("div", `PRN ${s.prn}`, "tv"), el("div", s.used ? "in the fix" : "seen, not used", "tl"),
      el("div", `elevation ${s.elevation}°, azimuth ${s.azimuth}°`, "tl"), el("div", `signal ${s.signal_dbhz} dB-Hz`, "tl"));
    tip.hidden = false; tip.style.left = ev.clientX + 14 + "px"; tip.style.top = ev.clientY + 14 + "px";
  });
  canvas.addEventListener("pointerleave", () => { drawSky(null); document.getElementById("tooltip").hidden = true; });
}

function renderSky(s) {
  skySats = s.satellites.slice().sort((a, b) => (b.used - a.used) || (b.signal_dbhz - a.signal_dbhz));
  drawSky(null);
  fillTable("sats", skySats.map((x) => [x.prn, x.used ? "yes" : "no", x.elevation + "°", x.azimuth + "°", x.signal_dbhz]));
}

// ---------- loop ----------

async function loadSeries() {
  const charts = document.getElementById("charts");
  charts.classList.add("loading");
  try {
    state.series = await getJSON("/api/v1/series?range=" + state.range);
    drawAll(null);
    if (state.table) renderSeriesTable(state.series);
  } finally {
    charts.classList.remove("loading");
  }
}

async function refresh() {
  const jobs = [
    getJSON("/api/v1/state").then(renderState),
    getJSON("/api/v1/satellites").then(renderSky),
    getJSON("/api/v1/clients").then(renderClients),
    getJSON("/api/v1/events?limit=50").then(renderEvents),
    loadSeries(),
  ];
  const results = await Promise.allSettled(jobs);
  const failed = results.filter((r) => r.status === "rejected");
  if (failed.length) console.warn("refresh:", failed.map((f) => f.reason && f.reason.message));
}

document.addEventListener("DOMContentLoaded", async () => {
  document.getElementById("host").textContent = location.hostname;
  document.querySelectorAll("button.range").forEach((b) => b.addEventListener("click", () => {
    state.range = b.dataset.range;
    document.querySelectorAll("button.range").forEach((x) => x.setAttribute("aria-pressed", String(x === b)));
    loadSeries();
  }));
  const toggle = document.getElementById("table-toggle");
  toggle.addEventListener("click", () => {
    state.table = !state.table;
    toggle.setAttribute("aria-pressed", String(state.table));
    toggle.textContent = state.table ? "Show as charts" : "Show as table";
    document.getElementById("charts").hidden = state.table;
    document.getElementById("series-table").hidden = !state.table;
    if (state.table && state.series) renderSeriesTable(state.series);
    else drawAll(null);
  });
  wireCharts();
  wireSky();
  window.addEventListener("resize", () => { drawAll(null); drawSky(null); });
  try {
    const v = await getJSON("/api/v1/version");
    document.getElementById("version").textContent = `deevnet-ntp-appliance ${v.version} · API ${v.api} · history kept ${Math.round(v.retention_s / 86400)} days`;
  } catch (e) { /* the footer stays empty */ }
  await refresh();
  setInterval(refresh, READING_MS);
});
