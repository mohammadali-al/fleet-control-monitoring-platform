// Framework-free helpers for the Monitor page charts (Live and History):
// one line per (agent, probe type), colour = agent, line style = probe type,
// failed probes as a baseline cross, non-2xx responses as a diamond.
//
// Chart.js is the vendored global (see ./chartjs.js); nothing here imports it.

/** Line style per probe type (Chart.js borderDash). Solid HTTP, dashed TCP, dotted ICMP. */
export const PROBE_STYLES = {
  http: { label: 'HTTP(S)', dash: [] },
  tcp: { label: 'TCP', dash: [8, 4] },
  icmp: { label: 'ICMP', dash: [2, 4] },
  dns: { label: 'DNS', dash: [8, 3, 2, 3] },
};
export const PROBE_ORDER = ['http', 'tcp', 'icmp', 'dns'];

/** Number of distinct agent colours (--agent-1..8 in components.css). */
export const AGENT_COLORS = 8;

/** Inner plot inset (px) the Y scale is fixed to, so the DOM command overlay can line up. */
export const PLOT_INSET_L = 76;
export const PLOT_INSET_R = 10;

/** Per-series point cap before the line is thinned (markers are never thinned). */
const MAX_LINE_POINTS = 2000;

/** Live Y axis never tops out below this (ms); it only grows once a value exceeds it. */
export const LIVE_Y_FLOOR_MS = 3500;

/**
 * Live Y-axis suggested max: a fixed 3.5 s floor until a value exceeds it, then 1.15x headroom
 * rounded UP to a 500 ms step (so the axis moves in coarse steps, not every tick).
 */
export function liveYSuggestedMax(rawMaxMs) {
  if (!(rawMaxMs > LIVE_Y_FLOOR_MS)) return LIVE_Y_FLOOR_MS;
  return Math.ceil((rawMaxMs * 1.15) / 500) * 500;
}

/** Response-time threshold bands (ms upper bounds; the last is open-ended). */
export const RT_BANDS = [
  { max: 1000, label: '≤ 1 s' },
  { max: 2000, label: '1–2 s' },
  { max: 3000, label: '2–3 s' },
  { max: Infinity, label: '> 3 s' },
];

/** 0 (<= 1 s, green) .. 3 (> 3 s, red). Exactly 1000 ms stays green (reference: v > 1 s is orange). */
export function rtBand(ms) {
  return ms > 3000 ? 3 : ms > 2000 ? 2 : ms > 1000 ? 1 : 0;
}

/** Dot radius by series density: <= 24 pts r3, 25..150 r2.5, more: only non-green dots (see buildDatasets). */
const DOTS_FULL = 24;
const DOTS_MEDIUM = 150;

export function probeLabel(type) {
  return PROBE_STYLES[type]?.label || String(type || 'probe').toUpperCase();
}

export function probeDash(type) {
  return PROBE_STYLES[type]?.dash || [];
}

/** Stable agent -> colour index: position in the sorted union of agent ids. */
export function agentIndexMap(ids) {
  const sorted = Array.from(new Set(ids.filter(Boolean))).sort();
  const m = {};
  sorted.forEach((id, i) => {
    m[id] = i;
  });
  return m;
}

export function agentCssVar(idx) {
  return `var(--agent-${(idx % AGENT_COLORS) + 1})`;
}

function cssVar(style, name, fallback) {
  const v = style.getPropertyValue(name).trim();
  return v || fallback;
}

/** Reads the themed colours Chart.js needs (it draws on a canvas and cannot use var()). */
export function readPalette() {
  const root = document.documentElement;
  const style = getComputedStyle(root);
  const agents = [];
  for (let i = 1; i <= AGENT_COLORS; i++) agents.push(cssVar(style, `--agent-${i}`, '#22d3ee'));
  const rt = [];
  const rtFallback = ['#3fb950', '#f3d34f', '#ef8b3c', '#d6453d'];
  for (let i = 1; i <= 4; i++) rt.push(cssVar(style, `--rt-${i}`, rtFallback[i - 1]));
  const rtAlpha = parseFloat(cssVar(style, '--rt-zone-alpha', '0.1'));
  return {
    agents,
    rt,
    rtAlpha: Number.isFinite(rtAlpha) ? rtAlpha : 0.1,
    text: cssVar(style, '--text', '#f4f4f0'),
    muted: cssVar(style, '--text-muted', '#9c9ca6'),
    grid: cssVar(style, '--grid-line', 'rgba(148,163,184,0.18)'),
    border: cssVar(style, '--border-strong', '#858594'),
    danger: cssVar(style, '--danger', '#ff2a3c'),
    warn: cssVar(style, '--warn', '#f59e0b'),
    mono: cssVar(style, '--font-mono', 'ui-monospace, Consolas, monospace'),
  };
}

/**
 * success | non2xx | failed.
 * failed: no HTTP response at all (timeout, refused, DNS failure, ICMP loss...).
 * non2xx: a response whose status is outside 2xx (3xx is "ok" but still flagged).
 */
export function pointState(p) {
  if (p.status && (p.status < 200 || p.status >= 300)) return 'non2xx';
  if (p.ok === false) return 'failed';
  return 'success';
}

function statusText(p, st) {
  if (st === 'failed') return `failed${p.error ? ` (${p.error})` : ''}`;
  if (st === 'non2xx') return `non-2xx (${p.status})${p.ok === false ? ', counted as failed' : ''}`;
  return p.status ? `success (${p.status})` : 'success';
}

function thin(data, max) {
  if (data.length <= max) return data;
  const stride = Math.ceil(data.length / max);
  const out = [];
  for (let i = 0; i < data.length; i += stride) out.push(data[i]);
  return out;
}

/**
 * series: [{ key, agent, probe, target, points: [{ x, y, ok, status, error, note }] }]
 *   x = epoch ms, y = metric value (ignored when the probe failed), ok = false for a failed probe.
 * opts: { hiddenAgents:Set, hiddenProbes:Set, agentIdx:{id:index}, palette, valueUnit,
 *         thresholds:boolean (dot FILL = response-time band colour; border stays the agent colour) }
 * Returns { datasets, lineCount, pointCount }.
 */
export function buildDatasets(series, opts) {
  const { hiddenAgents, hiddenProbes, agentIdx, palette, thresholds } = opts;
  const failed = [];
  const non2xx = [];
  const lines = [];
  let pointCount = 0;

  series.forEach((s) => {
    if (hiddenAgents?.has(s.agent) || hiddenProbes?.has(s.probe)) return;
    const base = { agent: s.agent, probe: s.probe, target: s.target };
    const data = [];
    const pts = s.points.slice().sort((a, b) => a.x - b.x);
    pts.forEach((p) => {
      pointCount += 1;
      const st = pointState(p);
      const raw = { ...base, x: p.x, status: p.status, error: p.error, note: p.note, st, ok: p.ok !== false };
      if (st === 'failed' || (st === 'non2xx' && p.ok === false)) {
        // No latency is recorded for a failed probe: break the line and mark the baseline.
        if (data.length && data[data.length - 1].y !== null) data.push({ x: p.x, y: null, ...base });
        (st === 'failed' ? failed : non2xx).push({ ...raw, y: 0 });
        return;
      }
      raw.y = p.y;
      data.push(raw);
      if (st === 'non2xx') non2xx.push({ ...raw });
    });
    if (data.length === 0) return;
    lines.push({ s, data: thin(data, MAX_LINE_POINTS), idx: agentIdx[s.agent] ?? 0 });
  });

  // Draw order: agent colour group, then probe type (solid first), so legends and lines read alike.
  lines.sort(
    (a, b) =>
      a.idx - b.idx ||
      PROBE_ORDER.indexOf(a.s.probe) - PROBE_ORDER.indexOf(b.s.probe) ||
      String(a.s.target).localeCompare(String(b.s.target))
  );

  const datasets = lines.map(({ s, data, idx }) => {
    const color = palette.agents[idx % AGENT_COLORS];
    // Dot FILL = response-time band, BORDER = agent colour (the line itself stays agent-coloured).
    let fill = color;
    let radius = data.length <= DOTS_FULL ? 2 : 0; // non-threshold metrics: unchanged behaviour
    if (thresholds) {
      radius = data.length <= DOTS_FULL ? 3 : data.length <= DOTS_MEDIUM ? 2.5 : 0;
      const bands = data.map((d) => (d.y == null ? -1 : rtBand(d.y)));
      fill = bands.map((b) => (b < 0 ? 'transparent' : palette.rt[b]));
      // Dense series: show only the non-green (slow) dots so the chart stays readable.
      if (data.length > DOTS_MEDIUM) radius = bands.map((b) => (b > 0 ? 2.5 : 0));
    }
    return {
      type: 'line',
      label: `${s.agent} · ${probeLabel(s.probe)}`,
      data,
      parsing: false,
      normalized: true,
      borderColor: color,
      backgroundColor: color,
      borderWidth: 1.6,
      borderDash: probeDash(s.probe),
      pointRadius: radius,
      pointHoverRadius: 4,
      pointBackgroundColor: fill,
      pointHoverBackgroundColor: fill,
      pointBorderColor: color,
      pointBorderWidth: thresholds ? 1.25 : 1,
      pointHoverBorderWidth: 2,
      tension: 0,
      spanGaps: false,
      order: 2,
    };
  });

  datasets.push({
    type: 'line',
    label: 'non-2xx response',
    data: non2xx,
    parsing: false,
    normalized: true,
    showLine: false,
    pointStyle: 'rectRot',
    pointRadius: 5,
    pointHoverRadius: 7,
    pointBackgroundColor: palette.warn,
    pointBorderColor: palette.warn,
    borderColor: palette.warn,
    borderWidth: 2,
    order: 1,
  });
  datasets.push({
    type: 'line',
    label: 'failed probe',
    data: failed,
    parsing: false,
    normalized: true,
    showLine: false,
    pointStyle: 'crossRot',
    pointRadius: 6,
    pointHoverRadius: 8,
    pointBackgroundColor: palette.danger,
    pointBorderColor: palette.danger,
    borderColor: palette.danger,
    borderWidth: 2,
    order: 0,
  });
  return { datasets, lineCount: lines.length, pointCount };
}

/** Tooltip lines for one hovered raw point: time, agent . probe, value, status (+ footer). */
export function tooltipLines(raw, fmt) {
  const lines = [fmt.time(raw.x), `${raw.agent} · ${probeLabel(raw.probe)}`];
  if (raw.st === 'failed') lines.push('no response');
  else if (raw.st === 'non2xx' && raw.ok === false) lines.push('latency not recorded');
  else lines.push(fmt.value(raw.y));
  lines.push(`status: ${statusText(raw, raw.st)}`);
  if (raw.note) lines.push(raw.note);
  const footer = fmt.footer ? fmt.footer(raw.x) : null;
  if (footer) footer.forEach((l) => lines.push(l));
  return lines;
}

function crosshairPlugin(getPalette) {
  return {
    id: 'monCrosshair',
    afterDatasetsDraw(chart) {
      const active = chart.tooltip?.getActiveElements?.() || [];
      if (!active.length) return;
      const { ctx, chartArea: a } = chart;
      const x = active[0].element.x;
      if (x < a.left || x > a.right) return;
      ctx.save();
      ctx.strokeStyle = getPalette().muted;
      ctx.globalAlpha = 0.55;
      ctx.lineWidth = 1;
      ctx.setLineDash([3, 3]);
      ctx.beginPath();
      ctx.moveTo(x, a.top);
      ctx.lineTo(x, a.bottom);
      ctx.stroke();
      ctx.restore();
    },
  };
}

/**
 * Faint horizontal response-time zones behind the plot (ms bands: <=1 s, 1-2 s, 2-3 s, >3 s).
 * Drawn in beforeDraw from chartArea + the Y scale, so they stay aligned on every resize, rescale,
 * zoom and theme change; they sit under the grid, the series and the markers.
 */
function thresholdZonesPlugin(getModel) {
  return {
    id: 'monThresholdZones',
    beforeDraw(chart) {
      const m = getModel();
      const y = chart.scales?.y;
      const a = chart.chartArea;
      if (!m || !m.thresholds || !m.palette?.rt || !y || !a) return;
      const { ctx } = chart;
      let lo = 0;
      RT_BANDS.forEach((band, i) => {
        const hi = band.max;
        const vLo = Math.max(lo, y.min);
        const vHi = Math.min(hi, y.max);
        lo = hi;
        if (vHi <= vLo) return;
        const top = Math.max(a.top, Math.min(a.bottom, y.getPixelForValue(vHi)));
        const bottom = Math.max(a.top, Math.min(a.bottom, y.getPixelForValue(vLo)));
        if (bottom - top <= 0) return;
        ctx.save();
        ctx.globalAlpha = m.palette.rtAlpha;
        ctx.fillStyle = m.palette.rt[i];
        ctx.fillRect(a.left, top, a.right - a.left, bottom - top);
        ctx.restore();
      });
    },
  };
}

/**
 * Creates a chart on `canvas`. handlers: { onTip({lines,x,y}|null) }.
 * Returns { update(model), area(), destroy() }.
 * model: { datasets, xMin, xMax, xFormat(ms), yTitle, yFormat(v), ySuggestedMax, yMax, thresholds, palette, fmt }
 *   fmt: { time(ms), value(v), footer?(ms) }
 */
export function createMonitorChart(Chart, canvas, handlers) {
  let model = null;
  const getPalette = () => model.palette;

  const chart = new Chart(canvas.getContext('2d'), {
    type: 'line',
    data: { datasets: [] },
    plugins: [thresholdZonesPlugin(() => model), crosshairPlugin(getPalette)],
    options: {
      responsive: true,
      maintainAspectRatio: false,
      animation: false,
      normalized: true,
      layout: { padding: { top: 6, right: PLOT_INSET_R, bottom: 0, left: 0 } },
      interaction: { mode: 'nearest', axis: 'xy', intersect: false },
      scales: {
        x: {
          type: 'linear',
          ticks: { maxRotation: 0, autoSkipPadding: 24, maxTicksLimit: 7 },
          title: { display: true, text: 'Time' },
        },
        y: {
          beginAtZero: true,
          ticks: { maxTicksLimit: 6 },
          title: { display: true, text: '' },
          afterFit(scale) {
            scale.width = PLOT_INSET_L;
          },
        },
      },
      plugins: {
        legend: { display: false },
        tooltip: {
          enabled: false,
          external(ctx) {
            const t = ctx.tooltip;
            if (!t || t.opacity === 0 || !t.dataPoints?.length || !model) {
              handlers.onTip?.(null);
              return;
            }
            const raw = t.dataPoints[0].raw;
            if (!raw) {
              handlers.onTip?.(null);
              return;
            }
            const rect = canvas.getBoundingClientRect();
            handlers.onTip?.({
              lines: tooltipLines(raw, model.fmt),
              x: rect.left + t.caretX,
              y: rect.top + t.caretY,
            });
          },
        },
      },
      onLeave: () => handlers.onTip?.(null),
    },
  });

  return {
    update(next) {
      model = next;
      const p = next.palette;
      const o = chart.options;
      const tick = { color: p.muted, font: { family: p.mono, size: 11 } };
      const grid = { color: p.grid };
      const border = { color: p.border };
      const title = (text) => ({ display: true, text, color: p.muted, font: { family: p.mono, size: 11, weight: '600' } });
      o.scales.x.min = next.xMin;
      o.scales.x.max = next.xMax;
      o.scales.x.ticks = { ...o.scales.x.ticks, ...tick, callback: (v) => next.xFormat(v) };
      o.scales.x.grid = grid;
      o.scales.x.border = border;
      o.scales.x.title = title(next.xTitle || 'Time');
      o.scales.y.ticks = { ...o.scales.y.ticks, ...tick, callback: (v) => next.yFormat(v) };
      o.scales.y.grid = grid;
      o.scales.y.border = border;
      o.scales.y.title = title(next.yTitle);
      o.scales.y.suggestedMax = next.ySuggestedMax;
      if (next.yMax != null) o.scales.y.max = next.yMax;
      else delete o.scales.y.max;
      chart.data.datasets = next.datasets;
      chart.update('none');
    },
    /** Inner plot rectangle in canvas CSS pixels, or null before the first layout. */
    area() {
      const a = chart.chartArea;
      return a ? { left: a.left, right: a.right, top: a.top, bottom: a.bottom, width: a.right - a.left } : null;
    },
    hideTip() {
      chart.tooltip?.setActiveElements([], { x: 0, y: 0 });
      chart.setActiveElements([]);
      handlers.onTip?.(null);
      chart.draw();
    },
    destroy() {
      chart.destroy();
    },
  };
}

/** Bounds use every retained sample, independently of legend visibility or OK. */
export function retainedExtent(map, activeKey, cutoff) {
  let earliest = null;
  let latest = null;
  Object.values(map).forEach((s) => {
    if (activeKey && s.history_key !== activeKey) return;
    s.points.forEach((p) => {
      if (!Number.isFinite(p.t) || p.t < cutoff) return;
      earliest = earliest == null ? p.t : Math.min(earliest, p.t);
      latest = latest == null ? p.t : Math.max(latest, p.t);
    });
  });
  return { earliest, latest };
}

/** Clamping alone never reattaches: arrivals and retention expiry preserve intent. */
export function liveViewport({ now, earliest, windowSec, following, viewMax }) {
  const span = windowSec * 1000;
  const lower = earliest == null ? now : Math.min(now, earliest + span);
  const xMax = following ? now : Math.max(lower, Math.min(now, viewMax ?? now));
  return { xMin: xMax - span, xMax, lower, following };
}

/** Navigation alone can snap back to follow, within one plot CSS pixel. */
export function panLiveViewport(options, deltaMs, width) {
  const current = liveViewport(options);
  const next = liveViewport({ ...options, following: false, viewMax: current.xMax + deltaMs });
  const tolerance = options.windowSec * 1000 / Math.max(1, width);
  const following = next.xMax >= options.now - tolerance;
  return { following, viewMax: following ? null : next.xMax };
}

export function wheelPanPixels(event, pageWidth) {
  // deltaX (trackpad horizontal) wins; otherwise a plain or Shift vertical wheel pans too.
  const delta = event.deltaX || event.deltaY;
  const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? pageWidth : 1;
  return delta * unit;
}

/** A bounded, independent Pause copy, including command/interval metadata. */
export function freezeLiveView(map, snapshot, now) {
  const series = {};
  Object.entries(map).forEach(([key, s]) => {
    series[key] = { ...s, points: s.points.filter((p) => p.t >= now - 600000).map((p) => ({ ...p })) };
  });
  return { now, series, snapshot: structuredClone(snapshot) };
}

/**
 * Union two point arrays, dedup by timestamp t (incoming wins), sort ascending
 * by t, and drop points older than cutoffMs. Points are passed through
 * unchanged (T-0106: nothing is coerced).
 */
export function mergePoints(existing, incoming, cutoffMs) {
  const byT = new Map();
  (existing || []).forEach((p) => { if (p.t >= cutoffMs) byT.set(p.t, p); });
  (incoming || []).forEach((p) => { if (p.t >= cutoffMs) byT.set(p.t, p); });
  return Array.from(byT.values()).sort((a, b) => a.t - b.t);
}

/**
 * Merge a server snapshot (incomingSeries: { key: series }) into the existing
 * buffer map without replacing it. Existing points newer than the snapshot
 * (websocket-appended) survive. Returns a new map; inputs are not mutated.
 */
export function mergeLiveSeries(existingMap, incomingSeries, cutoffMs) {
  const next = {};
  const keys = new Set([...Object.keys(existingMap || {}), ...Object.keys(incomingSeries || {})]);
  keys.forEach((k) => {
    const old = (existingMap || {})[k];
    const inc = (incomingSeries || {})[k];
    const base = inc || old;
    const points = mergePoints(old && old.points, inc && inc.points, cutoffMs);
    if (!inc && points.length === 0) return;
    next[k] = { ...base, points };
    if (old && inc) next[k].history_key = inc.history_key || old.history_key;
  });
  return next;
}

// Push and backfill may describe the same point. Preserve distinct captures
// that happen to land in the same display millisecond.
export function mergeMonitorArrivals(existing, arrivals, cutoff, backfill = false) {
  const incoming = {};
  for (const point of arrivals) {
    const t = Date.parse(point.t);
    if (!Number.isFinite(t) || t < cutoff) continue;
    const key = `${point.agent}\u0000${point.target}`;
    const series = incoming[key] ??= { agent: point.agent, target: point.target, points: [] };
    if (point.history_key) series.history_key = point.history_key;
    series.type = point.type;
    series.points.push({ ...point, t, id: point.id ?? point.t });
  }
  const result = {};
  for (const key of new Set([...Object.keys(existing), ...Object.keys(incoming)])) {
    const old = existing[key];
    const added = incoming[key];
    const recent = old?.points.filter((p) => p.t >= cutoff) ?? [];
    if (!added) {
      if (recent.length) result[key] = recent.length === old.points.length ? old : { ...old, points: recent };
      continue;
    }
    const points = new Map(recent.map((p) => [p.id, p]));
    for (const p of added.points) {
      if (!points.has(p.id)) points.set(p.id, p);
    }
    const ordered = Array.from(points.values()).sort((a, b) => a.t - b.t);
    const historyKey = backfill ? old?.history_key ?? added.history_key : added.history_key ?? old?.history_key;
    result[key] = { ...(backfill && old ? old : added), history_key: historyKey, points: ordered };
  }
  // Keep the client bounded even when range repairs overlap many series.
  const size = Object.values(result).reduce((n, s) => n + s.points.length, 0);
  if (size > 64_000) {
    const ordered = Object.values(result).flatMap((s) => s.points).sort((a, b) => b.t - a.t);
    const keep = new Set(ordered.slice(0, 64_000));
    for (const [key, s] of Object.entries(result)) {
      const points = s.points.filter((p) => keep.has(p));
      if (points.length) result[key] = { ...s, points };
      else delete result[key];
    }
  }
  return result;
}

/**
 * Server-anchored "now": the snapshot's server clock advanced by the real
 * elapsed client time since it was received. ref = { serverNowMs, recvClientMs }.
 * Falls back to clientNowMs before any snapshot (empty ref). The viewer's
 * absolute clock therefore never decides what is in-window.
 */
export function serverNowFrom(ref, clientNowMs) {
  if (!ref || !ref.serverNowMs) return clientNowMs;
  return ref.serverNowMs + (clientNowMs - ref.recvClientMs);
}

/**
 * Fold a recent-tail (small window) snapshot into the previous snapshot.
 * Server metadata (agents/job/jobs/targets/now) is taken from the tail;
 * the window-dependent overlay metadata is merged so a short response never
 * shrinks the retained overlay context: intervals stay from the last full
 * snapshot, commands merge by session (tail wins on status fields, the
 * prior per-interval packets are kept; new sessions carry null per-interval
 * packets since the tail's interval indices do not match). Expired finished
 * commands are dropped. Nulls pass through unchanged (T-0106).
 */
export function mergeTailSnapshot(prev, tail, retainMs) {
  const base = prev || {};
  const keepIntervals = Array.isArray(base.intervals) && base.intervals.length > 0;
  const prior = new Map((base.commands || []).map((c) => [c.session, c]));
  const cutoff = tail.snapNowMs - retainMs;
  const merged = new Map();
  prior.forEach((c, k) => {
    if (c.endMs == null || c.endMs >= cutoff) merged.set(k, c);
  });
  (tail.commands || []).forEach((c) => {
    const old = prior.get(c.session);
    let ip = c.interval_packets;
    if (keepIntervals) ip = old ? old.interval_packets : null;
    merged.set(c.session, { ...c, interval_packets: ip });
  });
  return {
    ...tail,
    windowSec: base.windowSec || tail.windowSec,
    intervals: keepIntervals ? base.intervals : tail.intervals,
    commands: Array.from(merged.values()).sort((a, b) => a.startMs - b.startMs),
  };
}
