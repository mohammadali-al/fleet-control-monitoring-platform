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
  return {
    agents,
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
 * opts: { hiddenAgents:Set, hiddenProbes:Set, agentIdx:{id:index}, palette, valueUnit }
 * Returns { datasets, lineCount, pointCount }.
 */
export function buildDatasets(series, opts) {
  const { hiddenAgents, hiddenProbes, agentIdx, palette } = opts;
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
    const dots = data.length <= 24;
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
      pointRadius: dots ? 2 : 0,
      pointHoverRadius: 4,
      pointBackgroundColor: color,
      pointBorderColor: color,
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
 * Creates a chart on `canvas`. handlers: { onTip({lines,x,y}|null) }.
 * Returns { update(model), area(), destroy() }.
 * model: { datasets, xMin, xMax, xFormat(ms), yTitle, yFormat(v), ySuggestedMax, yMax, palette, fmt }
 *   fmt: { time(ms), value(v), footer?(ms) }
 */
export function createMonitorChart(Chart, canvas, handlers) {
  let model = null;
  const getPalette = () => model.palette;

  const chart = new Chart(canvas.getContext('2d'), {
    type: 'line',
    data: { datasets: [] },
    plugins: [crosshairPlugin(getPalette)],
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
    destroy() {
      chart.destroy();
    },
  };
}
