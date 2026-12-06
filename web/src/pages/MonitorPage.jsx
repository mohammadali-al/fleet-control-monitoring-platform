import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { ChartLegend, MonitorChart, useChartPalette } from '../components/MonitorChart';
import { StatusAlert } from '../components/StatusAlert';
import { useMachines } from '../hooks/useMachines';
import { useMonitor } from '../hooks/useMonitor';
import {
  HISTORY_METRICS,
  OVERVIEW_SPANS,
  ZOOM_LEVELS,
  formatStepLabel,
  useMonitorHistory,
} from '../hooks/useMonitorHistory';
import {
  PLOT_INSET_L, PLOT_INSET_R, agentIndexMap, buildDatasets, liveYSuggestedMax,
  retainedExtent, liveViewport, panLiveViewport, freezeLiveView,
} from '../lib/monitorChart';
import { useTheme } from '../lib/theme';
import { usePageTitle } from '../lib/title';

const GRAFANA_DASHBOARDS = [
  { uid: 'fleet-overview', slug: 'fleet-monitor-overview', label: 'Fleet Monitor — Overview' },
  { uid: 'fleet-agents', slug: 'fleet-monitor-per-agent-breakdown', label: 'Fleet Monitor — Per-Agent Breakdown' },
];
const PROBE_TYPES = [
  { id: 'icmp', label: 'ICMP', hint: 'Echo to IP' },
  { id: 'tcp', label: 'TCP', hint: 'Connect to origin host:port' },
  { id: 'http', label: 'HTTP(S)', hint: 'Request each path' },
  { id: 'dns', label: 'DNS', hint: 'Resolve query name' },
];
const NUM_BINS = 40;
const NUM_COLS = 12;

function median(arr) {
  if (!arr.length) return null;
  const s = arr.slice().sort((x, y) => x - y);
  const m = Math.floor(s.length / 2);
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
}

function pct(arr, p) {
  if (!arr.length) return null;
  const s = arr.slice().sort((x, y) => x - y);
  return s[Math.min(s.length - 1, Math.floor(p * s.length))];
}

function fmtMs(v) {
  if (v == null) return '-';
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ms`;
}

function fmtHistMetric(metric, v) {
  if (v == null || Number.isNaN(v)) return '-';
  if (metric === 'latency_ms') return fmtMs(v);
  if (metric === 'ok' || metric === 'loss') return `${(v * 100).toFixed(1)} %`;
  if (metric === 'status') return String(Math.round(v));
  return v.toFixed(2);
}

function pad2(n) {
  return n < 10 ? `0${n}` : String(n);
}

function fmtClock(ms) {
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

function fmtClockMs(ms) {
  const d = new Date(ms);
  return `${fmtClock(ms)}.${String(d.getMilliseconds()).padStart(3, '0')}`;
}

function fmtYMs(v) {
  return `${Number.isInteger(v) ? v : v.toFixed(1)} ms`;
}

function fmtHistAxis(ms, spanMs) {
  const d = new Date(ms);
  const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  if (spanMs > 36 * 3600 * 1000) return md;
  if (spanMs > 3 * 3600 * 1000) return `${md} ${hm}`;
  if (spanMs > 20 * 60 * 1000) return hm;
  return `${hm}:${pad2(d.getSeconds())}`;
}

function fmtHistFull(ms) {
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(
    d.getMinutes()
  )}:${pad2(d.getSeconds())}`;
}

function fmtSpanDuration(ms) {
  const sec = Math.max(1, Math.round(ms / 1000));
  if (sec < 120) return `${sec} s`;
  const min = Math.round(sec / 60);
  if (min < 120) return `${min} min`;
  const hr = sec / 3600;
  if (hr < 48) return `${hr.toFixed(hr % 1 === 0 ? 0 : 1)} h`;
  const days = Math.round(hr / 24);
  return `${days} d`;
}

function buildSemanticSegments(fromMs, toMs, zoomLevel, metric, primarySeries, okSeries) {
  const spanMs = Math.max(1, toMs - fromMs);
  const bucketCount = zoomLevel === 'overview' ? 24 : zoomLevel === 'day' ? 16 : 12;
  const bucketMs = spanMs / bucketCount;

  const raw = Array.from({ length: bucketCount }, (_, i) => ({
    fromMs: fromMs + i * bucketMs,
    toMs: i === bucketCount - 1 ? toMs : fromMs + (i + 1) * bucketMs,
    vals: [],
    oks: [],
  }));

  const place = (tMs) => Math.min(bucketCount - 1, Math.max(0, Math.floor((tMs - fromMs) / bucketMs)));

  primarySeries.forEach((s) => {
    s.points.forEach((p) => {
      if (p.tMs >= fromMs && p.tMs <= toMs) {
        raw[place(p.tMs)].vals.push(p.value);
      }
    });
  });

  const okSrc = metric === 'ok' ? primarySeries : okSeries;
  okSrc.forEach((s) => {
    s.points.forEach((p) => {
      if (p.tMs >= fromMs && p.tMs <= toMs) {
        raw[place(p.tMs)].oks.push(p.value);
      }
    });
  });

  const classified = raw.map((b) => {
    const count = Math.max(b.vals.length, b.oks.length);
    const okPct = b.oks.length ? (b.oks.reduce((a, x) => a + x, 0) / b.oks.length) * 100 : null;
    const med = b.vals.length ? median(b.vals) : null;
    const p95 = b.vals.length ? pct(b.vals, 0.95) : null;
    let kind = 'ok';
    if (count === 0) kind = 'gap';
    else if (okPct != null && okPct < 80) kind = 'down';
    else if (okPct != null && okPct < 99) kind = 'warn';
    return { ...b, count, okPct, med, p95, kind };
  });

  // Semantic collapse: merge adjacent same-status intervals at coarse levels.
  const merged = [];
  classified.forEach((b) => {
    const prev = merged[merged.length - 1];
    const canMerge =
      prev &&
      prev.kind === b.kind &&
      (zoomLevel === 'overview' || (zoomLevel === 'day' && (b.kind === 'gap' || prev.spanBuckets < 3)));
    if (canMerge) {
      prev.toMs = b.toMs;
      prev.vals = prev.vals.concat(b.vals);
      prev.oks = prev.oks.concat(b.oks);
      prev.spanBuckets += 1;
    } else {
      merged.push({ ...b, spanBuckets: 1 });
    }
  });

  return merged.map((seg, idx) => {
    const count = Math.max(seg.vals.length, seg.oks.length);
    const okPct = seg.oks.length ? (seg.oks.reduce((a, x) => a + x, 0) / seg.oks.length) * 100 : null;
    const med = seg.vals.length ? median(seg.vals) : null;
    const p95 = seg.vals.length ? pct(seg.vals, 0.95) : null;
    const leftPct = ((seg.fromMs - fromMs) / spanMs) * 100;
    const widthPct = Math.max(1.2, ((seg.toMs - seg.fromMs) / spanMs) * 100);

    let label = 'No data';
    if (seg.kind !== 'gap') {
      const okShort = okPct != null ? `${okPct.toFixed(okPct === 100 ? 0 : 1)}% OK` : '';
      if (zoomLevel === 'overview') {
        const statusWord = seg.kind === 'ok' ? 'Healthy' : seg.kind === 'warn' ? 'Degraded' : 'Outage';
        if (widthPct >= 22 && med != null) {
          label = `${statusWord}${okShort ? ` · ${okShort}` : ''} · ${fmtHistMetric(metric, med)}`;
        } else if (widthPct >= 10) {
          label = okShort || fmtHistMetric(metric, med);
        } else {
          label = statusWord;
        }
      } else {
        const tStr = fmtHistAxis(seg.fromMs, spanMs);
        label = widthPct >= 10 && med != null ? `${tStr} · ${fmtHistMetric(metric, med)}` : tStr;
      }
    } else if (widthPct < 7) {
      label = '-';
    }

    const rangeText = `${fmtHistFull(seg.fromMs)} -> ${fmtHistFull(seg.toMs)}`;
    const tipLines = [
      rangeText,
      seg.kind === 'gap'
        ? 'No persisted samples in this interval'
        : `${count} sample(s)${okPct != null ? ` · ${okPct.toFixed(1)}% OK` : ''}`,
    ];
    if (med != null) {
      tipLines.push(`Median ${fmtHistMetric(metric, med)}${p95 != null ? ` · P95 ${fmtHistMetric(metric, p95)}` : ''}`);
    }
    tipLines.push('Click to zoom into this range');

    return {
      key: `${idx}-${Math.round(seg.fromMs)}`,
      fromMs: seg.fromMs,
      toMs: seg.toMs,
      kind: seg.kind,
      count,
      okPct,
      med,
      p95,
      leftPct,
      widthPct,
      label,
      rangeText,
      tipLines,
    };
  });
}

const OVL_CAP = 5; // machines listed before "+N more"

function ovlPackets(c) {
  // null stays unknown: never shown as 0 (T-0106)
  return c.packets == null ? 'packets n/a' : `${c.packets.toLocaleString()} packets`;
}

function ovlClip(text, n) {
  return text.length > n ? `${text.slice(0, n)}...` : text;
}

// Group `cmds` by shot (empty shot = its own group, never merged), compute one bar per group
// and assign overlapping bars to lanes (first lane free at the bar's start).
function buildOverlayMarkers(cmds, { from, to, now, winMs, snapIvs }) {
  const groups = [];
  const byShot = new Map();
  cmds.forEach((c) => {
    if (!c.shot) {
      groups.push({ key: `session:${c.session}`, members: [c] });
      return;
    }
    let g = byShot.get(c.shot);
    if (!g) {
      g = { key: `shot:${c.shot}`, members: [] };
      byShot.set(c.shot, g);
      groups.push(g);
    }
    g.members.push(c);
  });

  const markers = groups.map((g) => {
    const ms = g.members;
    const running = ms.filter((c) => !c.endMs);
    const done = ms.filter((c) => c.endMs);
    const start = Math.min(...ms.map((c) => c.startMs));
    const end = running.length ? now : Math.max(...ms.map((c) => c.endMs));
    const a = Math.max(start, from);
    const b = Math.min(end, to);
    const left = ((a - from) / winMs) * 100;
    const width = Math.min(Math.max(0.8, ((b - a) / winMs) * 100), 100 - left);
    const barPos = (t) => Math.min(100, Math.max(0, ((t - a) / Math.max(1, b - a)) * 100));
    const durOf = (c) => Math.max(0, Math.round(((c.endMs || now) - c.startMs) / 1000));
    const ticks = ms.length > 1 ? done.map((c) => barPos(c.endMs)) : [];
    const lastDone = done.length ? Math.max(...done.map((c) => c.endMs)) : null;
    const runFrom = running.length ? (lastDone == null ? 0 : barPos(lastDone)) : null;
    const head = [];
    const rows = [];
    if (ms.length === 1) {
      const c = ms[0];
      head.push(ovlClip(c.command, 60), `${c.machine} \u00b7 ${durOf(c)} s${c.endMs ? '' : ' (running)'}`, ovlPackets(c));
      if (c.packets != null && Array.isArray(c.interval_packets)) {
        const parts = [];
        let anyUnknown = false;
        c.interval_packets.forEach((cnt, idx) => {
          if (!snapIvs[idx] || snapIvs[idx].endMs < from || snapIvs[idx].startMs > to) return;
          if (cnt == null) {
            anyUnknown = true; // unknown bin: never shown as 0
            return;
          }
          if (cnt > 0) parts.push(`${fmtClock(snapIvs[idx].startMs)}..${fmtClock(snapIvs[idx].endMs)}: ${cnt}`);
        });
        let line;
        if (parts.length) {
          line = `Per interval: ${parts.slice(0, 6).join(', ')}${parts.length > 6 ? '...' : ''}`;
          if (anyUnknown) line += ' (some intervals unavailable)';
        } else {
          line = anyUnknown
            ? 'Per interval: unavailable in current window'
            : 'Per interval: 0 packets in current window';
        }
        head.push(line);
      }
    } else {
      const same = ms.every((c) => c.command === ms[0].command);
      head.push(same ? ovlClip(ms[0].command, 60) : `${ms.length} machines, ${new Set(ms.map((c) => c.command)).size} commands`);
      head.push(
        `${ms.length} machines \u00b7 ${fmtClock(start)} to ${running.length ? 'now' : fmtClock(end)} \u00b7 ${
          running.length ? `${running.length} running` : 'all finished'
        }`
      );
      // running first, then latest end first
      [...ms]
        .sort((x, y) => (!y.endMs - !x.endMs) || ((y.endMs || 0) - (x.endMs || 0)))
        .forEach((c) => {
          rows.push(
            `${c.machine}${same ? '' : ` \u00b7 ${ovlClip(c.command, 30)}`} \u00b7 ${
              c.endMs ? `ended ${fmtClock(c.endMs)}` : 'running'
            } \u00b7 ${durOf(c)} s \u00b7 ${c.endMs ? 'finished' : 'running'} \u00b7 ${ovlPackets(c)}`
          );
        });
    }
    return {
      key: g.key,
      a,
      b,
      leftPct: left.toFixed(2),
      widthPct: width.toFixed(2),
      ticks: ticks.map((t) => t.toFixed(2)),
      runFromPct: runFrom == null ? null : runFrom.toFixed(2),
      head,
      rows,
      lane: 0,
    };
  });

  const laneEnd = [];
  [...markers]
    .sort((x, y) => x.a - y.a)
    .forEach((m) => {
      let l = laneEnd.findIndex((e) => e <= m.a);
      if (l < 0) {
        l = laneEnd.length;
        laneEnd.push(0);
      }
      laneEnd[l] = m.b;
      m.lane = l;
    });
  return { markers, lanes: Math.max(1, laneEnd.length) };
}

function ovlTipLines(m) {
  return m.rows.length ? [...m.head, ...m.rows] : m.head;
}

// Command overlay with lanes and a hoverable tooltip glued to its bar. The shared HoverTip is untouched.
function CommandOverlay({ markers, lanes, insetL, insetR }) {
  const VIS_MAX = 2;
  const scrollRef = useRef(null);
  const tipRef = useRef(null);
  const btnRefs = useRef({});
  const hideTimer = useRef(0);
  const [activeKey, setActiveKey] = useState(null);
  const [expanded, setExpanded] = useState(false);
  const [pos, setPos] = useState({ left: 8, top: 8 });
  const [hiddenLanes, setHiddenLanes] = useState(0);
  const active = markers.find((m) => m.key === activeKey) || null;

  const closeTip = useCallback(() => {
    window.clearTimeout(hideTimer.current);
    setActiveKey(null);
    setExpanded(false);
  }, []);
  const cancelHide = useCallback(() => window.clearTimeout(hideTimer.current), []);
  const scheduleHide = useCallback(() => {
    window.clearTimeout(hideTimer.current);
    hideTimer.current = window.setTimeout(closeTip, 220);
  }, [closeTip]);
  useEffect(() => () => window.clearTimeout(hideTimer.current), []);

  // Glue: recompute from the bar's live rect. Closes when the bar is fully out of view.
  const place = useCallback(() => {
    const btn = activeKey && btnRefs.current[activeKey];
    const tip = tipRef.current;
    const sc = scrollRef.current;
    if (!btn || !tip || !sc) return;
    const r = btn.getBoundingClientRect();
    const sr = sc.getBoundingClientRect();
    if (r.bottom <= sr.top + 1 || r.top >= sr.bottom - 1 || r.bottom <= 0 || r.top >= window.innerHeight) {
      closeTip();
      return;
    }
    const top = Math.max(r.top, sr.top);
    const left = Math.max(8, Math.min(r.left + r.width / 2 - tip.offsetWidth / 2, window.innerWidth - tip.offsetWidth - 8));
    setPos({ left, top: Math.max(8, top - tip.offsetHeight - 10) });
  }, [activeKey, closeTip]);

  useLayoutEffect(() => {
    if (activeKey && !active) closeTip(); // the marker vanished (window moved on)
    else place();
  }, [activeKey, active, expanded, markers, place, closeTip]);

  useEffect(() => {
    if (!activeKey) return undefined;
    window.addEventListener('scroll', place, true); // capture: window AND the Commands section
    window.addEventListener('resize', place);
    return () => {
      window.removeEventListener('scroll', place, true);
      window.removeEventListener('resize', place);
    };
  }, [activeKey, place]);

  const updateMore = useCallback(() => {
    const sc = scrollRef.current;
    if (!sc) return;
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
    const shownBottom = (sc.scrollTop + sc.clientHeight - 0.4 * rem) / (1.2 * rem);
    setHiddenLanes(lanes > VIS_MAX ? Math.max(0, lanes - Math.floor(shownBottom + 0.05)) : 0);
  }, [lanes]);
  useLayoutEffect(() => { updateMore(); }, [updateMore]);

  const open = (m) => {
    cancelHide();
    if (activeKey !== m.key) {
      setActiveKey(m.key);
      setExpanded(false);
    }
  };
  const focusList = () => {
    window.requestAnimationFrame(() => {
      const l = tipRef.current && tipRef.current.querySelector('.tip__list');
      const target = l && l.tabIndex === 0 ? l : tipRef.current;
      if (target) target.focus({ preventScroll: true });
    });
  };
  const hasMore = !!active && active.rows.length > OVL_CAP;
  const isOpen = hasMore && expanded;
  const vis = Math.min(lanes, VIS_MAX);

  return (
    <div
      className={`ovl${lanes > VIS_MAX ? ' ovl--scroll' : ''}${hiddenLanes > 0 ? ' has-below' : ''}`}
      style={{ marginLeft: `${insetL}px`, marginRight: `${insetR}px`, '--vis': vis }}
      id="mon-ovl"
      role="group"
      aria-label="Command overlay: commands mapped onto this timeline"
    >
      <span className="ovl__label">Commands</span>
      <div className="ovl__scroll" ref={scrollRef} onScroll={updateMore}>
        <div className="ovl__lanes" style={{ '--lanes': lanes }}>
          {markers.map((m) => (
            <button
              key={m.key}
              type="button"
              ref={(el) => { if (el) btnRefs.current[m.key] = el; else delete btnRefs.current[m.key]; }}
              className="ovl__mark"
              style={{ left: `${m.leftPct}%`, width: `${m.widthPct}%`, '--lane': m.lane }}
              aria-label={ovlTipLines(m).join(', ')}
              aria-describedby={activeKey === m.key ? 'mon-ovl-tip' : undefined}
              onMouseEnter={() => open(m)}
              onFocus={() => open(m)}
              onMouseLeave={scheduleHide}
              onBlur={(e) => { if (!tipRef.current || !tipRef.current.contains(e.relatedTarget)) scheduleHide(); }}
              onKeyDown={(e) => {
                if (e.key === 'Escape') closeTip();
                if ((e.key === 'Enter' || e.key === 'ArrowDown') && m.rows.length) {
                  e.preventDefault();
                  open(m);
                  setExpanded(true);
                  focusList();
                }
              }}
            >
              {m.runFromPct != null ? <span className="ovl__run" style={{ left: `${m.runFromPct}%` }} /> : null}
              {m.ticks.map((t, i) => <span key={i} className="ovl__tick" style={{ left: `${t}%` }} />)}
            </button>
          ))}
        </div>
      </div>
      <span className="ovl__fade" aria-hidden="true" />
      <span className="ovl__more" aria-live="polite">
        {hiddenLanes > 0 ? `\u25be ${hiddenLanes} more lane${hiddenLanes > 1 ? 's' : ''}` : ''}
      </span>
      {active ? (
        <div
          ref={tipRef}
          id="mon-ovl-tip"
          className="tip tip--shot"
          role="tooltip"
          tabIndex={-1}
          style={{ left: `${pos.left}px`, top: `${pos.top}px` }}
          onMouseEnter={cancelHide}
          onMouseLeave={scheduleHide}
          onFocus={cancelHide}
          onBlur={(e) => {
            const b = btnRefs.current[activeKey];
            if (!tipRef.current.contains(e.relatedTarget) && e.relatedTarget !== b) scheduleHide();
          }}
          onKeyDown={(e) => {
            if (e.key === 'Escape') {
              const b = btnRefs.current[activeKey];
              closeTip();
              if (b) b.focus();
            }
          }}
        >
          <b>{active.head[0]}</b>
          {active.head.slice(1).map((l, i) => <span key={i}>{l}</span>)}
          {active.rows.length ? (
            <div
              className={`tip__list${isOpen ? ' is-open' : ''}`}
              role="list"
              tabIndex={isOpen ? 0 : -1}
              aria-label="Machines in this shot"
            >
              {(isOpen ? active.rows : active.rows.slice(0, OVL_CAP)).map((r, i) => (
                <span key={i} role="listitem">{r}</span>
              ))}
            </div>
          ) : null}
          {hasMore && !isOpen ? (
            <button
              type="button"
              className="tip__more"
              onMouseEnter={() => { setExpanded(true); }}
              onClick={() => { setExpanded(true); focusList(); }}
            >
              {`+${active.rows.length - OVL_CAP} more`}
            </button>
          ) : null}
          {isOpen ? <span className="tip__hint">Scroll for all machines. Esc closes.</span> : null}
        </div>
      ) : null}
    </div>
  );
}

function HoverTip({ tip }) {
  const ref = useRef(null);
  const [pos, setPos] = useState({ left: 8, top: 8 });

  useLayoutEffect(() => {
    const el = ref.current;
    if (!tip || !el) return;
    const left = Math.max(8, Math.min(tip.x - el.offsetWidth / 2, window.innerWidth - el.offsetWidth - 8));
    const top = Math.max(8, tip.y - el.offsetHeight - 10);
    setPos({ left, top });
  }, [tip]);

  if (!tip || !tip.lines || tip.lines.length === 0) return null;
  return (
    <div
      ref={ref}
      className="tip"
      role="tooltip"
      style={{ left: `${pos.left}px`, top: `${pos.top}px` }}
    >
      {tip.lines.map((line, i) =>
        i === 0 ? (
          <b key={i}>{line}</b>
        ) : (
          <span key={i}>
            {line}
            <br />
          </span>
        )
      )}
    </div>
  );
}

export function MonitorPage() {
  usePageTitle('Monitor data');

  const { theme } = useTheme();
  const palette = useChartPalette();
  const liveChartRef = useRef(null);
  const livePlotRef = useRef(null);
  const histChartRef = useRef(null);
  const { summary: machinesSummary, machines } = useMachines();
  const {
    win: fetchWin,
    setWin: setFetchWin,
    paused,
    togglePause,
    noBackend,
    seriesMapRef,
    liveSnapshot,
    liveError,
    renderTick,
    loadLive,
    config,
    configLoaded,
    configError,
    loadConfig,
    saveSettings,
    createJob,
    updateJob,
    deleteJob,
  } = useMonitor();

  const [win, setWin] = useState(60);
  const [viewport, setViewport] = useState({ following: true, viewMax: null });
  const [frozen, setFrozen] = useState(null);
  // useMonitor owns polling; its window always retains ten minutes. Repair the
  // initial 60s response if it races and arrives after the first 600s response.
  useEffect(() => { setFetchWin(600); }, [setFetchWin]);
  useEffect(() => {
    if (fetchWin === 600 && liveSnapshot.snapNowMs && liveSnapshot.windowSec < 600) loadLive(600);
  }, [fetchWin, liveSnapshot, loadLive]);

  const [activeTab, setActiveTab] = useState('live'); // 'live' | 'history' | 'grafana' | 'cfg'
  const tabRefs = useRef({});
  const [status, setStatus] = useState(null);
  const [grafanaDashUid, setGrafanaDashUid] = useState(GRAFANA_DASHBOARDS[0].uid);
  const [grafanaMounted, setGrafanaMounted] = useState(false);
  const [grafanaNonce, setGrafanaNonce] = useState(0);

  // History semantic-zoom state
  const history = useMonitorHistory({ enabled: activeTab === 'history' });
  const [brush, setBrush] = useState(null); // { anchorFrac, curFrac }
  const histPlotRef = useRef(null);
  const wheelAccRef = useRef({ timer: 0, factor: 1, centerFrac: 0.5 });

  // Chart filters (legend toggles). Shared by Live and History: an agent or probe type hidden
  // in one chart stays hidden in the other.
  const [hiddenAgents, setHiddenAgents] = useState(() => new Set());
  const [hiddenProbes, setHiddenProbes] = useState(() => new Set());
  const toggleAgent = useCallback((id) => {
    setHiddenAgents((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);
  const toggleProbe = useCallback((id) => {
    setHiddenProbes((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);
  // Only legacy files can hold several jobs; with one job the chart always shows that job.
  const [selectedKey, setSelectedKey] = useState('');
  const [tip, setTip] = useState(null);

  // Global defaults form state
  const [defForm, setDefForm] = useState({
    interval_ms: '',
    http: '',
    tcp: '',
    icmp: '',
    dns: '',
  });
  const [editingDefaults, setEditingDefaults] = useState(false);
  const [initialDefaults, setInitialDefaults] = useState(defForm);
  const [savingDefs, setSavingDefs] = useState(false);
  const defaultsDirty = editingDefaults && Object.keys(defForm).some((key) => defForm[key] !== initialDefaults[key]);

  // Create / edit job form state
  const [jobForm, setJobForm] = useState({
    url: '',
    ip: '',
    paths: '',
    interval_ms: '',
    dns_name: '',
    dns_server: '',
  });
  const [jobAgents, setJobAgents] = useState([]); // monitor agents that will run the job
  const [probeTypes, setProbeTypes] = useState(['icmp']);
  const [probeTypesCustom, setProbeTypesCustom] = useState(false);
  const [editingJobId, setEditingJobId] = useState(null);
  const [savingJob, setSavingJob] = useState(false);
  const jobFormRef = useRef(null);
  const urlInputRef = useRef(null);
  const pendingEditFocusRef = useRef(false);

  // History starts on the active job's target (older targets stay selectable in the Target filter).
  const histKeyAutoRef = useRef(false);
  const setHistoryKey = history.setHistoryKey;
  useEffect(() => {
    const k = liveSnapshot.job && liveSnapshot.job.key;
    if (k && !history.historyKey && !histKeyAutoRef.current) {
      histKeyAutoRef.current = true;
      setHistoryKey(k);
    }
  }, [liveSnapshot.job, history.historyKey, setHistoryKey]);

  // Sync defaults when config loads or editing ends; live refreshes must preserve edits.
  useEffect(() => {
    if (editingDefaults || !config || !config.settings) return;
    const st = config.settings;
    const to = st.timeout_ms || {};
    setDefForm({
      interval_ms: st.interval_ms ? String(st.interval_ms) : '',
      http: to.http ? String(to.http) : '',
      tcp: to.tcp ? String(to.tcp) : '',
      icmp: to.icmp ? String(to.icmp) : '',
      dns: to.dns ? String(to.dns) : '',
    });
  }, [config, editingDefaults]);

  // Escape closes hover tooltip
  useEffect(() => {
    if (!tip) return undefined;
    const onKeyDown = (e) => {
      if (e.key === 'Escape') setTip(null);
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [tip]);

  // Advance only on display ticks or explicit navigation, keeping tooltips stable.
  const nowRef = useRef({ key: '', now: Date.now() });
  const nowKey = `${renderTick}|${paused}|${win}`;
  if (!paused && nowRef.current.key !== nowKey) {
    nowRef.current = { key: nowKey, now: Date.now() };
  }
  const renderNow = frozen ? frozen.now : nowRef.current.now;
  const displaySnapshot = frozen ? frozen.snapshot : liveSnapshot;
  const displayMap = frozen ? frozen.series : seriesMapRef.current;
  const activeLiveKey = selectedKey ||
    (displaySnapshot.jobs.length <= 1 && displaySnapshot.job ? displaySnapshot.job.key : '');
  const extent = retainedExtent(displayMap, activeLiveKey, renderNow - 600000);
  const liveBounds = liveViewport({ now: renderNow, earliest: extent.earliest, windowSec: win, ...viewport });

  // Incoming metadata cannot change a paused job selection.
  useEffect(() => {
    if (selectedKey && !displaySnapshot.jobs.some((j) => j.key === selectedKey)) setSelectedKey('');
  }, [displaySnapshot.jobs, selectedKey]);

  // Job changes reset follow; arrivals/theme/legend changes preserve navigation.
  useEffect(() => { setViewport({ following: true, viewMax: null }); }, [activeLiveKey]);
  useEffect(() => {
    if (!viewport.following && viewport.viewMax !== liveBounds.xMax) {
      setViewport((previous) => previous.following ? previous : { ...previous, viewMax: liveBounds.xMax });
    }
  }, [viewport.following, viewport.viewMax, liveBounds.xMax]);

  const handlePause = () => {
    if (!paused) setFrozen(freezeLiveView(seriesMapRef.current, liveSnapshot, renderNow));
    else {
      setFrozen(null);
      nowRef.current = { key: '', now: Date.now() };
    }
    setTip(null);
    togglePause();
  };
  const returnLive = () => {
    setFrozen(null);
    nowRef.current = { key: '', now: Date.now() };
    setViewport({ following: true, viewMax: null });
    setTip(null);
    if (paused) togglePause();
  };
  const panLive = useCallback((deltaMs, width) => {
    setViewport((previous) => panLiveViewport({
      now: renderNow, earliest: extent.earliest, windowSec: win, ...previous,
    }, deltaMs, width));
    setTip(null);
  }, [renderNow, extent.earliest, win]);

  // Derived live chart, KPIs, overlay, hover columns, and data table
  const liveView = useMemo(() => {
    // renderTick is referenced so this memo recomputes on WS batches and 1s ticks.
    void renderTick;
    const now = renderNow;
    const to = liveBounds.xMax;
    const winMs = win * 1000;
    const from = liveBounds.xMin;
    const retainCutoff = now - 600000;

    const activeKey = activeLiveKey;
    const map = displayMap;
    const sel = []; // visible (not toggled off in the legend)
    const selAll = []; // everything in the window, for the legend
    Object.keys(map).forEach((k) => {
      const s = map[k];
      if (!frozen) s.points = s.points.filter((p) => p.t >= retainCutoff);
      if (activeKey && s.history_key !== activeKey) return;
      const pts = s.points.filter((p) => p.t >= from && p.t <= to);
      if (!pts.length) return;
      selAll.push({ s, pts });
      if (hiddenAgents.has(s.agent) || hiddenProbes.has(s.type)) return;
      sel.push({ s, pts });
    });

    const all = [];
    sel.forEach((x) => {
      for (let i = 0; i < x.pts.length; i++) all.push(x.pts[i]);
    });

    const oks = all.filter((p) => p.ok);
    const mss = oks.map((p) => p.ms);
    const lastT = all.reduce((acc, p) => Math.max(acc, p.t), 0);
    const typeSet = {};
    sel.forEach((x) => {
      if (x.s.type) typeSet[x.s.type] = true;
    });
    const typeKeys = Object.keys(typeSet);

    // One line per (agent, probe type): colour = agent, line style = probe type.
    const agentIdx = agentIndexMap([
      ...((displaySnapshot.job && displaySnapshot.job.agents) || []),
      ...selAll.map((x) => x.s.agent),
    ]);
    const chartSeries = selAll.map((x) => ({
      key: `${x.s.agent}\u0000${x.s.target}`,
      agent: x.s.agent,
      probe: x.s.type,
      target: x.s.target,
      points: x.pts.map((p) => ({ x: p.t, y: p.ms, ok: p.ok, status: p.status, error: p.error })),
    }));
    const built = buildDatasets(chartSeries, { hiddenAgents, hiddenProbes, agentIdx, palette, thresholds: true });
    const rawMaxMs = mss.reduce((m, v) => Math.max(m, v), 10);
    const legendAgents = Object.keys(agentIdx)
      .sort()
      .map((id) => ({ id, idx: agentIdx[id], hasData: selAll.some((x) => x.s.agent === id) }));
    const legendProbes = [];
    ((displaySnapshot.job && displaySnapshot.job.probe_types) || []).forEach((t) => {
      if (!legendProbes.includes(t)) legendProbes.push(t);
    });
    selAll.forEach((x) => {
      if (x.s.type && !legendProbes.includes(x.s.type)) legendProbes.push(x.s.type);
    });

    // Commands in live window
    const cmds = displaySnapshot.commands.filter((c) => (c.endMs || now) >= from && c.startMs <= to);
    const snapIvs = displaySnapshot.intervals || [];

    // Hover columns (12 intervals) with per-interval packet counts (GAP-22)
    const colMs = winMs / NUM_COLS;
    const cols = [];
    for (let i = 0; i < NUM_COLS; i++) {
      const a = from + i * colMs;
      const b = a + colMs;
      const inCol = cmds.filter((c) => c.startMs < b && (c.endMs || now) > a);
      const vals = all.filter((p) => p.ok && p.t >= a && p.t < b).map((p) => p.ms);

      // Map snapshot intervals whose midpoint falls in this column
      const matchedIdx = [];
      for (let j = 0; j < snapIvs.length; j++) {
        const mid = (snapIvs[j].startMs + snapIvs[j].endMs) / 2;
        if (mid >= a && (i === NUM_COLS - 1 ? mid <= b : mid < b)) {
          matchedIdx.push(j);
        }
      }

      // Interval packet counts come from binary metadata (T-0106): a bin the
      // whole-second index cannot answer is unknown, never a coerced zero, so an
      // interval that includes any unknown bin reads "unavailable".
      let colPackets = 0;
      let colPacketsKnown = true;
      if (matchedIdx.length > 0) {
        matchedIdx.forEach((j) => {
          const iv = snapIvs[j];
          colPackets += iv?.packets || 0;
          if (iv && iv.packetsKnown === false) colPacketsKnown = false;
        });
      }

      const cmdBreakdowns = [];
      let anyPulled = false;
      inCol.forEach((c) => {
        if (c.packets != null) {
          anyPulled = true;
          let cp = 0;
          let cpKnown = Array.isArray(c.interval_packets) && matchedIdx.length > 0;
          if (cpKnown) {
            matchedIdx.forEach((j) => {
              const v = c.interval_packets[j];
              if (v == null) cpKnown = false; // unknown bin: do not treat as 0
              else cp += v;
            });
          }
          cmdBreakdowns.push(`${c.command.slice(0, 24)} (${c.machine}): ${cpKnown ? cp.toLocaleString() : 'unavailable'}`);
        }
      });

      let pktLine;
      if (inCol.length > 0 && !anyPulled) {
        pktLine = 'Packets: evidence not pulled yet';
      } else if (!colPacketsKnown) {
        pktLine =
          anyPulled && inCol.length > 1
            ? `Packets in interval: unavailable (${cmdBreakdowns.join('; ').slice(0, 120)})`
            : 'Packets in interval: unavailable';
      } else if (anyPulled && inCol.length > 1) {
        pktLine = `Packets in interval: ${colPackets.toLocaleString()} (${cmdBreakdowns.join('; ').slice(0, 120)})`;
      } else {
        pktLine = `Packets in interval: ${colPackets.toLocaleString()}`;
      }

      const tipLines = [
        viewport.following
          ? `${Math.round((a - now) / 1000)} s to ${i === NUM_COLS - 1 ? 'now' : `${Math.round((b - now) / 1000)} s`}`
          : `${fmtHistFull(a)} to ${fmtHistFull(b)}`,
        inCol.length
          ? `Commands: ${inCol.map((c) => `${c.command.slice(0, 40)} (${c.machine})`).join(', ').slice(0, 160)}`
          : 'No commands in this interval',
        pktLine,
        vals.length ? `Median ${fmtMs(median(vals))}` : 'No results in this interval',
      ];
      cols.push({ key: i, a, b, footer: tipLines });
    }

    // Command overlay: one bar per shot (T-0116), lanes for overlapping shots.
    const { markers, lanes } = buildOverlayMarkers(cmds, { from, to, now, winMs, snapIvs });

    // Agent table rows
    const rowMap = {};
    displaySnapshot.agents.forEach((a) => {
      rowMap[a.id] = { id: a.id, state: a.state, last: null, types: {}, n: 0, ok: 0 };
    });
    sel.forEach((x) => {
      if (!rowMap[x.s.agent]) {
        rowMap[x.s.agent] = { id: x.s.agent, state: 'unknown', last: null, types: {}, n: 0, ok: 0 };
      }
      const r = rowMap[x.s.agent];
      x.pts.forEach((p) => {
        r.n += 1;
        if (p.ok) r.ok += 1;
        if (!r.last || p.t > r.last.t) r.last = p;
      });
      if (x.s.type) r.types[x.s.type] = true;
    });
    const agentRows = Object.keys(rowMap)
      .sort()
      .map((id) => rowMap[id]);

    return {
      now,
      allLen: all.length,
      hasSeries: selAll.length > 0,
      availText: all.length ? `${((oks.length * 100) / all.length).toFixed(1)} %` : '-',
      availNote: all.length ? `${all.length - oks.length} failed probe(s) of ${all.length}` : 'No results yet',
      medianText: fmtMs(median(mss)),
      p95Note: mss.length ? `95th percentile ${fmtMs(pct(mss, 0.95))}` : '\u00a0',
      lastText: lastT ? `${Math.max(0, (now - lastT) / 1000).toFixed(1)} s ago` : '-',
      typesText: String(typeKeys.length || '-'),
      typesNote: typeKeys.map((t) => t.toUpperCase()).join(', ') || '\u00a0',
      caption: `Response time per agent and probe type (max ${fmtMs(rawMaxMs)})`,
      sub: `${paused ? 'Paused' : viewport.following ? 'Live' : 'Detached'} window ${win >= 120 ? `${win / 60} min` : `${win} s`} · ${built.lineCount} line${
        built.lineCount === 1 ? '' : 's'
      }`,
      datasets: built.datasets,
      ySuggestedMax: liveYSuggestedMax(rawMaxMs),
      xMin: from,
      xMax: to,
      legendAgents,
      legendProbes,
      cols,
      markers,
      lanes,
      agentRows,
    };
  }, [renderTick, renderNow, win, activeLiveKey, displaySnapshot, displayMap, frozen, liveBounds.xMin, liveBounds.xMax, viewport.following, paused, hiddenAgents, hiddenProbes, palette]);

  const brushRef = useRef(null);
  brushRef.current = brush;
  const onChartTip = useCallback((t) => {
    if (t && brushRef.current) return;
    setTip(t);
  }, []);
  const liveFmt = useMemo(
    () => ({
      time: fmtClockMs,
      value: fmtMs,
      footer: (ms) => {
        const cols = liveView.cols;
        if (!cols.length) return null;
        const c = cols.find((x) => ms >= x.a && ms < x.b) || (ms >= cols[cols.length - 1].a ? cols[cols.length - 1] : null);
        return c ? c.footer : null;
      },
    }),
    [liveView.cols]
  );

  const showTipFromEvent = useCallback((lines, e) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const x = typeof e.clientX === 'number' && e.clientX > 0 ? e.clientX : rect.left + rect.width / 2;
    const y = rect.top;
    setTip({ lines, x, y });
  }, []);

  const hideTip = useCallback(() => setTip(null), []);

  const handleTabKeyDown = (e) => {
    const order = ['live', 'history', 'grafana', 'cfg'];
    const idx = order.indexOf(activeTab);
    let next = null;
    if (e.key === 'ArrowRight') next = order[(idx + 1) % order.length];
    else if (e.key === 'ArrowLeft') next = order[(idx + order.length - 1) % order.length];
    else if (e.key === 'Home') next = order[0];
    else if (e.key === 'End') next = order[order.length - 1];
    if (next) {
      e.preventDefault();
      setActiveTab(next);
      if (next === 'grafana') setGrafanaMounted(true);
      if (next === 'cfg') loadConfig();
      tabRefs.current[next]?.focus();
    }
  };

  const handleSaveDefaults = async (e) => {
    e.preventDefault();
    if (!editingDefaults || !defaultsDirty || savingDefs || noBackend) return;
    setSavingDefs(true);
    const to = {};
    ['http', 'tcp', 'icmp', 'dns'].forEach((t) => {
      const v = parseInt(defForm[t], 10);
      if (v) to[t] = v;
    });
    const r = await saveSettings({
      interval_ms: parseInt(defForm.interval_ms, 10) || 0,
      timeout_ms: to,
    });
    setSavingDefs(false);
    // saveSettings reloads config before returning; leaving edit mode seeds the saved values.
    if (r.ok) setEditingDefaults(false);
    setStatus(
      r.ok
        ? { kind: 'ok', msg: 'Defaults saved and pushed to the connected monitor agents.' }
        : { kind: 'danger', msg: r.data.error || 'Not saved.' }
    );
  };

  const handleUrlChange = (val) => {
    setJobForm((prev) => ({ ...prev, url: val }));
    if (!probeTypesCustom) {
      setProbeTypes(val.trim() ? ['icmp', 'tcp', 'http'] : ['icmp']);
    }
  };

  const toggleProbeType = (pt, checked) => {
    setProbeTypesCustom(true);
    setProbeTypes((prev) => {
      if (checked) {
        return prev.includes(pt) ? prev : [...prev, pt];
      }
      return prev.filter((x) => x !== pt);
    });
  };

  const resetJobForm = useCallback(() => {
    setEditingJobId(null);
    setJobForm({ url: '', ip: '', paths: '', interval_ms: '', dns_name: '', dns_server: '' });
    setJobAgents([]);
    setProbeTypes(['icmp']);
    setProbeTypesCustom(false);
  }, []);

  const handleSubmitJob = async (e) => {
    e.preventDefault();
    if (jobAgents.length === 0) {
      setStatus({ kind: 'danger', msg: 'Select at least one monitor agent.' });
      return;
    }
    if (probeTypes.length === 0) {
      setStatus({ kind: 'danger', msg: 'Select at least one probe type.' });
      return;
    }
    const rawInterval = jobForm.interval_ms.trim();
    if (rawInterval !== '' && !/^\d+$/.test(rawInterval)) {
      setStatus({ kind: 'danger', msg: 'Frequency override must be a whole number in ms (or blank for default).' });
      return;
    }
    const intervalMS = rawInterval === '' ? 0 : parseInt(rawInterval, 10);

    setSavingJob(true);
    const payload = {
      url: jobForm.url.trim(),
      ip: jobForm.ip.trim(),
      agents: jobAgents,
      probe_types: probeTypes,
      interval_ms: intervalMS,
    };
    if (probeTypes.includes('http')) {
      const parsedPaths = jobForm.paths
        .split(',')
        .map((p) => p.trim())
        .filter(Boolean);
      if (parsedPaths.length > 0) {
        payload.paths = parsedPaths;
      }
    }
    const isEdit = Boolean(editingJobId);
    // In edit mode the target identity (ip, origin, dns name/server) is immutable and is always sent
    // back unchanged, whichever probe types are selected; the server refuses any difference.
    if (isEdit || probeTypes.includes('dns')) {
      if (jobForm.dns_name.trim()) payload.dns_name = jobForm.dns_name.trim();
      if (jobForm.dns_server.trim()) payload.dns_server = jobForm.dns_server.trim();
    }

    const r = isEdit ? await updateJob(editingJobId, payload) : await createJob(payload);
    setSavingJob(false);
    if (!r.ok) {
      setStatus({
        kind: 'danger',
        msg: r.data.error || (isEdit ? 'The job was not updated.' : 'The job was not created.'),
      });
      return;
    }
    const job = r.data.job;
    setStatus({
      kind: 'ok',
      msg: isEdit
        ? `Monitor job ${job.id} updated on ${(job.agents || []).join(', ')} (${probeTypes
            .map((t) => t.toUpperCase())
            .join(', ')}); configuration pushed without stopping monitoring.`
        : `Monitor job ${job.id} created on ${(job.agents || []).join(', ')} (${probeTypes
            .map((t) => t.toUpperCase())
            .join(', ')}); each agent was sent its configuration.`,
    });
    resetJobForm();
  };

  const startEditJob = (j) => {
    const targetIntervals = (j.targets || []).map((t) => t.target?.interval_ms || 0);
    const nonZeroIvs = Array.from(new Set(targetIntervals.filter((v) => v > 0)));
    const uniformIv =
      targetIntervals.length > 0 &&
      nonZeroIvs.length === 1 &&
      targetIntervals.every((v) => v === nonZeroIvs[0])
        ? String(nonZeroIvs[0])
        : '';
    const rawTypes =
      j.probe_types && j.probe_types.length > 0
        ? j.probe_types
        : Array.from(new Set((j.targets || []).map((t) => t.target?.type).filter(Boolean)));
    const rawAgents =
      j.agents && j.agents.length > 0
        ? j.agents
        : Array.from(new Set((j.targets || []).map((t) => t.agent).filter(Boolean)));

    setJobForm({
      url: j.origin || '',
      ip: j.ip || '',
      paths: (j.paths || []).join(', '),
      interval_ms: uniformIv,
      dns_name: j.dns_name || '',
      dns_server: j.dns_server || '',
    });
    setProbeTypes(rawTypes.length > 0 ? rawTypes : ['icmp']);
    setProbeTypesCustom(true);
    setJobAgents(rawAgents);
    pendingEditFocusRef.current = true;
    setEditingJobId(j.id);
  };

  useEffect(() => {
    if (!editingJobId || !pendingEditFocusRef.current) return;
    pendingEditFocusRef.current = false;
    jobFormRef.current?.scrollIntoView?.({ behavior: 'smooth', block: 'nearest' });
    // The target inputs are disabled in edit mode; focus the first editable control instead.
    jobFormRef.current?.querySelector?.('input:not(:disabled)')?.focus?.();
  }, [editingJobId]);

  const handleDeleteJob = async (j) => {
    if (!window.confirm('Delete this monitor job? Its history is kept; the agents stop probing its targets.')) {
      return;
    }
    const r = await deleteJob(j.id);
    if (r.ok && editingJobId === j.id) {
      resetJobForm();
    }
    setStatus(
      r.ok
        ? { kind: 'ok', msg: 'Job deleted; the agents were sent their new configuration.' }
        : { kind: 'danger', msg: r.data.error || 'The job was not deleted.' }
    );
  };

  const monitorsTotal =
    machinesSummary.monitors > 0 ? machinesSummary.monitors : liveSnapshot.agents.length;
  const monitorsOnline =
    machinesSummary.monitors > 0
      ? machinesSummary.monitors_online
      : liveSnapshot.agents.filter((a) => a.state === 'online').length;
  const allMonOnline = monitorsTotal > 0 && monitorsOnline === monitorsTotal;
  const stalledAgents = (machines || []).filter(
    (m) => m.role === 'monitor' && !m.removed && m.monitor_health && m.monitor_health.stalled
  );

  const httpSelected = probeTypes.includes('http');
  const dnsSelected = probeTypes.includes('dns');
  const bounds = config?.bounds || { min_interval_ms: 300, max_interval_ms: 60000 };
  const configJobs = config?.jobs || [];
  const configAgents = config?.agents || [];
  const onlineAgents = configAgents.filter((a) => a.state === 'online');
  const activeJob = configJobs.find((j) => j.id === config?.active_job_id) || configJobs[0] || null;
  const offlineSelectedAgents = editingJobId
    ? jobAgents
        .filter((id) => !onlineAgents.some((a) => a.id === id))
        .map((id) => {
          const found = configAgents.find((a) => a.id === id);
          return { id, state: found ? found.state : 'offline' };
        })
    : [];

  // In create mode, drop selected agents that went offline or were removed while the form was open.
  // In edit mode, keep assigned offline agents visible with an [offline] badge so the operator can
  // uncheck them or bring them back online before clicking Apply.
  useEffect(() => {
    if (editingJobId) return;
    setJobAgents((prev) => {
      const next = prev.filter((id) => onlineAgents.some((a) => a.id === id));
      return next.length === prev.length ? prev : next;
    });
  }, [onlineAgents, editingJobId]);

  const toggleJobAgent = (id, checked) => {
    setJobAgents((prev) => (checked ? (prev.includes(id) ? prev : [...prev, id]) : prev.filter((x) => x !== id)));
  };

  // Wheel-zoom handler on the History plot (non-passive so scrolling zooms instead of scrolling page).
  useEffect(() => {
    const el = histPlotRef.current;
    if (!el || activeTab !== 'history') return undefined;
    const onWheel = (e) => {
      if (Math.abs(e.deltaY) < 1) return;
      e.preventDefault();
      hideTip();
      const centerFrac = histFrac(e.clientX) ?? 0.5;
      const stepFactor = e.deltaY < 0 ? 0.65 : 1.5;
      const acc = wheelAccRef.current;
      acc.factor = Math.max(0.15, Math.min(6, acc.factor * stepFactor));
      acc.centerFrac = centerFrac;
      if (acc.timer) window.clearTimeout(acc.timer);
      acc.timer = window.setTimeout(() => {
        const f = acc.factor;
        const c = acc.centerFrac;
        acc.factor = 1;
        acc.timer = 0;
        if (f < 0.98) {
          const span = history.range.toMs - history.range.fromMs;
          const nextSpan = Math.max(15000, span * f);
          const anchor = history.range.fromMs + span * c;
          const nextFrom = anchor - nextSpan * c;
          history.zoomToRange(nextFrom, nextFrom + nextSpan);
        } else if (f > 1.02) {
          const span = history.range.toMs - history.range.fromMs;
          const nextSpan = span * f;
          const anchor = history.range.fromMs + span * c;
          const nextFrom = anchor - nextSpan * c;
          history.zoomToRange(nextFrom, nextFrom + nextSpan, { pushHistory: false });
        }
      }, 130);
    };
    el.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      el.removeEventListener('wheel', onWheel);
      if (wheelAccRef.current.timer) {
        window.clearTimeout(wheelAccRef.current.timer);
        wheelAccRef.current.timer = 0;
        wheelAccRef.current.factor = 1;
      }
    };
  }, [activeTab, history.range.fromMs, history.range.toMs, history.zoomToRange, hideTip]);

  // Escape cancels active brush drag
  useEffect(() => {
    if (!brush) return undefined;
    const onKeyDown = (e) => {
      if (e.key === 'Escape') setBrush(null);
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [brush]);

  // Target choices merged from liveSnapshot.jobs + configJobs so History always lists targets
  const historyTargetOptions = useMemo(() => {
    const byKey = {};
    (liveSnapshot.jobs || []).forEach((j) => {
      if (j.key) byKey[j.key] = { key: j.key, label: j.label };
    });
    (configJobs || []).forEach((j) => {
      if (!j.history_key || byKey[j.history_key]) return;
      const lbl = j.origin || (j.dns_name ? `dns://${j.dns_name}` : j.ip);
      byKey[j.history_key] = { key: j.history_key, label: `${lbl} · ${j.ip}` };
    });
    return Object.values(byKey).sort((a, b) => a.label.localeCompare(b.label));
  }, [liveSnapshot.jobs, configJobs]);

  const historyView = useMemo(() => {
    const { fromMs, toMs } = history.range;
    const spanMs = Math.max(1, toMs - fromMs);
    const jobLabelByKey = {};
    historyTargetOptions.forEach((j) => {
      jobLabelByKey[j.key] = j.label;
    });
    const targetLabels = liveSnapshot.targets || {};

    const seriesKeyOf = (x) => `${x.agent}\u0000${x.target}\u0000${x.type}`;
    const lookup = (list) => {
      const m = {};
      list.forEach((x) => {
        const byT = new Map();
        x.points.forEach((p) => byT.set(p.tMs, p.value));
        m[seriesKeyOf(x)] = byT;
      });
      return m;
    };
    const isLatency = history.metric === 'latency_ms';
    const failLookup = isLatency ? lookup(history.failSeries) : {};
    const statusLookup = isLatency ? lookup(history.statusSeries) : {};
    const scale = history.metric === 'ok' || history.metric === 'loss' ? 100 : 1;
    const stepNote = history.stepSec > 0 ? `resolution: step ${formatStepLabel(history.stepSec)}` : 'raw samples';

    const allPts = [];
    const agentSet = {};
    const targetSet = {};
    const chartSeries = [];
    history.series.forEach((x) => {
      if (x.agent) agentSet[x.agent] = true;
      if (x.target) targetSet[x.target] = true;
      const failBy = failLookup[seriesKeyOf(x)];
      const statusBy = statusLookup[seriesKeyOf(x)];
      const pts = [];
      x.points.forEach((p) => {
        if (p.tMs < fromMs || p.tMs > toMs) return;
        allPts.push(p);
        const okv = failBy ? failBy.get(p.tMs) : undefined;
        const st = statusBy ? statusBy.get(p.tMs) : undefined;
        pts.push({
          x: p.tMs,
          y: p.value * scale,
          ok: okv === undefined ? true : okv >= 1,
          status: st ? Math.round(st) : 0,
          note: stepNote,
        });
      });
      if (pts.length) chartSeries.push({ key: seriesKeyOf(x), agent: x.agent, probe: x.type, target: x.target, points: pts });
    });

    const histAgentIdx = agentIndexMap([
      ...((liveSnapshot.job && liveSnapshot.job.agents) || []),
      ...history.series.map((x) => x.agent),
    ]);
    const histBuilt = buildDatasets(chartSeries, {
      hiddenAgents,
      hiddenProbes,
      agentIdx: histAgentIdx,
      palette,
      thresholds: history.metric === 'latency_ms',
    });
    const legendAgents = Object.keys(histAgentIdx)
      .sort()
      .map((id) => ({ id, idx: histAgentIdx[id], hasData: chartSeries.some((x) => x.agent === id) }));
    const legendProbes = [];
    chartSeries.forEach((x) => {
      if (x.probe && !legendProbes.includes(x.probe)) legendProbes.push(x.probe);
    });
    ((liveSnapshot.job && liveSnapshot.job.probe_types) || []).forEach((t) => {
      if (!legendProbes.includes(t)) legendProbes.push(t);
    });

    const okSrc = history.metric === 'ok' ? history.series : history.okSeries;
    const allOkPts = [];
    okSrc.forEach((x) => {
      x.points.forEach((p) => {
        if (p.tMs >= fromMs && p.tMs <= toMs) allOkPts.push(p.value);
      });
    });

    let rawMax = history.metric === 'ok' || history.metric === 'loss' ? 100 : 10;
    chartSeries.forEach((x) => {
      if (hiddenAgents.has(x.agent) || hiddenProbes.has(x.probe)) return;
      x.points.forEach((p) => {
        if (p.ok !== false) rawMax = Math.max(rawMax, p.y);
      });
    });

    const segments = buildSemanticSegments(
      fromMs,
      toMs,
      history.zoomLevel,
      history.metric,
      history.series,
      history.okSeries
    );

    const allVals = allPts.map((p) => p.value * scale);
    const availPct = allOkPts.length
      ? (allOkPts.reduce((a, x) => a + x, 0) / allOkPts.length) * 100
      : null;
    const failCount = allOkPts.filter((v) => v < 0.5).length;

    const seriesRows = history.series.map((s) => {
      const vals = s.points.filter((p) => p.tMs >= fromMs && p.tMs <= toMs).map((p) => p.value);
      return {
        key: `${s.agent}\u0000${s.target}\u0000${s.type}`,
        label: (s.history_key && jobLabelByKey[s.history_key]) || targetLabels[s.target] || s.target || '-',
        agent: s.agent || '-',
        type: s.type ? s.type.toUpperCase() : '-',
        n: vals.length,
        med: vals.length ? fmtHistMetric(history.metric, median(vals)) : '-',
        p95: vals.length ? fmtHistMetric(history.metric, pct(vals, 0.95)) : '-',
        max: vals.length ? fmtHistMetric(history.metric, Math.max(...vals)) : '-',
      };
    });

    const metricMeta = HISTORY_METRICS.find((m) => m.id === history.metric) || HISTORY_METRICS[0];
    const yUnit = history.metric === 'latency_ms' ? ' ms' : history.metric === 'ok' || history.metric === 'loss' ? ' %' : '';

    return {
      fromMs,
      toMs,
      spanMs,
      allLen: allPts.length,
      availText: availPct != null ? `${availPct.toFixed(1)} %` : '-',
      availNote: allOkPts.length
        ? `${failCount} failed sample(s) of ${allOkPts.length}`
        : 'No availability samples',
      primaryLabel: metricMeta.label,
      primaryMedian: allVals.length ? fmtHistMetric(history.metric, median(allVals)) : '-',
      primaryNote: allVals.length
        ? `95th pct ${fmtHistMetric(history.metric, pct(allVals, 0.95))} · max ${fmtHistMetric(
            history.metric,
            Math.max(...allVals)
          )}`
        : '\u00a0',
      seriesCountText: `${histBuilt.lineCount} line${histBuilt.lineCount === 1 ? '' : 's'}`,
      seriesCountNote: `${Object.keys(agentSet).length} agent(s) · ${Object.keys(targetSet).length} target(s)`,
      caption: `${metricMeta.label} per agent and probe type`,
      sub: `Window ${fmtSpanDuration(spanMs)} · step ${formatStepLabel(history.stepSec)} (max ${fmtHistMetric(
        history.metric,
        rawMax
      )})`,
      datasets: histBuilt.datasets,
      yTitle: metricMeta.label,
      yUnit,
      ySuggestedMax: history.metric === 'ok' || history.metric === 'loss' ? 100 : Math.max(10, rawMax * 1.15),
      yMax: history.metric === 'ok' || history.metric === 'loss' ? 102 : null,
      thresholds: history.metric === 'latency_ms',
      legendAgents,
      legendProbes,
      segments,
      seriesRows,
    };
  }, [history.range, history.series, history.okSeries, history.failSeries, history.statusSeries, history.metric, history.zoomLevel, history.stepSec, historyTargetOptions, liveSnapshot.targets, liveSnapshot.job, hiddenAgents, hiddenProbes, palette]);

  // Plot-area-relative fraction (0..1) of a pointer x on the history chart: the inner plot is
  // inset from the canvas by the Y-axis gutter.
  const histFrac = (clientX) => {
    const el = histPlotRef.current;
    if (!el) return null;
    const rect = el.getBoundingClientRect();
    const area = histChartRef.current?.area();
    const left = area ? area.left : PLOT_INSET_L;
    const width = area ? area.width : rect.width - PLOT_INSET_L - PLOT_INSET_R;
    if (width <= 0) return null;
    return Math.max(0, Math.min(1, (clientX - rect.left - left) / width));
  };

  const histXFormat = useCallback((v) => fmtHistAxis(v, historyView.spanMs), [historyView.spanMs]);
  const histYFormat = useCallback(
    (v) => `${Number.isInteger(v) ? v : v.toFixed(1)}${historyView.yUnit}`,
    [historyView.yUnit]
  );
  const histFmt = useMemo(
    () => ({
      time: fmtHistFull,
      value: (v) =>
        history.metric === 'ok' || history.metric === 'loss'
          ? fmtHistMetric(history.metric, v / 100)
          : fmtHistMetric(history.metric, v),
    }),
    [history.metric]
  );
  // Brush rectangle in px, inside the plot's inset (the Y-axis gutter).
  let brushStyle = {};
  if (brush) {
    const area = histChartRef.current?.area();
    const left = area ? area.left : PLOT_INSET_L;
    const width = area ? area.width : 0;
    const a = Math.min(brush.anchorFrac, brush.curFrac);
    const b = Math.max(brush.anchorFrac, brush.curFrac);
    brushStyle = { left: `${left + a * width}px`, width: `${(b - a) * width}px` };
  }

  const handleHistPointerDown = (e) => {
    if (e.button !== 0 || !histPlotRef.current) return;
    const frac = histFrac(e.clientX);
    if (frac === null) return;
    hideTip();
    setBrush({ anchorFrac: frac, curFrac: frac });
    e.currentTarget.setPointerCapture?.(e.pointerId);
  };

  const handleHistPointerMove = (e) => {
    if (!brush || !histPlotRef.current) return;
    const frac = histFrac(e.clientX);
    if (frac === null) return;
    setBrush((prev) => (prev ? { ...prev, curFrac: frac } : null));
  };

  const handleHistPointerUp = (e) => {
    if (!brush) return;
    const a = Math.min(brush.anchorFrac, brush.curFrac);
    const b = Math.max(brush.anchorFrac, brush.curFrac);
    setBrush(null);
    e.currentTarget.releasePointerCapture?.(e.pointerId);
    if (b - a >= 0.02) {
      const span = history.range.toMs - history.range.fromMs;
      history.zoomToRange(history.range.fromMs + a * span, history.range.fromMs + b * span);
    }
  };

  const grafanaDash = GRAFANA_DASHBOARDS.find((d) => d.uid === grafanaDashUid) || GRAFANA_DASHBOARDS[0];
  const gfTheme = theme === 'light' ? 'light' : 'dark';
  const grafanaBaseUrl = `/grafana/d/${grafanaDash.uid}/${grafanaDash.slug}?orgId=1&theme=${gfTheme}`;
  const grafanaEmbedUrl = `${grafanaBaseUrl}&kiosk`;

  return (
    <>
      <HoverTip tip={tip} />
      <div className="page-head">
        <div className="page-head__text">
          <h1>Monitor data</h1>
          <p>
            Availability and response time of the targets, probed continuously by the monitor agents. This is{' '}
            <strong>monitor data</strong>: it is stored and shown separately from worker evidence logs.
          </p>
        </div>
        <div className="page-head__actions">
          <span className={`chip ${allMonOnline ? 'chip--ok' : 'chip--warn'}`} id="mon-agents-chip">
            <svg className="icon icon--sm" aria-hidden="true">
              <use href={`#i-${allMonOnline ? 'check' : 'alert'}`} />
            </svg>
            {`${monitorsOnline} of ${monitorsTotal} monitor agents online`}
          </span>
        </div>
      </div>

      {noBackend && (
        <div className="alert alert--warn" role="status" style={{ marginBottom: 'var(--sp-4)' }}>
          <svg className="icon" aria-hidden="true">
            <use href="#i-alert" />
          </svg>
          <div>
            The panel is running without a backend, so live probe charts and job configuration are unavailable.
          </div>
        </div>
      )}

      {stalledAgents.length > 0 && (
        <div className="alert alert--danger" role="alert" id="mon-stalled" style={{ marginBottom: 'var(--sp-4)' }}>
          <svg className="icon" aria-hidden="true">
            <use href="#i-alert" />
          </svg>
          <div>
            <strong>Monitor stalled.</strong>{' '}
            {stalledAgents
              .map((m) => {
                const h = m.monitor_health;
                const n = h.pending > 0 ? ` (${h.pending} results waiting)` : '';
                return `${m.id}${n}`;
              })
              .join(', ')}{' '}
            stopped probing because the main server has not confirmed its data for more than 10 minutes, so no new
            samples are being taken and the charts will show a gap. Check that the main server and the monitor store
            are reachable; probing resumes by itself once the buffered data is delivered.
          </div>
        </div>
      )}

      <StatusAlert status={status} id="mon-status" style={{ marginBottom: 'var(--sp-4)' }} />

      <div className="card">
        <div className="tabs" role="tablist" aria-label="Monitor data views">
          <button
            ref={(el) => {
              tabRefs.current.live = el;
            }}
            className="tab"
            role="tab"
            id="mtab-live"
            aria-controls="mp-live"
            aria-selected={String(activeTab === 'live')}
            tabIndex={activeTab === 'live' ? 0 : -1}
            type="button"
            onClick={() => setActiveTab('live')}
            onKeyDown={handleTabKeyDown}
          >
            <svg className="icon icon--sm" aria-hidden="true">
              <use href="#i-activity" />
            </svg>
            Live
          </button>
          <button
            ref={(el) => {
              tabRefs.current.history = el;
            }}
            className="tab"
            role="tab"
            id="mtab-hist"
            aria-controls="mp-hist"
            aria-selected={String(activeTab === 'history')}
            tabIndex={activeTab === 'history' ? 0 : -1}
            type="button"
            onClick={() => setActiveTab('history')}
            onKeyDown={handleTabKeyDown}
          >
            <svg className="icon icon--sm" aria-hidden="true">
              <use href="#i-history" />
            </svg>
            History
          </button>
          <button
            ref={(el) => {
              tabRefs.current.grafana = el;
            }}
            className="tab"
            role="tab"
            id="mtab-grafana"
            aria-controls="mp-grafana"
            aria-selected={String(activeTab === 'grafana')}
            tabIndex={activeTab === 'grafana' ? 0 : -1}
            type="button"
            onClick={() => {
              setActiveTab('grafana');
              setGrafanaMounted(true);
            }}
            onKeyDown={handleTabKeyDown}
          >
            <svg className="icon icon--sm" aria-hidden="true">
              <use href="#i-grid" />
            </svg>
            Grafana
          </button>
          <button
            ref={(el) => {
              tabRefs.current.cfg = el;
            }}
            className="tab"
            role="tab"
            id="mtab-cfg"
            aria-controls="mp-cfg"
            aria-selected={String(activeTab === 'cfg')}
            tabIndex={activeTab === 'cfg' ? 0 : -1}
            type="button"
            onClick={() => {
              setActiveTab('cfg');
              loadConfig();
            }}
            onKeyDown={handleTabKeyDown}
          >
            <svg className="icon icon--sm" aria-hidden="true">
              <use href="#i-sliders" />
            </svg>
            Probe config
          </button>
        </div>

        {/* ================= LIVE ================= */}
        <div
          className="card__body tabpanel"
          role="tabpanel"
          id="mp-live"
          aria-labelledby="mtab-live"
          hidden={activeTab !== 'live'}
        >
          <div className="stack">
            <div className="row row--between">
              <div className="row">
                {displaySnapshot.jobs.length > 1 && (
                  <>
                    <label className="sr-only" htmlFor="m-target">
                      Target
                    </label>
                    <select
                      className="select"
                      id="m-target"
                      style={{ width: 'auto' }}
                      value={selectedKey}
                      onChange={(e) => setSelectedKey(e.target.value)}
                    >
                      <option value="">All targets</option>
                      {displaySnapshot.jobs.map((j) => (
                        <option key={j.key} value={j.key}>
                          {j.label}
                        </option>
                      ))}
                    </select>
                  </>
                )}
                <span className="muted" id="m-job">
                  {displaySnapshot.job
                    ? `Active job ${displaySnapshot.job.id}: ${displaySnapshot.job.label}`
                    : 'No active monitor job'}
                </span>
              </div>
              <div className="row">
                <label className="sr-only" htmlFor="m-win">
                  Live window
                </label>
                <select
                  className="select"
                  id="m-win"
                  style={{ width: 'auto' }}
                  value={String(win)}
                  onChange={(e) => {
                    const nextWin = parseInt(e.target.value, 10) || 60;
                    setWin(nextWin);
                  }}
                >
                  <option value="60">Last 60 s (default)</option>
                  <option value="300">Last 5 min</option>
                  <option value="600">Last 10 min</option>
                </select>
                <button className="btn" type="button" id="m-pause" onClick={handlePause}>
                  <svg className="icon" aria-hidden="true">
                    <use href={`#i-${paused ? 'play' : 'pause'}`} />
                  </svg>
                  <span>{paused ? 'Resume' : 'Pause'}</span>
                </button>
              </div>
            </div>

            <section className="grid" aria-label="Current values">
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Availability</div>
                <div className="stat__value" id="mon-avail">
                  {liveView.availText}
                </div>
                <div className="stat__note" id="mon-avail-note">
                  {liveView.availNote}
                </div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Response time, median</div>
                <div className="stat__value" id="mon-median">
                  {liveView.medianText}
                </div>
                <div className="stat__note" id="mon-p95">
                  {liveView.p95Note}
                </div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Last result</div>
                <div className="stat__value" id="mon-last">
                  {liveView.lastText}
                </div>
                <div className="stat__note">Monitors flush every 1 s</div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Probe types</div>
                <div className="stat__value" id="mon-types">
                  {liveView.typesText}
                </div>
                <div className="stat__note" id="mon-types-note">
                  {liveView.typesNote}
                </div>
              </div>
            </section>

            <figure className="chart-ph" aria-labelledby="chart-cap">
              <figcaption className="mchart-head">
                <div className="mchart-head__cap">
                  <b id="chart-cap">
                    <span id="mon-caption">{liveView.caption}</span>
                  </b>
                  <span className="muted" id="mon-sub">
                    {liveView.sub}
                  </span>
                </div>
                <ChartLegend
                  thresholds
                  agents={liveView.legendAgents}
                  probes={liveView.legendProbes}
                  hiddenAgents={hiddenAgents}
                  hiddenProbes={hiddenProbes}
                  onToggleAgent={toggleAgent}
                  onToggleProbe={toggleProbe}
                />
              </figcaption>
              <div className="mchart" id="mon-plot" ref={livePlotRef}>
                <div className="mchart-live-controls">
                  {(!viewport.following || paused) && (
                    <button className="btn mchart-live" type="button" id="m-live" onClick={returnLive}
                      aria-label={paused ? 'Resume and return to live' : 'Return to live'}>Live</button>
                  )}
                </div>
                <MonitorChart
                  ref={liveChartRef}
                  onPan={extent.earliest == null ? undefined : panLive}
                  datasets={liveView.datasets}
                  palette={palette}
                  xMin={liveView.xMin}
                  xMax={liveView.xMax}
                  xFormat={fmtClock}
                  xTitle="Time"
                  yTitle="Response time (ms)"
                  yFormat={fmtYMs}
                  ySuggestedMax={liveView.ySuggestedMax}
                  thresholds
                  fmt={liveFmt}
                  onTip={onChartTip}
                  label="Response time chart: one line per monitor agent and probe type"
                />
                {!viewport.following && extent.earliest != null && (() => {
                  const total = renderNow - extent.earliest;
                  if (total <= 0) return null;
                  const clamp = (v) => Math.max(0, Math.min(100, v));
                  const left = clamp(((liveBounds.xMin - extent.earliest) / total) * 100);
                  const width = Math.min(100 - left, clamp(((liveBounds.xMax - liveBounds.xMin) / total) * 100));
                  const area = liveChartRef.current?.area();
                  const host = livePlotRef.current;
                  const style = area && host
                    ? { left: `${area.left}px`, right: `${Math.max(0, host.clientWidth - area.right)}px`, top: `${area.top}px` }
                    : undefined;
                  return (
                    <div className="mchart-scroll" id="mon-scroll" aria-hidden="true" style={style}>
                      <div className="mchart-scroll__thumb" style={{ left: `${left}%`, width: `${width}%` }} />
                    </div>
                  );
                })()}
                <div className="chart-ph__label" id="mon-empty" hidden={!liveError && liveView.allLen > 0}>
                  <span>
                    {liveError ||
                      (liveView.hasSeries
                        ? 'Every line is hidden by the legend'
                        : 'Waiting for results from the monitor agents')}
                  </span>
                </div>
              </div>
              <CommandOverlay
                markers={liveView.markers}
                lanes={liveView.lanes}
                insetL={PLOT_INSET_L}
                insetR={PLOT_INSET_R}
              />
              <p className="field__hint" style={{ marginTop: 'var(--sp-2)' }}>
                Hover the chart for the agent, probe, value, time and status of a point; the tooltip also lists the
                commands that ran in that interval and their archived packet counts (evidence must be pulled to the
                main server first). Hover or focus a command marker below the chart for its detail. A red cross at the
                bottom is a failed probe; an amber diamond is an HTTP response that was not 2xx. Click an agent or probe
                in the legend to hide it.
              </p>
            </figure>

            <details className="card">
              <summary className="card__head" style={{ cursor: 'pointer' }}>
                <h2>Data table (accessible alternative to the chart)</h2>
                <svg className="icon" aria-hidden="true">
                  <use href="#i-chevron" />
                </svg>
              </summary>
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">Latest samples per monitor agent</caption>
                  <thead>
                    <tr>
                      <th scope="col">Monitor agent</th>
                      <th scope="col">State</th>
                      <th scope="col">Probe</th>
                      <th scope="col" className="num">
                        Last response
                      </th>
                      <th scope="col" className="num">
                        Success (window)
                      </th>
                      <th scope="col">Last result</th>
                    </tr>
                  </thead>
                  <tbody id="mon-table">
                    {liveView.agentRows.length === 0 ? (
                      <tr>
                        <td colSpan={6} className="faint">
                          No monitor agent is registered.
                        </td>
                      </tr>
                    ) : (
                      liveView.agentRows.map((r) => (
                        <tr key={r.id}>
                          <th scope="row">{r.id}</th>
                          <td>
                            <span className={`chip chip--${r.state === 'online' ? 'ok' : 'danger'}`}>
                              <svg className="icon icon--sm" aria-hidden="true">
                                <use href={`#i-${r.state === 'online' ? 'check' : 'x'}`} />
                              </svg>
                              {r.state}
                            </span>
                          </td>
                          <td>
                            {Object.keys(r.types)
                              .map((t) => t.toUpperCase())
                              .join(', ') || '-'}
                          </td>
                          <td className="num">
                            {r.last ? (r.last.ok ? fmtMs(r.last.ms) : 'failed') : '-'}
                          </td>
                          <td className="num">
                            {r.n ? `${((r.ok * 100) / r.n).toFixed(1)}%` : '-'}
                          </td>
                          <td>
                            {r.last
                              ? `${Math.max(0, (liveView.now - r.last.t) / 1000).toFixed(1)} s ago`
                              : 'no results'}
                          </td>
                        </tr>
                      ))
                    )}
                  </tbody>
                </table>
              </div>
            </details>
          </div>
        </div>

        {/* ================= HISTORY (semantic zoom) ================= */}
        <div
          className="card__body tabpanel"
          role="tabpanel"
          id="mp-hist"
          aria-labelledby="mtab-hist"
          hidden={activeTab !== 'history'}
        >
          <div className="stack">
            {history.noStore && (
              <div className="alert alert--warn" role="status">
                <svg className="icon" aria-hidden="true">
                  <use href="#i-alert" />
                </svg>
                <div>
                  The monitor history store (VictoriaMetrics) is not configured on this server, so historical series
                  are unavailable.
                </div>
              </div>
            )}

            {history.error && (
              <div className="alert alert--danger" role="alert">
                <svg className="icon" aria-hidden="true">
                  <use href="#i-alert" />
                </svg>
                <div>{history.error}</div>
              </div>
            )}

            <div className="row row--between">
              <div className="row">
                <label className="sr-only" htmlFor="h-target">
                  History target
                </label>
                <select
                  className="select"
                  id="h-target"
                  style={{ width: 'auto' }}
                  value={history.historyKey}
                  onChange={(e) => history.setHistoryKey(e.target.value)}
                >
                  <option value="">All targets</option>
                  {historyTargetOptions.map((j) => (
                    <option key={j.key} value={j.key}>
                      {j.label}
                    </option>
                  ))}
                </select>

                <label className="sr-only" htmlFor="h-metric">
                  Metric
                </label>
                <select
                  className="select"
                  id="h-metric"
                  style={{ width: 'auto' }}
                  value={history.metric}
                  onChange={(e) => history.setMetric(e.target.value)}
                >
                  {HISTORY_METRICS.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.label}
                    </option>
                  ))}
                </select>

                <label className="sr-only" htmlFor="h-type">
                  Probe type
                </label>
                <select
                  className="select"
                  id="h-type"
                  style={{ width: 'auto' }}
                  value={history.probeType}
                  onChange={(e) => history.setProbeType(e.target.value)}
                >
                  <option value="">All probes</option>
                  {PROBE_TYPES.map((pt) => (
                    <option key={pt.id} value={pt.id}>
                      {pt.label}
                    </option>
                  ))}
                </select>

                <label className="sr-only" htmlFor="h-span">
                  Timeline span
                </label>
                <select
                  className="select"
                  id="h-span"
                  style={{ width: 'auto' }}
                  value={history.overviewSpanId}
                  onChange={(e) => history.setOverviewSpan(e.target.value)}
                >
                  {OVERVIEW_SPANS.map((sp) => (
                    <option key={sp.id} value={sp.id}>
                      {sp.label}
                    </option>
                  ))}
                </select>
              </div>

              <div className="row">
                <div className="seg" role="radiogroup" aria-label="Zoom level">
                  {ZOOM_LEVELS.map((zl) => (
                    <label key={zl.id}>
                      <input
                        type="radio"
                        name="hist-zoom-level"
                        value={zl.id}
                        checked={history.zoomLevel === zl.id}
                        onChange={() => history.selectZoomPreset(zl.id)}
                      />
                      <span>{zl.label}</span>
                    </label>
                  ))}
                </div>
                {history.isZoomed && (
                  <>
                    <button
                      className="icon-btn icon-btn--sm icon-btn--bordered"
                      type="button"
                      aria-label="Pan earlier"
                      title="Pan earlier"
                      onClick={() => history.panBy(-0.5)}
                    >
                      <svg className="icon" aria-hidden="true" style={{ transform: 'rotate(180deg)' }}>
                        <use href="#i-arrow" />
                      </svg>
                    </button>
                    <button
                      className="icon-btn icon-btn--sm icon-btn--bordered"
                      type="button"
                      aria-label="Pan later"
                      title="Pan later"
                      onClick={() => history.panBy(0.5)}
                    >
                      <svg className="icon" aria-hidden="true">
                        <use href="#i-arrow" />
                      </svg>
                    </button>
                  </>
                )}
                <button
                  className="icon-btn icon-btn--sm icon-btn--bordered"
                  type="button"
                  id="h-zoom-out"
                  aria-label="Zoom out"
                  title="Zoom out"
                  disabled={!history.canZoomOut}
                  onClick={() => history.zoomOut()}
                >
                  <svg className="icon" aria-hidden="true">
                    <use href="#i-minus" />
                  </svg>
                </button>
                <button
                  className="icon-btn icon-btn--sm icon-btn--bordered"
                  type="button"
                  id="h-zoom-in"
                  aria-label="Zoom in"
                  title="Zoom in"
                  disabled={!history.canZoomIn}
                  onClick={() => history.zoomIn()}
                >
                  <svg className="icon" aria-hidden="true">
                    <use href="#i-plus" />
                  </svg>
                </button>
                {history.isZoomed && (
                  <button
                    className="btn"
                    type="button"
                    id="h-reset"
                    onClick={history.resetOverview}
                  >
                    Overview
                  </button>
                )}
                <button
                  className="icon-btn icon-btn--sm icon-btn--bordered"
                  type="button"
                  id="h-reload"
                  aria-label="Refresh history"
                  title="Refresh history"
                  onClick={history.reload}
                >
                  <svg className="icon" aria-hidden="true">
                    <use href="#i-refresh" />
                  </svg>
                </button>
              </div>
            </div>

            <div className="row row--between">
              <div className="row">
                <span className="muted" id="h-zoom-status" aria-live="polite">
                  {`Semantic zoom: ${(ZOOM_LEVELS.find((z) => z.id === history.zoomLevel) || ZOOM_LEVELS[0]).label} · step ${formatStepLabel(
                    history.stepSec
                  )}${history.loading ? ' · loading...' : ''}`}
                </span>
              </div>
            </div>

            <section className="grid" aria-label="History summary">
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Availability (range)</div>
                <div className="stat__value" id="hist-avail">
                  {historyView.availText}
                </div>
                <div className="stat__note">{historyView.availNote}</div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">{historyView.primaryLabel}</div>
                <div className="stat__value" id="hist-median">
                  {historyView.primaryMedian}
                </div>
                <div className="stat__note">{historyView.primaryNote}</div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Resolution</div>
                <div className="stat__value" id="hist-res">
                  {(ZOOM_LEVELS.find((z) => z.id === history.zoomLevel) || ZOOM_LEVELS[0]).label}
                </div>
                <div className="stat__note">{`Step ${formatStepLabel(history.stepSec)} · ${fmtSpanDuration(
                  historyView.spanMs
                )}`}</div>
              </div>
              <div className="card stat col-3 col-3--md-6">
                <div className="stat__label">Detail level</div>
                <div className="stat__value" id="hist-series-count">
                  {historyView.seriesCountText}
                </div>
                <div className="stat__note">{historyView.seriesCountNote}</div>
              </div>
            </section>

            <div className="zoom" id="hist-zoom-scope">
              <div className="row row--between" style={{ marginBottom: 'var(--sp-1)' }}>
                <b style={{ fontSize: 'var(--fs-xs)' }}>
                  {history.zoomLevel === 'overview'
                    ? 'Timeline overview (merged intervals)'
                    : `${(ZOOM_LEVELS.find((z) => z.id === history.zoomLevel) || ZOOM_LEVELS[0]).label} intervals`}
                </b>
                <span className="muted" style={{ fontSize: 'var(--fs-xs)' }}>
                  {`${fmtHistFull(historyView.fromMs)} -> ${fmtHistFull(historyView.toMs)}`}
                </span>
              </div>
              <div
                className="zoom__bar"
                role="group"
                aria-label={`Timeline intervals from ${fmtHistFull(historyView.fromMs)} to ${fmtHistFull(
                  historyView.toMs
                )}`}
              >
                {historyView.segments.map((seg) => {
                  let segStyle = { left: `${seg.leftPct.toFixed(2)}%`, width: `${seg.widthPct.toFixed(2)}%` };
                  let cls = 'zoom__seg';
                  if (seg.kind === 'gap') {
                    cls += ' zoom__seg--gap';
                  } else if (seg.kind === 'ok') {
                    segStyle = {
                      ...segStyle,
                      borderColor: 'var(--ok)',
                      background: 'var(--ok-soft)',
                      color: 'var(--ok)',
                    };
                  } else if (seg.kind === 'warn') {
                    segStyle = {
                      ...segStyle,
                      borderColor: 'var(--warn)',
                      background: 'var(--warn-soft)',
                      color: 'var(--warn)',
                    };
                  } else if (seg.kind === 'down') {
                    segStyle = {
                      ...segStyle,
                      borderColor: 'var(--danger)',
                      background: 'var(--danger-soft)',
                      color: 'var(--danger)',
                    };
                  }
                  return (
                    <button
                      key={seg.key}
                      type="button"
                      className={cls}
                      style={segStyle}
                      data-tip={seg.tipLines.join('|')}
                      aria-label={`${seg.rangeText}, ${seg.label}`}
                      onMouseEnter={(e) => showTipFromEvent(seg.tipLines, e)}
                      onMouseMove={(e) => showTipFromEvent(seg.tipLines, e)}
                      onMouseLeave={hideTip}
                      onFocus={(e) => showTipFromEvent(seg.tipLines, e)}
                      onBlur={hideTip}
                      onClick={() => {
                        hideTip();
                        const segSpan = seg.toMs - seg.fromMs;
                        if (segSpan >= 15000) {
                          history.zoomToRange(seg.fromMs, seg.toMs);
                        } else {
                          history.zoomIn((seg.fromMs + segSpan / 2 - historyView.fromMs) / historyView.spanMs);
                        }
                      }}
                    >
                      {seg.label}
                    </button>
                  );
                })}
              </div>
              <div className="zoom__axis" aria-hidden="true">
                {[0, 25, 50, 75, 100].map((p) => (
                  <span key={p} style={{ left: `${p}%` }}>
                    {fmtHistAxis(historyView.fromMs + (historyView.spanMs * p) / 100, historyView.spanMs)}
                  </span>
                ))}
              </div>
            </div>

            <figure className="chart-ph" aria-labelledby="hchart-cap">
              <figcaption className="mchart-head">
                <div className="mchart-head__cap">
                  <b id="hchart-cap">
                    <span id="hist-caption">{historyView.caption}</span>
                  </b>
                  <span className="muted" id="hist-sub">
                    {historyView.sub}
                  </span>
                </div>
                <ChartLegend
                  thresholds={historyView.thresholds}
                  agents={historyView.legendAgents}
                  probes={historyView.legendProbes}
                  hiddenAgents={hiddenAgents}
                  hiddenProbes={hiddenProbes}
                  onToggleAgent={toggleAgent}
                  onToggleProbe={toggleProbe}
                />
              </figcaption>
              <div
                ref={histPlotRef}
                className="mchart"
                id="hist-plot"
                style={{ cursor: 'crosshair', userSelect: 'none', touchAction: 'none' }}
                onPointerDown={handleHistPointerDown}
                onPointerMove={handleHistPointerMove}
                onPointerUp={handleHistPointerUp}
                onPointerCancel={() => setBrush(null)}
                onDoubleClick={(e) => {
                  const frac = histFrac(e.clientX);
                  history.zoomIn(frac ?? 0.5);
                }}
              >
                <MonitorChart
                  ref={histChartRef}
                  datasets={historyView.datasets}
                  palette={palette}
                  xMin={historyView.fromMs}
                  xMax={historyView.toMs}
                  xFormat={histXFormat}
                  xTitle="Time"
                  yTitle={historyView.yTitle}
                  yFormat={histYFormat}
                  ySuggestedMax={historyView.ySuggestedMax}
                  yMax={historyView.yMax}
                  thresholds={historyView.thresholds}
                  fmt={histFmt}
                  onTip={onChartTip}
                  label="Historical monitor chart: one line per monitor agent and probe type"
                />
                <div
                  className="chart-ph__label"
                  id="hist-empty"
                  hidden={history.noStore || Boolean(history.error) || (!history.loading && historyView.allLen > 0)}
                >
                  <span>
                    {history.loading
                      ? 'Querying VictoriaMetrics history...'
                      : 'No persisted monitor samples in this time range'}
                  </span>
                </div>
                {brush && (
                  <div
                    aria-hidden="true"
                    style={{
                      position: 'absolute',
                      top: 0,
                      bottom: 0,
                      ...brushStyle,
                      background: 'color-mix(in srgb, var(--accent) 18%, transparent)',
                      borderLeft: '1.5px solid var(--accent)',
                      borderRight: '1.5px solid var(--accent)',
                      pointerEvents: 'none',
                    }}
                  />
                )}
              </div>
              <p className="field__hint" style={{ marginTop: 'var(--sp-2)' }}>
                Drag across the chart, scroll the wheel, click a timeline segment, or use the zoom controls to drill
                from the whole-timeline overview into per-agent and per-interval detail. Each zoom re-queries
                VictoriaMetrics at a finer resolution step. A red cross is a failed probe and an amber diamond is a
                non-2xx HTTP response (at coarse steps, any failure or non-2xx inside the step is flagged); click an
                agent or probe in the legend to hide it.
              </p>
            </figure>

            <details className="card">
              <summary className="card__head" style={{ cursor: 'pointer' }}>
                <h2>
                  {history.zoomLevel === 'overview' || history.zoomLevel === 'day'
                    ? 'Timeline intervals (accessible alternative to the chart)'
                    : 'Series detail table (accessible alternative to the chart)'}
                </h2>
                <svg className="icon" aria-hidden="true">
                  <use href="#i-chevron" />
                </svg>
              </summary>
              <div className="table-wrap">
                {history.zoomLevel === 'overview' || history.zoomLevel === 'day' ? (
                  <table className="table">
                    <caption className="sr-only">Historical monitor intervals</caption>
                    <thead>
                      <tr>
                        <th scope="col">Interval</th>
                        <th scope="col">Status</th>
                        <th scope="col" className="num">
                          Samples
                        </th>
                        <th scope="col" className="num">
                          Availability
                        </th>
                        <th scope="col" className="num">
                          Median
                        </th>
                        <th scope="col" className="num">
                          95th pct
                        </th>
                        <th scope="col">
                          <span className="sr-only">Action</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {historyView.segments.map((seg) => (
                        <tr key={seg.key}>
                          <th scope="row" className="mono">
                            {seg.rangeText}
                          </th>
                          <td>
                            <span
                              className={`chip chip--${
                                seg.kind === 'ok'
                                  ? 'ok'
                                  : seg.kind === 'warn'
                                  ? 'warn'
                                  : seg.kind === 'down'
                                  ? 'danger'
                                  : 'outline'
                              }`}
                            >
                              {seg.kind === 'ok'
                                ? 'Healthy'
                                : seg.kind === 'warn'
                                ? 'Degraded'
                                : seg.kind === 'down'
                                ? 'Outage'
                                : 'No data'}
                            </span>
                          </td>
                          <td className="num">{seg.count}</td>
                          <td className="num">{seg.okPct != null ? `${seg.okPct.toFixed(1)}%` : '-'}</td>
                          <td className="num">{seg.med != null ? fmtHistMetric(history.metric, seg.med) : '-'}</td>
                          <td className="num">{seg.p95 != null ? fmtHistMetric(history.metric, seg.p95) : '-'}</td>
                          <td className="actions">
                            <button
                              type="button"
                              className="btn"
                              onClick={() => history.zoomToRange(seg.fromMs, seg.toMs)}
                            >
                              Zoom in
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                ) : (
                  <table className="table">
                    <caption className="sr-only">Historical series detail</caption>
                    <thead>
                      <tr>
                        <th scope="col">Target</th>
                        <th scope="col">Monitor agent</th>
                        <th scope="col">Probe</th>
                        <th scope="col" className="num">
                          Points
                        </th>
                        <th scope="col" className="num">
                          Median
                        </th>
                        <th scope="col" className="num">
                          95th pct
                        </th>
                        <th scope="col" className="num">
                          Max
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {historyView.seriesRows.length === 0 ? (
                        <tr>
                          <td colSpan={7} className="faint">
                            No series in this range.
                          </td>
                        </tr>
                      ) : (
                        historyView.seriesRows.map((r) => (
                          <tr key={r.key}>
                            <th scope="row" className="cell-primary">
                              {r.label}
                            </th>
                            <td className="mono">{r.agent}</td>
                            <td>{r.type}</td>
                            <td className="num">{r.n}</td>
                            <td className="num">{r.med}</td>
                            <td className="num">{r.p95}</td>
                            <td className="num">{r.max}</td>
                          </tr>
                        ))
                      )}
                    </tbody>
                  </table>
                )}
              </div>
            </details>
          </div>
        </div>

        {/* ================= GRAFANA ================= */}
        <div
          className="card__body tabpanel"
          role="tabpanel"
          id="mp-grafana"
          aria-labelledby="mtab-grafana"
          hidden={activeTab !== 'grafana'}
        >
          <div className="stack">
            <div className="row row--between">
              <div className="row">
                <label className="sr-only" htmlFor="gf-dash">
                  Grafana dashboard
                </label>
                <select
                  className="select"
                  id="gf-dash"
                  style={{ width: 'auto' }}
                  value={grafanaDash.uid}
                  onChange={(e) => setGrafanaDashUid(e.target.value)}
                >
                  {GRAFANA_DASHBOARDS.map((d) => (
                    <option key={d.uid} value={d.uid}>
                      {d.label}
                    </option>
                  ))}
                </select>
              </div>
              <div className="row">
                <button
                  className="btn"
                  type="button"
                  id="gf-reload"
                  onClick={() => setGrafanaNonce((n) => n + 1)}
                >
                  <svg className="icon" aria-hidden="true">
                    <use href="#i-refresh" />
                  </svg>
                  <span>Reload</span>
                </button>
                <a
                  className="btn"
                  href={grafanaBaseUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <svg className="icon" aria-hidden="true">
                    <use href="#i-arrow" />
                  </svg>
                  <span>Open in Grafana</span>
                </a>
              </div>
            </div>

            {grafanaMounted && (
              <iframe
                key={`${grafanaDash.uid}-${gfTheme}-${grafanaNonce}`}
                id="gf-frame"
                title={`Grafana: ${grafanaDash.label}`}
                src={grafanaEmbedUrl}
                style={{
                  width: '100%',
                  height: '70vh',
                  minHeight: '34rem',
                  border: '1.5px solid var(--border-strong)',
                  borderRadius: 'var(--radius)',
                  background: 'var(--surface-2)',
                }}
              />
            )}

            <p className="field__hint">
              Embedded under <code>/grafana</code> using the panel&apos;s Authelia SSO session, backed by the
              VictoriaMetrics time-series store.
            </p>
          </div>
        </div>

        {/* ================= PROBE CONFIG ================= */}
        <div
          className="card__body tabpanel"
          role="tabpanel"
          id="mp-cfg"
          aria-labelledby="mtab-cfg"
          hidden={activeTab !== 'cfg'}
        >
          <div className="stack">
            <section className="card" aria-labelledby="def-title">
              <div className="card__head">
                <div>
                  <h2 id="def-title">Global defaults</h2>
                  <p>Pushed to every monitor agent; a target can override frequency.</p>
                </div>
              </div>
              <form className="card__body stack" id="mon-defaults-form" onSubmit={handleSaveDefaults}>
                <div className="form-grid">
                  <div className="field">
                    <label htmlFor="d-freq">Probe frequency (ms)</label>
                    <input
                      className="input input--mono"
                      id="d-freq"
                      name="interval_ms"
                      inputMode="numeric"
                      required
                      readOnly={!editingDefaults || savingDefs}
                      value={defForm.interval_ms}
                      onChange={(e) => setDefForm((p) => ({ ...p, interval_ms: e.target.value }))}
                    />
                    <span className="field__hint" id="d-freq-h">
                      {`From ${bounds.min_interval_ms} ms to ${bounds.max_interval_ms / 1000} s.`}
                    </span>
                  </div>
                  <div className="field">
                    <label htmlFor="d-to-http">HTTP(S) timeout (ms)</label>
                    <input
                      className="input input--mono"
                      id="d-to-http"
                      name="http"
                      inputMode="numeric"
                      readOnly={!editingDefaults || savingDefs}
                      value={defForm.http}
                      onChange={(e) => setDefForm((p) => ({ ...p, http: e.target.value }))}
                    />
                  </div>
                  <div className="field">
                    <label htmlFor="d-to-tcp">TCP connect timeout (ms)</label>
                    <input
                      className="input input--mono"
                      id="d-to-tcp"
                      name="tcp"
                      inputMode="numeric"
                      readOnly={!editingDefaults || savingDefs}
                      value={defForm.tcp}
                      onChange={(e) => setDefForm((p) => ({ ...p, tcp: e.target.value }))}
                    />
                  </div>
                  <div className="field">
                    <label htmlFor="d-to-icmp">ICMP timeout (ms)</label>
                    <input
                      className="input input--mono"
                      id="d-to-icmp"
                      name="icmp"
                      inputMode="numeric"
                      readOnly={!editingDefaults || savingDefs}
                      value={defForm.icmp}
                      onChange={(e) => setDefForm((p) => ({ ...p, icmp: e.target.value }))}
                    />
                  </div>
                  <div className="field">
                    <label htmlFor="d-to-dns">DNS timeout (ms)</label>
                    <input
                      className="input input--mono"
                      id="d-to-dns"
                      name="dns"
                      inputMode="numeric"
                      readOnly={!editingDefaults || savingDefs}
                      value={defForm.dns}
                      onChange={(e) => setDefForm((p) => ({ ...p, dns: e.target.value }))}
                    />
                  </div>
                </div>
                <div className="row">
                  {!editingDefaults && (
                    <button
                      className="btn"
                      type="button"
                      disabled={noBackend || !config?.settings}
                      onClick={() => {
                        setInitialDefaults(defForm);
                        setEditingDefaults(true);
                      }}
                    >
                      Edit
                    </button>
                  )}
                  <button className="btn btn--primary" type="submit" disabled={!defaultsDirty || savingDefs || noBackend}>
                    Save defaults and push
                  </button>
                  {editingDefaults && (
                    <button className="btn" type="button" disabled={savingDefs} onClick={() => setEditingDefaults(false)}>
                      Cancel
                    </button>
                  )}
                  <span className="muted">The live window is chosen on the Live tab.</span>
                </div>
              </form>
            </section>

            <section className="card" aria-labelledby="jobs-title">
              <div className="card__head">
                <div>
                  <h2 id="jobs-title">Monitor jobs</h2>
                  <p>
                    Long-lived watchers, not tied to one test. Only one monitor job can be active at a time; several agents can run it.
                  </p>
                </div>
              </div>
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">Monitor jobs</caption>
                  <thead>
                    <tr>
                      <th scope="col">Origin</th>
                      <th scope="col">IP</th>
                      <th scope="col">Paths</th>
                      <th scope="col">Probes</th>
                      <th scope="col">Frequency</th>
                      <th scope="col">Monitor agents</th>
                      <th scope="col">
                        <span className="sr-only">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody id="mon-jobs">
                    {noBackend ? (
                      <tr>
                        <td colSpan={7} className="faint">
                          No backend is configured on this server.
                        </td>
                      </tr>
                    ) : !configLoaded ? (
                      <tr>
                        <td colSpan={7} className="faint">
                          Loading...
                        </td>
                      </tr>
                    ) : configError ? (
                      <tr>
                        <td colSpan={7} className="faint">
                          {configError}
                        </td>
                      </tr>
                    ) : configJobs.length === 0 ? (
                      <tr>
                        <td colSpan={7} className="faint">
                          No monitor job yet. Create one below.
                        </td>
                      </tr>
                    ) : (
                      configJobs.map((j) => {
                        const typeSet = {};
                        const ivSet = {};
                        const agentSet = {};
                        (j.targets || []).forEach((t) => {
                          typeSet[t.target.type] = true;
                          if (t.target.interval_ms) ivSet[t.target.interval_ms] = true;
                          agentSet[t.agent] = true;
                        });
                        (j.agents || []).forEach((id) => {
                          agentSet[id] = true;
                        });
                        const ivs = Object.keys(ivSet);
                        const originLabel =
                          j.origin || (j.dns_name ? `dns://${j.dns_name}` : '(IP only)');
                        return (
                          <tr key={j.id} className={editingJobId === j.id ? 'is-editing' : undefined}>
                            <th scope="row" className="cell-primary mono">
                              {originLabel}
                            </th>
                            <td className="mono">{j.ip}</td>
                            <td className={`mono${(j.paths || []).length ? '' : ' faint'}`}>
                              {(j.paths || []).join(', ') || 'none'}
                            </td>
                            <td>
                              {Object.keys(typeSet).map((t) => (
                                <span key={t}>
                                  <span className="chip chip--outline">{t.toUpperCase()}</span>{' '}
                                </span>
                              ))}
                            </td>
                            <td>
                              {ivs.length
                                ? `${ivs.join(', ')} ms (override)`
                                : `${config?.settings?.interval_ms || 1000} ms (default)`}
                            </td>
                            <td>{Object.keys(agentSet).sort().join(', ')}</td>
                            <td className="actions">
                              <button
                                type="button"
                                className="icon-btn icon-btn--sm"
                                aria-label={`Edit monitor job ${j.origin || j.dns_name || j.ip}`}
                                title="Edit job"
                                onClick={() => startEditJob(j)}
                              >
                                <svg className="icon" aria-hidden="true">
                                  <use href="#i-edit" />
                                </svg>
                              </button>
                              <button
                                type="button"
                                className="icon-btn icon-btn--sm"
                                aria-label={`Delete monitor job ${j.origin || j.dns_name || j.ip}`}
                                title="Delete job"
                                onClick={() => handleDeleteJob(j)}
                              >
                                <svg className="icon" aria-hidden="true">
                                  <use href="#i-trash" />
                                </svg>
                              </button>
                            </td>
                          </tr>
                        );
                      })
                    )}
                  </tbody>
                </table>
              </div>
              <div className="card__foot" id="mon-agent-load">
                {configAgents.length > 0 ? (
                  `Only one monitor job can be active; its agents all probe the same target. Agents now: ${configAgents
                    .map(
                      (a) =>
                        `${a.id}${a.busy ? ` (in ${a.job_id || 'the active job'}, ${a.targets} targets)` : ' (idle)'}${a.state === 'online' ? '' : ` [${a.state}]`}`
                    )
                    .join(', ')}.`
                ) : (
                  <>
                    No monitor agent is registered: onboard one on the <Link to="/machines">Machines</Link> page before
                    creating a job.
                  </>
                )}
              </div>
            </section>

            {/* Create / Edit job: origin FIRST and most prominent, ip required, probe-type selector incl. DNS (GAP-19) */}
            <section className="card" aria-labelledby="new-title">
              <div className="card__head">
                <div>
                  <h2 id="new-title">
                    {editingJobId ? (
                      <>
                        Edit monitor job <span className="chip chip--accent chip--mono">{editingJobId}</span>
                      </>
                    ) : (
                      'Create monitor job'
                    )}
                  </h2>
                  <p>
                    {editingJobId
                      ? 'Update paths, probe types, agents, or frequency in place without stopping monitoring. The target cannot be changed: delete the job and create a new one to monitor a different target.'
                      : 'One target, run by one or more monitor agents. Enter the URL first: the origin and path are derived from it.'}
                  </p>
                </div>
              </div>
              {activeJob && !editingJobId ? (
                <div className="card__body stack" id="mon-job-active">
                  <p role="status">
                    A monitor job is already active:{' '}
                    <b className="mono">{activeJob.origin || (activeJob.dns_name ? `dns://${activeJob.dns_name}` : activeJob.ip)}</b>{' '}
                    ({activeJob.id}, run by {(activeJob.agents || []).join(', ') || 'no agent'}). Only one monitor job can
                    be active at a time: delete it in the table above to create another.
                  </p>
                </div>
              ) : (
              <form
                ref={jobFormRef}
                className="card__body stack"
                id="mon-job-form"
                onSubmit={handleSubmitJob}
                onKeyDown={(e) => {
                  if (e.key === 'Escape' && editingJobId) {
                    e.preventDefault();
                    resetJobForm();
                  }
                }}
              >
                <div className="field field--prominent">
                  <label htmlFor="j-url">Origin / URL</label>
                  <input
                    ref={urlInputRef}
                    className="input input--mono"
                    id="j-url"
                    name="url"
                    type="url"
                    placeholder="https://shop.example.test/checkout"
                    aria-describedby="j-url-h"
                    value={jobForm.url}
                    disabled={Boolean(editingJobId)}
                    onChange={(e) => handleUrlChange(e.target.value)}
                  />
                  <span className="field__hint" id="j-url-h">
                    Optional for ICMP or DNS-only jobs, required for TCP and HTTP. Derived: origin{' '}
                    <code>https://shop.example.test</code>, path <code>/checkout</code>. Two subdomains or two ports
                    are different origins.
                  </span>
                </div>
                <div className="form-grid">
                  <div className="field">
                    <label htmlFor="j-ip">
                      IP address <span className="faint">(required)</span>
                    </label>
                    <input
                      className="input input--mono"
                      id="j-ip"
                      name="ip"
                      inputMode="decimal"
                      placeholder="198.51.100.10"
                      required
                      aria-describedby="j-ip-h"
                      value={jobForm.ip}
                      disabled={Boolean(editingJobId)}
                      onChange={(e) => setJobForm((p) => ({ ...p, ip: e.target.value }))}
                    />
                    <span className="field__hint" id="j-ip-h">
                      The address the target answers on.
                    </span>
                  </div>
                  <fieldset className="field" aria-describedby="j-agent-h">
                    <legend>
                      Monitor agents <span className="faint">(required, one or more)</span>
                    </legend>
                    <div className="row" role="group" aria-label="Monitor agents" style={{ gap: 'var(--sp-4)' }}>
                      {onlineAgents.map((a) => (
                        <label key={a.id} className="check">
                          <input
                            type="checkbox"
                            name="agents"
                            value={a.id}
                            disabled={noBackend}
                            checked={jobAgents.includes(a.id)}
                            onChange={(e) => toggleJobAgent(a.id, e.target.checked)}
                          />
                          <span className="mono">{a.id}</span>
                        </label>
                      ))}
                      {offlineSelectedAgents.map((a) => (
                        <label key={a.id} className="check">
                          <input
                            type="checkbox"
                            name="agents"
                            value={a.id}
                            disabled={noBackend}
                            checked={jobAgents.includes(a.id)}
                            onChange={(e) => toggleJobAgent(a.id, e.target.checked)}
                          />
                          <span className="mono">{a.id}</span>{' '}
                          <span className="chip chip--warn">
                            {a.state && a.state !== 'online' ? `[${a.state}]` : '[offline]'}
                          </span>
                        </label>
                      ))}
                      {onlineAgents.length > 1 && (
                        <button
                          type="button"
                          className="btn btn--sm"
                          onClick={() => setJobAgents(onlineAgents.map((a) => a.id))}
                        >
                          Select all online
                        </button>
                      )}
                    </div>
                    <span className="field__hint" id="j-agent-h">
                      {configAgents.length === 0 ? (
                        <>
                          No monitor agent is registered. Add one on <Link to="/machines">Machines</Link>.
                        </>
                      ) : onlineAgents.length === 0 && offlineSelectedAgents.length === 0 ? (
                        'No monitor agent is online.'
                      ) : (
                        'Every selected agent probes the same target with the same probe types.'
                      )}
                    </span>
                  </fieldset>
                  <div className="field">
                    <label htmlFor="j-freq">Frequency override (ms)</label>
                    <input
                      className="input input--mono"
                      id="j-freq"
                      name="interval_ms"
                      inputMode="numeric"
                      placeholder="default"
                      value={jobForm.interval_ms}
                      onChange={(e) => setJobForm((p) => ({ ...p, interval_ms: e.target.value }))}
                    />
                  </div>
                </div>

                {httpSelected && (
                  <div className="field">
                    <label htmlFor="j-paths">HTTP paths</label>
                    <input
                      className="input input--mono"
                      id="j-paths"
                      name="paths"
                      placeholder="/, /health"
                      aria-describedby="j-paths-h"
                      value={jobForm.paths}
                      onChange={(e) => setJobForm((p) => ({ ...p, paths: e.target.value }))}
                    />
                    <span className="field__hint" id="j-paths-h">
                      Comma-separated HTTP paths on the origin. Leave blank to derive from Origin / URL or default to{' '}
                      <code>/</code>.
                    </span>
                  </div>
                )}

                <fieldset className="field">
                  <legend>Probe types</legend>
                  <div className="row" role="group" aria-label="Probe types" style={{ gap: 'var(--sp-4)' }}>
                    {PROBE_TYPES.map((pt) => {
                      const checked = probeTypes.includes(pt.id);
                      return (
                        <label key={pt.id} className="check" title={pt.hint}>
                          <input
                            type="checkbox"
                            name="probe_types"
                            value={pt.id}
                            checked={checked}
                            onChange={(e) => toggleProbeType(pt.id, e.target.checked)}
                          />
                          <span>{pt.label}</span>
                        </label>
                      );
                    })}
                  </div>
                  <span className="field__hint">
                    Choose which probe targets to create (ICMP, TCP, HTTP, DNS). Each selected
                    monitor agent runs every chosen probe type against the target; the chart draws a separate line for each
                    agent and probe type.
                  </span>
                </fieldset>

                {(dnsSelected || (editingJobId && (jobForm.dns_name || jobForm.dns_server))) && (
                  <div className="form-grid">
                    <div className="field">
                      <label htmlFor="j-dns-name">
                        DNS query name {!jobForm.url.trim() && <span className="faint">(required)</span>}
                      </label>
                      <input
                        className="input input--mono"
                        id="j-dns-name"
                        name="dns_name"
                        placeholder="shop.example.test"
                        required={!jobForm.url.trim()}
                        value={jobForm.dns_name}
                        disabled={Boolean(editingJobId)}
                        onChange={(e) => setJobForm((p) => ({ ...p, dns_name: e.target.value }))}
                      />
                      <span className="field__hint">
                        Hostname to resolve. Defaults to the Origin / URL hostname when omitted.
                      </span>
                    </div>
                    <div className="field">
                      <label htmlFor="j-dns-server">DNS resolver (optional)</label>
                      <input
                        className="input input--mono"
                        id="j-dns-server"
                        name="dns_server"
                        placeholder="system resolver, or 198.51.100.12:53"
                        value={jobForm.dns_server}
                        disabled={Boolean(editingJobId)}
                        onChange={(e) => setJobForm((p) => ({ ...p, dns_server: e.target.value }))}
                      />
                      <span className="field__hint">
                        UDP resolver <code>host:port</code> (or IP, defaults to port 53). Empty uses the agent&apos;s
                        system resolver.
                      </span>
                    </div>
                  </div>
                )}

                <div className="row">
                  <button
                    className="btn btn--primary"
                    type="submit"
                    disabled={savingJob || noBackend || jobAgents.length === 0}
                  >
                    <svg className="icon" aria-hidden="true">
                      <use href={editingJobId ? '#i-check' : '#i-plus'} />
                    </svg>
                    {editingJobId ? 'Apply' : 'Create monitor job'}
                  </button>
                  {editingJobId && (
                    <button
                      className="btn"
                      type="button"
                      disabled={savingJob}
                      onClick={resetJobForm}
                    >
                      Cancel
                    </button>
                  )}
                </div>
              </form>
              )}
            </section>
          </div>
        </div>
      </div>
    </>
  );
}
