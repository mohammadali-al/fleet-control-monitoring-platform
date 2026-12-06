import test from 'node:test';
import assert from 'node:assert/strict';
import {
  retainedExtent, liveViewport, panLiveViewport, freezeLiveView, wheelPanPixels,
  buildDatasets, serverNowFrom, mergeTailSnapshot, liveYSuggestedMax, rtBand, createMonitorChart, PLOT_INSET_L, PLOT_INSET_R,
} from './monitorChart.js';

const now = 1_000_000;
const options = { now, earliest: now - 600000, windowSec: 60, following: true, viewMax: null };

test('follow stays on wall clock without new results for all three windows', () => {
  for (const windowSec of [60, 300, 600]) {
    const view = liveViewport({ ...options, now: now + 5000, windowSec });
    assert.equal(view.xMax, now + 5000);
    assert.equal(view.xMin, now + 5000 - windowSec * 1000);
  }
});

test('detach, arrivals, resize window and retention expiry preserve the right edge and intent', () => {
  const detached = panLiveViewport(options, -120000, 600);
  assert.deepEqual(detached, { following: false, viewMax: now - 120000 });
  const later = liveViewport({ ...options, ...detached, now: now + 5000, earliest: now - 595000 });
  assert.equal(later.xMax, now - 120000);
  for (const windowSec of [60, 300]) {
    assert.equal(liveViewport({ ...options, ...detached, windowSec }).xMax, now - 120000);
  }
  const expired = liveViewport({ ...options, ...detached, now: now + 600000, earliest: now });
  assert.equal(expired.xMax, now + 60000);
  assert.equal(expired.following, false);
  const full = liveViewport({ ...options, ...detached, windowSec: 600 });
  assert.equal(full.xMax, now);
  assert.equal(full.following, false); // a window change is not a Live action
});

test('only navigation reattaches at a one pixel tolerance', () => {
  const detached = { ...options, following: false, viewMax: now - 1000 };
  assert.deepEqual(panLiveViewport(detached, 950, 600), { following: true, viewMax: null });
  assert.equal(panLiveViewport(detached, 850, 600).following, false);
  assert.deepEqual(panLiveViewport(detached, 100000, 600), { following: true, viewMax: null });
  const oldest = panLiveViewport(options, -1e9, 600);
  assert.equal(oldest.viewMax, now - 540000);
});

test('empty and short history cannot pan backwards; failed/hidden series define retained extent', () => {
  const empty = { ...options, earliest: null };
  assert.deepEqual(panLiveViewport(empty, -1e9, 600), { following: true, viewMax: null });
  assert.equal(liveViewport({ ...options, earliest: now - 10000, following: false, viewMax: 0 }).xMax, now);
  const map = {
    failed: { history_key: 'job', points: [{ t: now - 600000, ok: false }] },
    hidden: { history_key: 'job', points: [{ t: now - 2000 }] },
    other: { history_key: 'other', points: [{ t: 1 }, { t: now + 2000 }] },
    expired: { history_key: 'job', points: [{ t: 0 }] },
  };
  assert.deepEqual(retainedExtent(map, 'job', now - 600000), { earliest: now - 600000, latest: now - 2000 });
  assert.deepEqual(retainedExtent({}, '', 0), { earliest: null, latest: null });
});

test('Pause freezes bounded sample arrays, commands and intervals while browsing; Resume releases the copy', () => {
  const map = { a: { history_key: 'job', points: [{ t: now - 600001 }, { t: now - 500000 }, { t: now - 1000 }] } };
  const snapshot = { jobs: [{ key: 'job' }], commands: [{ startMs: now - 10000, interval_packets: [3] }], intervals: [{ startMs: 1 }] };
  const frozen = freezeLiveView(map, snapshot, now);
  map.a.points.push({ t: now + 500 });
  map.a.points[2].ms = 999;
  snapshot.commands[0].interval_packets[0] = 42;
  snapshot.intervals[0].startMs = 2;
  assert.deepEqual(frozen.series.a.points, [{ t: now - 500000 }, { t: now - 1000 }]);
  assert.equal(frozen.snapshot.commands[0].interval_packets[0], 3);
  assert.equal(frozen.snapshot.intervals[0].startMs, 1);
  const earliest = retainedExtent(frozen.series, 'job', now - 600000).earliest;
  const pausedPan = panLiveViewport({ ...options, now: frozen.now, earliest }, -100000, 600);
  assert.equal(liveViewport({ ...options, ...pausedPan, windowSec: 300 }).xMax, now - 100000);
  // Resume a detached range against current retention, preserving intent.
  assert.equal(liveViewport({ ...options, ...pausedPan, now: now + 5000 }).xMax, now - 100000);
  assert.equal(liveViewport({ ...options, now: now + 5000, following: true }).xMax, now + 5000);
});

test('wheel units and vertical page scrolling', () => {
  const event = { deltaMode: 0, deltaX: 0, deltaY: 10, shiftKey: false };
  assert.equal(wheelPanPixels(event, 600), 10);
  assert.equal(wheelPanPixels({ ...event, deltaY: -10 }, 600), -10);
  assert.equal(wheelPanPixels({ ...event, deltaX: 3, deltaY: 99 }, 600), 3);
  assert.equal(wheelPanPixels({ ...event, deltaY: 2, deltaMode: 1 }, 600), 32);
  assert.equal(wheelPanPixels({ ...event, deltaY: 1, deltaMode: 2 }, 600), 600);
  assert.equal(wheelPanPixels({ ...event, shiftKey: true }, 600), 10);
  assert.equal(wheelPanPixels({ ...event, deltaX: -2, deltaMode: 1 }, 600), -32);
  assert.equal(wheelPanPixels({ ...event, deltaX: 1, deltaMode: 2 }, 600), 600);
});

const palette = { agents: Array(8).fill('agent'), rt: ['green','yellow','orange','red'], rtAlpha: 0.1, muted: 'muted', grid: 'grid', border: 'border', mono: 'mono' };
test('chronological rendering, failure/HTTP markers and T-0088 encoding survive pan', () => {
  const result = buildDatasets([{ agent: 'a', probe: 'tcp', target: 't', points: [
    { x: 3, y: 3001, ok: true }, { x: 1, y: 1000, ok: true },
    { x: 2, ok: false }, { x: 4, y: 2001, status: 503, ok: true },
  ] }], { hiddenAgents: new Set(), hiddenProbes: new Set(), agentIdx: { a: 0 }, palette, thresholds: true });
  assert.deepEqual(result.datasets[0].data.map((p) => p.x), [1,2,3,4]);
  assert.deepEqual(result.datasets[0].borderDash, [8,4]);
  assert.deepEqual(result.datasets[0].pointBackgroundColor, ['green','transparent','red','orange']);
  assert.equal(result.datasets[1].pointStyle, 'rectRot');
  assert.equal(result.datasets[2].pointStyle, 'crossRot');
  assert.equal(result.datasets[2].data[0].y, 0);
  assert.equal(rtBand(1000), 0);
  assert.equal(rtBand(2000), 1);
  assert.equal(rtBand(3000), 2);
  assert.equal(liveYSuggestedMax(20), 3500);
  assert.equal(liveYSuggestedMax(4000), 5000);
});

test('Chart uses visible bounds, plot insets and four threshold zones at each draw', () => {
  let chart;
  class FakeChart {
    constructor(_, config) {
      Object.assign(this, config);
      this.chartArea = { left: PLOT_INSET_L, right: 676, top: 6, bottom: 306 };
      this.scales = { y: { min: 0, max: 4000, getPixelForValue: (v) => 306 - v / 4000 * 300 } };
      chart = this;
    }
    update() {}
    destroy() { this.destroyed = true; }
  }
  const control = createMonitorChart(FakeChart, { getContext: () => ({}) }, {});
  control.update({ datasets: [], xMin: 10, xMax: 70, xFormat: String, yFormat: String, yTitle: 'ms', thresholds: true, palette, ySuggestedMax: 3500 });
  assert.equal(chart.options.scales.x.min, 10);
  assert.equal(chart.options.scales.x.max, 70);
  assert.equal(chart.options.scales.y.beginAtZero, true);
  assert.equal(chart.options.layout.padding.right, PLOT_INSET_R);
  const axis = {}; chart.options.scales.y.afterFit(axis); assert.equal(axis.width, PLOT_INSET_L);
  assert.equal(control.area().width, 600);
  const fills = [];
  chart.ctx = { save() {}, restore() {}, fillRect(...rect) { fills.push({ color: this.fillStyle, rect }); } };
  const zones = chart.plugins.find((p) => p.id === 'monThresholdZones');
  zones.beforeDraw(chart);
  assert.deepEqual(fills.map((f) => f.color), palette.rt);
  assert.ok(fills.every((f) => f.rect[0] === PLOT_INSET_L && f.rect[2] === 600));
  control.destroy(); assert.equal(chart.destroyed, true);
});

import { mergeLiveSeries, mergePoints } from './monitorChart.js';

const mk = (t, ms = 1) => ({ t, ms, ok: true, status: 0, error: '' });

test('mergeLiveSeries dedups by t, keeps ws tail, sorts, trims, preserves nulls', () => {
  const existing = { a: { agent: 'x', target: 'y', points: [mk(5000), mk(9000), mk(100)] } };
  const incoming = { a: { agent: 'x', target: 'y', points: [mk(7000), mk(5000, 42), mk(6000)] }, b: { points: [mk(8000)] } };
  const out = mergeLiveSeries(existing, incoming, 1000);
  assert.deepEqual(out.a.points.map((p) => p.t), [5000, 6000, 7000, 9000]);
  assert.equal(out.a.points[0].ms, 42);
  assert.equal(out.b.points.length, 1);
  assert.equal(existing.a.points.length, 3);
  const n = mergePoints([{ t: 2000, ms: null, ok: false }], [], 0);
  assert.equal(n[0].ms, null);
});

test('serverNowFrom anchors to the server clock and falls back before a snapshot', () => {
  assert.equal(serverNowFrom({ serverNowMs: 0, recvClientMs: 0 }, 5000), 5000);
  assert.equal(serverNowFrom(null, 5000), 5000);
  // viewer clock 10 minutes fast: only elapsed time matters, not the absolute value
  const ref = { serverNowMs: 1_000_000, recvClientMs: 1_600_000 };
  assert.equal(serverNowFrom(ref, 1_600_000), 1_000_000);
  assert.equal(serverNowFrom(ref, 1_607_500), 1_007_500);
});

test('mergeTailSnapshot keeps overlay context and refreshes command status', () => {
  const prev = {
    windowSec: 600, snapNowMs: 1000000, intervals: [{ startMs: 1, endMs: 2 }],
    commands: [
      { session: 'a', startMs: 100, endMs: null, packets: 1, interval_packets: [1, null] },
      { session: 'old', startMs: 1, endMs: 2, packets: 0, interval_packets: [0, 0] },
    ],
  };
  const tail = {
    windowSec: 70, snapNowMs: 1000000 + 700000, agents: ['x'], intervals: [{ startMs: 9, endMs: 10 }],
    commands: [
      { session: 'a', startMs: 100, endMs: 1500000, packets: 5, interval_packets: [9] },
      { session: 'b', startMs: 1600000, endMs: null, packets: null, interval_packets: [null] },
    ],
  };
  const out = mergeTailSnapshot(prev, tail, 600000);
  assert.equal(out.windowSec, 600);
  assert.deepEqual(out.intervals, prev.intervals);
  assert.deepEqual(out.agents, ['x']);
  assert.deepEqual(out.commands.map((c) => c.session), ['a', 'b']); // 'old' expired
  assert.equal(out.commands[0].endMs, 1500000);
  assert.deepEqual(out.commands[0].interval_packets, [1, null]);
  assert.equal(out.commands[1].interval_packets, null);
  assert.equal(out.commands[1].packets, null);
});
