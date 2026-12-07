import { api } from './api.js';
import { liveAdapters, readLiveSnapshot, requestLive } from './liveWire.js';

export const RETENTION_MS = 600_000;
export const RECENT_WINDOW_MS = 60_000;
export const LEGACY_TAIL_SEC = 70;
export const DEFAULT_RETRY_DELAYS_MS = [1000, 2000, 4000];
export const DEFAULT_REQUEST_TIMEOUT_MS = 20_000;

export const emptyOverlay = { commands: [], intervals: [] };

export function commandView(c) {
  return {
    ...c,
    shot: c.shot || '',
    startMs: Date.parse(c.start),
    endMs: c.end ? Date.parse(c.end) : null,
    interval_packets: c.interval_packets ?? null,
  };
}

export function intervalView(bin) {
  return {
    startMs: Date.parse(bin.start),
    endMs: Date.parse(bin.end),
    packets: bin.packets ?? 0,
    packetsKnown: bin.packets_known !== false,
  };
}

export function legacyOverlay(data) {
  return {
    snapNowMs: Date.parse(data.now),
    windowSec: data.window_sec,
    commands: (data.commands || []).map(commandView),
    intervals: (data.intervals || []).map(intervalView),
  };
}

export function legacyPoints(data) {
  return (data.series || []).flatMap(({ points, ...series }) => points.map((point) => ({ ...series, ...point })));
}

export function registerMonitorAdapters(adapters = liveAdapters) {
  Object.assign(adapters, {
    'monitor.samples': {
      reconcilesHistory: true,
      present(rows, _meta, info) {
        return {
          items: Array.from(rows),
          baseline: info?.baseline ?? 0,
          baselineCursor: info?.baselineCursor ?? '',
          cursor: info?.cursor ?? '',
          historyLost: Boolean(info?.historyLost),
        };
      },
    },
    'monitor.config': {
      present(rows, meta) {
        return rows.get('config') ?? meta;
      },
      legacy: {
        url: () => '/api/monitor/config',
        snapshot(data) {
          return data?.settings && { rows: new Map(), meta: { ...data, legacy: true } };
        },
        event: () => null,
      },
    },
    'monitor.overlays': {
      present(rows) {
        const commands = [];
        const bins = [];
        for (const [key, value] of rows) {
          if (key.startsWith('cmd:')) commands.push(value);
          else if (key.startsWith('bin:')) bins.push(value);
        }
        bins.sort((a, b) => Date.parse(a.start) - Date.parse(b.start));
        return {
          commands: commands
            .map((cmd) => ({
              ...commandView(cmd),
              interval_packets: bins.map((bin) => bin.sessions?.[cmd.session] ?? null),
            }))
            .sort((a, b) => a.startMs - b.startMs),
          intervals: bins.map(intervalView),
        };
      },
    },
    // One legacy composite fetch serves whichever topics the server omitted.
    'monitor.legacy': {
      present: (_, meta) => meta,
      legacy: {
        url: () => `/api/monitor/live?window=${LEGACY_TAIL_SEC}`,
        snapshot(data) {
          return data?.now && { rows: new Map(), meta: data };
        },
        event: () => null,
      },
    },
  });
}

export function parseMonitorCursorAt(cursor) {
  if (typeof cursor !== 'string') return NaN;
  const parts = cursor.split('-');
  if (parts.length !== 3 || !parts[2]) return NaN;
  try {
    const ms = Number(BigInt(parts[2]) / 1_000_000n);
    return Number.isFinite(ms) && ms > 0 ? ms : NaN;
  } catch {
    const ns = Number(parts[2]);
    return Number.isFinite(ns) && ns > 0 ? Math.floor(ns / 1e6) : NaN;
  }
}

export function addUnresolvedGap(gaps, from, to) {
  if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from) return gaps;
  const combined = [...gaps, { from, to }].sort((a, b) => a.from - b.from || a.to - b.to);
  const merged = [];
  for (const item of combined) {
    const prev = merged[merged.length - 1];
    if (prev && item.from <= prev.to) {
      prev.to = Math.max(prev.to, item.to);
    } else {
      merged.push({ from: item.from, to: item.to });
    }
  }
  return merged;
}

export function coverInterval(gaps, from, to) {
  if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from || !gaps.length) return gaps;
  const next = [];
  for (const g of gaps) {
    if (g.to <= from || g.from >= to) {
      next.push(g);
      continue;
    }
    if (g.from < from) next.push({ from: g.from, to: from });
    if (g.to > to) next.push({ from: to, to: g.to });
  }
  return next;
}

export function pruneExpiredGaps(gaps, cutoff) {
  if (!Number.isFinite(cutoff) || !gaps.length) return gaps;
  const next = [];
  for (const g of gaps) {
    if (g.to <= cutoff) continue;
    next.push({ from: Math.max(g.from, cutoff), to: g.to });
  }
  return next;
}

function normalizeSampleData(data) {
  if (!data) return null;
  if (Array.isArray(data)) {
    return {
      items: data,
      baseline: data.length ? 1 : 0,
      baselineCursor: data[data.length - 1]?.[0] ?? '',
      cursor: data[data.length - 1]?.[0] ?? '',
      historyLost: false,
    };
  }
  return data;
}

/**
 * Coordinates Monitor Live's 60 s bootstrap ingestion, bounded older-band
 * backfill/retry/re-anchoring, gap interval tracking, and legacy fallback.
 */
export function createMonitorLiveController({
  readOlder = (cursor, signal) =>
    readLiveSnapshot(
      requestLive,
      { stream: 'monitor.samples', kind: 'append', scope: `older:${cursor}` },
      { after: '', controller: { signal } }
    ),
  readLegacyFull = (signal) =>
    api('GET', '/api/monitor/live?window=600', undefined, { signal, maxBytes: 16 * 1024 * 1024 }),
  resolveHistory = () => {},
  serverNow = () => Date.now(),
  anchorClock = () => {},
  onPoints = () => {},
  onLegacyOverlay = () => {},
  onFirstPaint = () => {},
  onGapChange = () => {},
  setTimer = (fn, ms) => window.setTimeout(fn, ms),
  clearTimer = (id) => window.clearTimeout(id),
  retryDelaysMs = DEFAULT_RETRY_DELAYS_MS,
  requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS,
} = {}) {
  let seenPieces = new Set();
  const cursorTimes = new Map();
  let prevPieceNow = null;
  let activeBaseline = 0;
  let coveredBaseline = 0;
  let baselineCursor = '';
  let latestCursor = '';
  let latestHistoryLost = false;
  let gaps = [];
  let hasGap = false;
  let liveActive = false;

  let inFlight = null;
  let retryTask = null;
  let pendingReanchor = null;

  let legacyInFlight = null;
  let legacyRetryTask = null;
  let legacyCompleted = false;
  let legacyAnchorData = null;

  function cursorAt(cursor) {
    if (!cursor) return NaN;
    if (cursorTimes.has(cursor)) return cursorTimes.get(cursor);
    return parseMonitorCursorAt(cursor);
  }

  function updateGapState(baselineForResolve = activeBaseline) {
    const cutoff = serverNow() - RETENTION_MS;
    gaps = pruneExpiredGaps(gaps, cutoff);
    const nextGap = gaps.length > 0;
    if (nextGap !== hasGap) {
      hasGap = nextGap;
      onGapChange(nextGap);
    }
    if (!nextGap && latestHistoryLost && coveredBaseline >= baselineForResolve && baselineForResolve > 0) {
      resolveHistory(baselineForResolve);
    }
  }

  function clearSampleTasks(reason = 'reset') {
    if (inFlight) {
      const task = inFlight;
      inFlight = null;
      if (task.timer !== undefined) clearTimer(task.timer);
      task.controller.abort(reason);
    }
    if (retryTask) {
      clearTimer(retryTask.timer);
      retryTask = null;
    }
    pendingReanchor = null;
  }

  function clearLegacyTasks(reason = 'reset') {
    if (legacyInFlight) {
      const task = legacyInFlight;
      legacyInFlight = null;
      if (task.timer !== undefined) clearTimer(task.timer);
      task.controller.abort(reason);
    }
    if (legacyRetryTask) {
      clearTimer(legacyRetryTask.timer);
      legacyRetryTask = null;
    }
  }

  function applyPieceCoverage(piece, explicitPrevNow) {
    const pNow = Date.parse(piece.now);
    const pFrom = Date.parse(piece.from);
    const pTo = Date.parse(piece.to);
    const pCoveredFrom = Date.parse(piece.covered_from);
    if (piece.incomplete) {
      if (Number.isFinite(pFrom) && Number.isFinite(pTo)) {
        if (Number.isFinite(pCoveredFrom) && pCoveredFrom >= pFrom && pCoveredFrom <= pTo) {
          gaps = coverInterval(gaps, pCoveredFrom, pTo);
          gaps = addUnresolvedGap(gaps, pFrom, pCoveredFrom);
        } else {
          gaps = addUnresolvedGap(gaps, pFrom, pTo);
        }
      } else {
        const gTo = Number.isFinite(pNow) ? pNow : serverNow();
        const gFrom = Number.isFinite(explicitPrevNow) ? explicitPrevNow : gTo - 1000;
        gaps = addUnresolvedGap(gaps, gFrom, gTo);
      }
    } else if (Number.isFinite(pFrom) && Number.isFinite(pTo)) {
      gaps = coverInterval(gaps, pFrom, pTo);
    } else if (Number.isFinite(explicitPrevNow) && Number.isFinite(pNow) && pNow >= explicitPrevNow) {
      gaps = coverInterval(gaps, explicitPrevNow, pNow);
    }
  }

  function overlapsRetention(atMs) {
    if (!Number.isFinite(atMs)) return false;
    return atMs - RECENT_WINDOW_MS > serverNow() - RETENTION_MS;
  }

  function canRepairWithLatest(fromAtMs) {
    if (!latestCursor) return false;
    const latestAt = cursorAt(latestCursor);
    if (!overlapsRetention(latestAt)) return false;
    if (gaps.length > 0) return true;
    return Number.isFinite(fromAtMs) && latestAt - RECENT_WINDOW_MS > serverNow() - RETENTION_MS;
  }

  function scheduleSampleRetry(baseline, cursor, attempts, bandFrom, bandTo) {
    if (attempts > retryDelaysMs.length) {
      const cutoff = serverNow() - RETENTION_MS;
      if (Number.isFinite(bandFrom) && Number.isFinite(bandTo) && bandTo > cutoff) {
        gaps = addUnresolvedGap(gaps, bandFrom, bandTo);
      }
      coveredBaseline = Math.max(coveredBaseline, baseline);
      updateGapState(baseline);
      return;
    }
    const delay = retryDelaysMs[attempts - 1];
    const timer = setTimer(() => {
      if (retryTask?.timer !== timer) return;
      retryTask = null;
      if (!liveActive || baseline !== activeBaseline) return;
      const useCursor = overlapsRetention(cursorAt(cursor))
        ? cursor
        : (latestCursor && latestCursor !== cursor && overlapsRetention(cursorAt(latestCursor)) ? latestCursor : cursor);
      startOlderRead(baseline, useCursor, attempts, bandFrom, bandTo);
    }, delay);
    retryTask = { baseline, cursor, attempts, timer };
  }

  function startOlderRead(baseline, targetCursor, attempts = 0, priorBandFrom = NaN, priorBandTo = NaN) {
    if (!liveActive || !targetCursor || baseline !== activeBaseline) return;
    if (inFlight) return;
    const targetAt = cursorAt(targetCursor);
    const bandFrom = Number.isFinite(priorBandFrom) ? priorBandFrom : targetAt - RETENTION_MS;
    const bandTo = Number.isFinite(priorBandTo) ? priorBandTo : targetAt - RECENT_WINDOW_MS;

    if (!overlapsRetention(targetAt)) {
      if (latestCursor && latestCursor !== targetCursor && canRepairWithLatest(targetAt) && attempts < retryDelaysMs.length) {
        startOlderRead(baseline, latestCursor, attempts + 1, bandFrom, bandTo);
        return;
      }
      coveredBaseline = Math.max(coveredBaseline, baseline);
      updateGapState(baseline);
      return;
    }

    const controller = new AbortController();
    const task = { baseline, cursor: targetCursor, controller, timer: undefined };
    inFlight = task;

    function handleFailure() {
      const nextAttempts = attempts + 1;
      if (overlapsRetention(targetAt) || (latestCursor !== targetCursor && overlapsRetention(cursorAt(latestCursor)))) {
        scheduleSampleRetry(baseline, targetCursor, nextAttempts, bandFrom, bandTo);
      } else {
        coveredBaseline = Math.max(coveredBaseline, baseline);
        updateGapState(baseline);
      }
    }

    const timeout = setTimer(() => {
      controller.abort('timeout');
      if (inFlight !== task) return;
      inFlight = null;
      if (baseline !== activeBaseline) return;
      handleFailure();
    }, requestTimeoutMs);
    task.timer = timeout;

    Promise.resolve()
      .then(() => readOlder(targetCursor, controller.signal))
      .then((reply) => {
        clearTimer(timeout);
        if (inFlight !== task) return;
        inFlight = null;
        if (baseline !== activeBaseline) return;
        if (controller.signal.aborted && controller.signal.reason !== 'timeout') return;

        if (!controller.signal.aborted && reply?.items && reply.cursor === targetCursor) {
          const older = [];
          let anyIncomplete = false;
          let minFrom = Infinity;
          let maxTo = -Infinity;
          let maxCoveredFrom = -Infinity;
          let hasCoveredFrom = false;
          for (const piece of reply.items.values()) {
            const stamp = piece.server_now || piece.now;
            if (stamp) anchorClock(stamp);
            older.push(...(piece.points || []));
            if (piece.incomplete) anyIncomplete = true;
            const pf = Date.parse(piece.from);
            const pt = Date.parse(piece.to);
            const pcf = Date.parse(piece.covered_from);
            if (Number.isFinite(pf)) minFrom = Math.min(minFrom, pf);
            if (Number.isFinite(pt)) maxTo = Math.max(maxTo, pt);
            if (Number.isFinite(pcf)) {
              maxCoveredFrom = Math.max(maxCoveredFrom, pcf);
              hasCoveredFrom = true;
            }
          }
          onPoints(older, true);
          const effFrom = Number.isFinite(minFrom) ? minFrom : targetAt - RETENTION_MS;
          const effTo = Number.isFinite(maxTo) ? maxTo : targetAt - RECENT_WINDOW_MS;
          if (anyIncomplete) {
            if (hasCoveredFrom && maxCoveredFrom >= effFrom && maxCoveredFrom <= effTo) {
              gaps = coverInterval(gaps, maxCoveredFrom, effTo);
              gaps = addUnresolvedGap(gaps, effFrom, maxCoveredFrom);
            } else {
              gaps = addUnresolvedGap(gaps, effFrom, effTo);
            }
          } else {
            gaps = coverInterval(gaps, effFrom, effTo);
          }
          coveredBaseline = Math.max(coveredBaseline, baseline);
          updateGapState(baseline);
          return;
        }

        const expired = reply?.status === 410 || reply?.error === 'history_expired';
        if (expired) {
          const nextAttempts = attempts + 1;
          if (nextAttempts <= retryDelaysMs.length && latestCursor && latestCursor !== targetCursor &&
              overlapsRetention(cursorAt(latestCursor))) {
            startOlderRead(baseline, latestCursor, nextAttempts, bandFrom, bandTo);
            return;
          }
          const cutoff = serverNow() - RETENTION_MS;
          if (Number.isFinite(bandTo) && bandTo > cutoff) {
            gaps = addUnresolvedGap(gaps, bandFrom, bandTo);
            if (nextAttempts <= retryDelaysMs.length) {
              pendingReanchor = { baseline, cursor: targetCursor, attempts: nextAttempts, bandFrom, bandTo };
            }
          }
          coveredBaseline = Math.max(coveredBaseline, baseline);
          updateGapState(baseline);
          return;
        }

        handleFailure();
      })
      .catch(() => {
        clearTimer(timeout);
        if (inFlight !== task) return;
        inFlight = null;
        if (baseline !== activeBaseline) return;
        if (controller.signal.aborted && controller.signal.reason !== 'timeout') return;
        handleFailure();
      });
  }

  function startLegacyRead(startData, attempts = 0, { legacySamples, legacyOverlays } = {}) {
    if (!liveActive || legacyInFlight || legacyCompleted) return;
    const controller = new AbortController();
    const timeout = setTimer(() => controller.abort('timeout'), requestTimeoutMs);
    const task = { controller, timer: timeout };
    legacyInFlight = task;
    const startNowMs = Date.parse(startData.now);

    Promise.resolve()
      .then(() => readLegacyFull(controller.signal))
      .then((reply) => {
        clearTimer(timeout);
        if (legacyInFlight !== task) return;
        legacyInFlight = null;
        if (!liveActive || (controller.signal.aborted && controller.signal.reason !== 'timeout')) return;
        if (!controller.signal.aborted && reply?.ok) {
          const full = reply.data;
          if (legacySamples) {
            const boundary = startNowMs - LEGACY_TAIL_SEC * 1000;
            onPoints(legacyPoints(full).filter((p) => Date.parse(p.t) < boundary), true);
            gaps = coverInterval(gaps, startNowMs - RETENTION_MS, boundary);
            updateGapState();
          }
          if (legacyOverlays) {
            onLegacyOverlay(full);
          }
          legacyCompleted = true;
          return;
        }
        const nextAttempts = attempts + 1;
        if (nextAttempts <= retryDelaysMs.length) {
          const timer = setTimer(() => {
            if (legacyRetryTask?.timer !== timer) return;
            legacyRetryTask = null;
            startLegacyRead(startData, nextAttempts, { legacySamples, legacyOverlays });
          }, retryDelaysMs[nextAttempts - 1]);
          legacyRetryTask = { timer };
          return;
        }
        if (legacySamples && Number.isFinite(startNowMs)) {
          gaps = addUnresolvedGap(gaps, startNowMs - RETENTION_MS, startNowMs - LEGACY_TAIL_SEC * 1000);
          updateGapState();
        }
        legacyCompleted = true;
      })
      .catch(() => {
        clearTimer(timeout);
        if (legacyInFlight !== task) return;
        legacyInFlight = null;
        if (!liveActive || (controller.signal.aborted && controller.signal.reason !== 'timeout')) return;
        const nextAttempts = attempts + 1;
        if (nextAttempts <= retryDelaysMs.length) {
          const timer = setTimer(() => {
            if (legacyRetryTask?.timer !== timer) return;
            legacyRetryTask = null;
            startLegacyRead(startData, nextAttempts, { legacySamples, legacyOverlays });
          }, retryDelaysMs[nextAttempts - 1]);
          legacyRetryTask = { timer };
          return;
        }
        if (legacySamples && Number.isFinite(startNowMs)) {
          gaps = addUnresolvedGap(gaps, startNowMs - RETENTION_MS, startNowMs - LEGACY_TAIL_SEC * 1000);
          updateGapState();
        }
        legacyCompleted = true;
      });
  }

  return {
    setLive(active) {
      liveActive = Boolean(active);
      if (!liveActive) {
        clearSampleTasks('inactive');
        clearLegacyTasks('inactive');
      }
    },
    ingestSamples(samplesState, live) {
      liveActive = Boolean(live);
      if (!liveActive) return;
      if (samplesState?.error === 'unsupported_stream') {
        clearSampleTasks('unsupported');
        return;
      }
      const data = normalizeSampleData(samplesState?.data);
      if (!data) return;
      latestHistoryLost = Boolean(data.historyLost);
      const { items } = data;
      if (!items?.length) return;

      const next = new Set();
      const arrivals = [];
      const first = seenPieces.size === 0;
      const isNewBaseline = data.baseline > activeBaseline;
      let prevNow = isNewBaseline ? null : prevPieceNow;

      for (const [key, piece] of items) {
        next.add(key);
        const pieceNow = Date.parse(piece.now);
        if (Number.isFinite(pieceNow)) cursorTimes.set(key, pieceNow);
        if (seenPieces.has(key)) continue;
        anchorClock(piece.server_now || piece.now);
        arrivals.push(...(piece.points || []));
        applyPieceCoverage(piece, prevNow);
        if (Number.isFinite(pieceNow)) prevNow = pieceNow;
      }
      seenPieces = next;
      if (cursorTimes.size > 2048) {
        for (const k of cursorTimes.keys()) {
          if (!next.has(k) && k !== baselineCursor) cursorTimes.delete(k);
        }
      }
      prevPieceNow = prevNow;
      latestCursor = data.cursor || items[items.length - 1][0];
      onPoints(arrivals, false);
      if (first) onFirstPaint();

      if (isNewBaseline) {
        clearSampleTasks('reset');
        activeBaseline = data.baseline;
        baselineCursor = data.baselineCursor || items[0][0] || latestCursor;
        const basePiece = items.find(([k]) => k === baselineCursor)?.[1] ?? items[items.length - 1][1];
        const baseFrom = Date.parse(basePiece?.from);
        const prevEnd = prevPieceNow;
        if (data.baseline > 1 && Number.isFinite(baseFrom) && Number.isFinite(prevEnd) && prevEnd < baseFrom) {
          // Ensure a reset gap before the new baseline is reflected until older recovery repairs it.
        }
        startOlderRead(activeBaseline, baselineCursor, 0);
      } else if (pendingReanchor && pendingReanchor.baseline === activeBaseline &&
                 latestCursor && latestCursor !== pendingReanchor.cursor) {
        const p = pendingReanchor;
        pendingReanchor = null;
        startOlderRead(p.baseline, latestCursor, p.attempts, p.bandFrom, p.bandTo);
      } else if (!inFlight && !retryTask && coveredBaseline < activeBaseline && baselineCursor) {
        startOlderRead(activeBaseline, baselineCursor, 0);
      }

      updateGapState(activeBaseline);
    },
    ingestLegacy({ live, legacySamples, legacyOverlays, legacyData }) {
      liveActive = Boolean(live);
      if (!liveActive || !legacyData || (!legacySamples && !legacyOverlays)) return;
      if (legacyCompleted || legacyInFlight || legacyRetryTask) return;
      if (!legacyAnchorData) legacyAnchorData = legacyData;
      startLegacyRead(legacyAnchorData, 0, { legacySamples, legacyOverlays });
    },
    tick() {
      updateGapState(activeBaseline);
    },
    destroy() {
      liveActive = false;
      clearSampleTasks('destroy');
      clearLegacyTasks('destroy');
    },
    state() {
      return {
        activeBaseline,
        coveredBaseline,
        baselineCursor,
        latestCursor,
        hasGap,
        gaps: gaps.map((g) => ({ ...g })),
      };
    },
  };
}
