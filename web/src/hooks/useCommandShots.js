import { fmtDur } from '../lib/fmt';

export const SHOT_WINDOW_MS = 1500;

export function queuedMs(entry) {
  if (!entry || !entry.queued_at) return 0;
  const ms = Date.parse(entry.queued_at);
  return Number.isFinite(ms) ? ms : 0;
}

/**
 * Normalize an exit payload into a display key, human label, semantic tone, and icon id.
 */
export function exitSummary(exit) {
  const x = exit || { reason: 'error', exit_code: -1 };
  const code = x.exit_code;
  switch (x.reason) {
    case 'exited':
      return code === 0
        ? { key: 'exited:0', label: 'Exited 0', tone: 'ok', icon: 'i-check' }
        : { key: `exited:${code}`, label: `Exited ${code}`, tone: 'danger', icon: 'i-x' };
    case 'timeout':
      return { key: 'timeout', label: 'Timed out', tone: 'warn', icon: 'i-clock' };
    case 'terminated':
      return { key: 'terminated', label: 'Terminated', tone: 'warn', icon: 'i-stop' };
    case 'refused':
      return { key: 'refused', label: 'Refused (no confirmation)', tone: 'danger', icon: 'i-x' };
    case 'cancelled':
      return { key: 'cancelled', label: 'Cancelled', tone: 'outline', icon: null };
    case 'lost':
      return { key: 'lost', label: 'Connection lost', tone: 'danger', icon: 'i-x' };
    default:
      return { key: 'error', label: 'Error', tone: 'danger', icon: 'i-x' };
  }
}

/**
 * Group per-(agent, session) oneshot records into shots.
 *
 * Sessions belong to the same shot when:
 * - Same command (and same user if both carry a user field).
 * - If both carry an explicit shotKey in sessionShotMap, those keys match;
 *   otherwise neither is bound to a conflicting explicit key and their queued_at
 *   timestamps fall within SHOT_WINDOW_MS (1500 ms).
 * - Machine IDs within a shot are distinct.
 */
export function groupSessionsIntoShots(commands, sessionShotMap) {
  if (!Array.isArray(commands) || commands.length === 0) return [];

  const sorted = commands
    .slice()
    .sort((a, b) => {
      const diff = queuedMs(b) - queuedMs(a);
      if (diff !== 0) return diff;
      return String(b.session || '').localeCompare(String(a.session || ''));
    });

  const groups = [];
  const byExplicitKey = new Map();

  for (const c of sorted) {
    const cmd = c.command || '';
    const user = c.user || '';
    const ms = queuedMs(c);
    const explicitKey = sessionShotMap?.get ? sessionShotMap.get(c.session) || null : null;

    let target = null;

    if (explicitKey && byExplicitKey.has(explicitKey)) {
      const candidate = byExplicitKey.get(explicitKey);
      const sameUser = !candidate.user || !user || candidate.user === user;
      if (candidate.command === cmd && sameUser && !candidate.machineSet.has(c.machine)) {
        target = candidate;
      }
    }

    if (!target) {
      for (const g of groups) {
        if (g.command !== cmd) continue;
        if (g.user && user && g.user !== user) continue;
        if (g.machineSet.has(c.machine)) continue;

        if (explicitKey && g.explicitKey) {
          if (explicitKey !== g.explicitKey) continue;
          target = g;
          break;
        }

        if (ms > 0 && g.anchorMs > 0 && Math.abs(g.anchorMs - ms) <= SHOT_WINDOW_MS) {
          target = g;
          break;
        }
      }
    }

    if (!target) {
      target = {
        explicitKey,
        command: cmd,
        user,
        anchorMs: ms,
        queuedAt: c.queued_at || '',
        sessions: [c],
        machineSet: new Set([c.machine]),
      };
      groups.push(target);
      if (explicitKey && !byExplicitKey.has(explicitKey)) {
        byExplicitKey.set(explicitKey, target);
      }
    } else {
      target.sessions.push(c);
      target.machineSet.add(c.machine);
      if (!target.user && user) target.user = user;
      if (!target.explicitKey && explicitKey) {
        target.explicitKey = explicitKey;
        if (!byExplicitKey.has(explicitKey)) byExplicitKey.set(explicitKey, target);
      }
      if (ms > 0 && (target.anchorMs === 0 || ms < target.anchorMs)) {
        target.anchorMs = ms;
        target.queuedAt = c.queued_at || target.queuedAt;
      }
    }
  }

  return groups
    .map((g) => {
      const sessions = g.sessions.slice().sort((a, b) => {
        const m = String(a.machine || '').localeCompare(String(b.machine || ''));
        if (m !== 0) return m;
        return String(a.session || '').localeCompare(String(b.session || ''));
      });

      let queued = 0;
      let running = 0;
      let finished = 0;
      for (const s of sessions) {
        if (s.state === 'queued') queued++;
        else if (s.state === 'running') running++;
        else if (s.state === 'finished') finished++;
      }

      const counts = {
        total: sessions.length,
        queued,
        running,
        finished,
      };
      const firstId = sessions
        .map((s) => String(s.session || ''))
        .sort()[0];

      return {
        key: g.explicitKey || `shot:${firstId}`,
        command: g.command,
        user: g.user,
        queuedAt: g.queuedAt,
        queuedAtMs: g.anchorMs,
        sessions,
        machines: sessions.map((s) => s.machine),
        counts,
        isActive: queued > 0 || running > 0,
        isFinished: sessions.length > 0 && finished === sessions.length,
      };
    })
    .sort((a, b) => b.queuedAtMs - a.queuedAtMs);
}

/**
 * Format active state breakdown for a Live Runs shot chip.
 */
export function summarizeShotStateCounts(counts) {
  if (!counts) return '';
  const parts = [];
  if (counts.running > 0) parts.push(`${counts.running} running`);
  if (counts.queued > 0) parts.push(`${counts.queued} queued`);
  if (counts.finished > 0) parts.push(`${counts.finished} finished`);
  return parts.join(', ');
}

/**
 * Summarize per-agent durations for a History shot row ("2.2–4.1 s" or single value).
 */
export function summarizeShotDuration(sessions) {
  if (!Array.isArray(sessions) || sessions.length === 0) return '—';
  const durations = [];
  for (const s of sessions) {
    const ms = s.exit?.duration_ms;
    if (typeof ms === 'number' && Number.isFinite(ms)) durations.push(ms);
  }
  if (durations.length === 0) return '—';
  const min = Math.min(...durations);
  const max = Math.max(...durations);
  const minStr = fmtDur(min);
  const maxStr = fmtDur(max);
  if (minStr === maxStr) return minStr;
  if (minStr.endsWith(' s') && maxStr.endsWith(' s')) {
    return `${minStr.slice(0, -2)}\u2013${maxStr}`;
  }
  return `${minStr}\u2013${maxStr}`;
}

/**
 * Group session outcomes into ordered summary chips for a History shot row.
 */
export function summarizeShotResults(sessions) {
  if (!Array.isArray(sessions) || sessions.length === 0) return [];
  const map = new Map();
  for (const s of sessions) {
    const info = exitSummary(s.exit);
    const existing = map.get(info.key);
    if (existing) {
      existing.count++;
    } else {
      map.set(info.key, { ...info, count: 1 });
    }
  }
  return Array.from(map.values());
}

/**
 * Compact machine list for a collapsed multi-agent History row.
 */
export function summarizeShotMachines(machines, limit = 2) {
  if (!Array.isArray(machines) || machines.length === 0) return '';
  if (machines.length <= limit) return machines.join(', ');
  return `${machines.slice(0, limit).join(', ')} +${machines.length - limit}`;
}

/**
 * Match a History shot against the filter input (command, session IDs, machines, exit labels).
 */
export function shotMatchesFilter(shot, query) {
  const q = String(query || '').trim().toLowerCase();
  if (!q) return true;
  if ((shot.command || '').toLowerCase().includes(q)) return true;
  return shot.sessions.some((c) => {
    const exitLabel = c.exit ? exitSummary(c.exit).label : c.state || '';
    return `${c.session || ''} ${c.machine || ''} ${exitLabel}`.toLowerCase().includes(q);
  });
}
