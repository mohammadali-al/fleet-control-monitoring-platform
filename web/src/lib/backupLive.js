import { liveAdapters } from './liveWire.js';

export function isBackupNoBackendError(err) {
  if (!err) return false;
  const s = String(err);
  return (
    s === 'source_unavailable' ||
    s === 'HTTP 503' ||
    s.includes('no backend configured') ||
    s.includes('not configured')
  );
}

export function registerBackupAdapters(adapters = liveAdapters) {
  if (adapters['backup.status']) return;
  adapters['backup.status'] = {
    normalize(params) {
      return params && Object.keys(params).length ? null : '';
    },
    present(rows, meta) {
      const cfg = rows.get('config') ?? null;
      const schedule = rows.get('schedule') ?? null;
      const lastBackup = rows.get('last_backup') ?? null;
      const job = rows.get('job') ?? null;
      const lastJob = rows.get('last_job') ?? null;
      const recentJobsRaw = rows.get('recent_jobs');
      const recentJobs = Array.isArray(recentJobsRaw) ? recentJobsRaw : [];
      const reminder = rows.get('reminder') ?? null;
      return {
        configured: Boolean(cfg?.configured),
        server: cfg?.configured ? (cfg.server ?? null) : null,
        set: Array.isArray(cfg?.set) ? cfg.set : [],
        suggested: cfg?.suggested ?? null,
        schedule,
        lastBackup,
        job,
        lastJob,
        recentJobs,
        reminder,
        ...(meta?.legacy ? { legacy: true } : {}),
      };
    },
    legacy: {
      url: () => '/api/backup',
      snapshot(data) {
        if (!data || typeof data !== 'object' || typeof data.configured !== 'boolean') return null;
        const rows = new Map();
        rows.set('config', {
          configured: Boolean(data.configured),
          server: data.configured ? (data.server ?? null) : null,
          set: Array.isArray(data.set) ? data.set : [],
          suggested: data.suggested ?? null,
        });
        if (data.schedule) rows.set('schedule', data.schedule);
        if (data.last_backup) rows.set('last_backup', data.last_backup);
        if (data.job) rows.set('job', data.job);
        if (data.last_job) rows.set('last_job', data.last_job);
        if (Array.isArray(data.recent_jobs)) rows.set('recent_jobs', data.recent_jobs);
        if (data.reminder) rows.set('reminder', data.reminder);
        return { rows, meta: { legacy: true } };
      },
      event: () => null,
    },
  };
}

registerBackupAdapters();

export function backupServerKey(data) {
  if (!data?.configured) return '';
  const srv = data.server;
  if (!srv || typeof srv !== 'object') return 'configured';
  return JSON.stringify([
    srv.host || '',
    srv.port || 0,
    srv.user || '',
    srv.host_key_fp || '',
    srv.added_at || '',
    srv.remote_path || '',
  ]);
}

export function backupJobId(job) {
  if (!job || typeof job !== 'object') return '';
  if (typeof job.id === 'string' && job.id) return job.id;
  return `legacy:${job.kind || ''}:${job.started || ''}`;
}

export function backupRecordId(rec) {
  if (!rec || typeof rec !== 'object') return '';
  if (typeof rec.id === 'string' && rec.id) return rec.id;
  return `last:${rec.started || ''}:${rec.finished || ''}`;
}

export function backupComparisonStateKey(data) {
  if (!data?.configured) return '';
  const serverKey = backupServerKey(data);
  const lastBackupId = backupRecordId(data.lastBackup);
  let terminalJobId = '';
  if (data.job && data.job.state !== 'running') {
    terminalJobId = backupJobId(data.job);
  } else if (data.lastJob && data.lastJob.state !== 'running') {
    terminalJobId = backupJobId(data.lastJob);
  }
  return JSON.stringify([serverKey, lastBackupId, terminalJobId]);
}

export function findJobInSnapshot(data, runId) {
  if (!data || !runId) return null;
  const candidates = [];
  if (data.job) candidates.push(data.job);
  if (data.lastJob) candidates.push(data.lastJob);
  if (Array.isArray(data.recentJobs)) {
    for (let i = data.recentJobs.length - 1; i >= 0; i -= 1) {
      if (data.recentJobs[i]) candidates.push(data.recentJobs[i]);
    }
  }
  let runningMatch = null;
  for (const j of candidates) {
    if (backupJobId(j) !== runId) continue;
    if (j.state !== 'running') return j;
    if (!runningMatch) runningMatch = j;
  }
  return runningMatch;
}

export function formatJobCompletionStatus(job) {
  const done = job.state === 'done';
  const prefix = job.kind === 'import' ? 'Import ' : 'Backup ';
  return {
    kind: done ? 'ok' : 'danger',
    msg: prefix + (done ? `finished. ${job.summary || ''}` : `failed: ${job.error || ''}`),
  };
}

export function formatScheduledCompletionStatus(rec) {
  return {
    kind: rec.ok ? 'ok' : 'danger',
    msg: rec.ok
      ? `Scheduled backup finished. ${rec.uploaded ?? 0} file(s) uploaded.`
      : `Scheduled backup failed${rec.failed ? `: ${rec.failed} file(s) failed.` : '.'}`,
  };
}

export function createBackupRunTracker() {
  return {
    initialized: false,
    seenTerminalIds: new Set(),
    submittedIds: new Set(),
    activeObservedIds: new Set(),
    pendingPostJob: null,
  };
}

export function recordSubmittedJob(tracker, job, latestData) {
  const id = backupJobId(job);
  if (!id) {
    return { accepted: false, stale: false, job: null };
  }
  const existing = findJobInSnapshot(latestData, id);
  if (tracker.seenTerminalIds.has(id) || (existing && existing.state !== 'running')) {
    return { accepted: false, stale: true, job: existing || job };
  }
  tracker.submittedIds.add(id);
  tracker.activeObservedIds.add(id);

  // If the live store already shows a different running job, the submitted job
  // was overtaken before this POST resolved; do not roll back active UI state.
  const currentRunning =
    latestData?.job &&
    latestData.job.state === 'running' &&
    backupJobId(latestData.job) !== id;
  if (!currentRunning) {
    tracker.pendingPostJob = job;
  }
  return { accepted: !currentRunning, stale: Boolean(currentRunning), job };
}

function collectTerminalJobs(data) {
  const out = [];
  const seen = new Set();
  const push = (j) => {
    if (!j || j.state === 'running') return;
    const id = backupJobId(j);
    if (!id || seen.has(id)) return;
    seen.add(id);
    out.push(j);
  };
  if (Array.isArray(data?.recentJobs)) {
    for (const j of data.recentJobs) push(j);
  }
  push(data?.lastJob);
  push(data?.job);
  return out;
}

export function reconcileBackupRuns(tracker, data) {
  if (!data) {
    return {
      newlyCompletedJobs: [],
      newlyCompletedScheduled: null,
      effectiveJob: tracker.pendingPostJob,
    };
  }

  const pendingId = backupJobId(tracker.pendingPostJob);
  if (pendingId) {
    const match = findJobInSnapshot(data, pendingId);
    const newerRunning = data.job && data.job.state === 'running' && backupJobId(data.job) !== pendingId;
    if (match || newerRunning) {
      tracker.pendingPostJob = null;
    }
  }

  const terminalJobs = collectTerminalJobs(data);
  const activeId = data.job && data.job.state === 'running' ? backupJobId(data.job) : '';
  const newlyCompletedJobs = [];
  let newlyCompletedScheduled = null;

  if (!tracker.initialized) {
    tracker.initialized = true;
    for (const tj of terminalJobs) {
      const id = backupJobId(tj);
      if (tracker.submittedIds.has(id)) {
        tracker.seenTerminalIds.add(id);
        tracker.activeObservedIds.delete(id);
        newlyCompletedJobs.push(tj);
      } else {
        tracker.seenTerminalIds.add(id);
      }
    }
    const recId = backupRecordId(data.lastBackup);
    if (recId) {
      if (
        tracker.submittedIds.has(recId) &&
        !newlyCompletedJobs.some((j) => backupJobId(j) === recId)
      ) {
        tracker.seenTerminalIds.add(recId);
        newlyCompletedScheduled = data.lastBackup;
      } else {
        tracker.seenTerminalIds.add(recId);
      }
    }
    if (activeId) {
      tracker.activeObservedIds.add(activeId);
    }
  } else {
    if (activeId) {
      tracker.activeObservedIds.add(activeId);
    }
    for (const tj of terminalJobs) {
      const id = backupJobId(tj);
      if (!tracker.seenTerminalIds.has(id)) {
        tracker.seenTerminalIds.add(id);
        tracker.activeObservedIds.delete(id);
        newlyCompletedJobs.push(tj);
      }
    }
    const recId = backupRecordId(data.lastBackup);
    if (recId && !tracker.seenTerminalIds.has(recId)) {
      tracker.seenTerminalIds.add(recId);
      const sameLegacyBackup =
        !data.lastBackup?.id &&
        newlyCompletedJobs.some((j) => j.kind === 'backup' && j.started === data.lastBackup.started);
      if (!sameLegacyBackup) {
        newlyCompletedScheduled = data.lastBackup;
      }
    }
  }

  const effectiveJob = tracker.pendingPostJob || data.job || null;
  return { newlyCompletedJobs, newlyCompletedScheduled, effectiveJob };
}

export function createBackupDiffController({ fetchDiff, onState }) {
  let seq = 0;
  let controller = null;
  let configured = false;
  let currentServerKey = '';
  let currentStateKey = '';
  let inFlightPromise = null;
  let inFlightStateKey = null;
  let lastComparedStateKey = '';
  let initialComparedServer = '';
  let destroyed = false;

  const emit = (patch) => {
    if (!destroyed) onState(patch);
  };

  const abortInFlight = () => {
    seq += 1;
    if (controller) {
      controller.abort();
      controller = null;
    }
    inFlightPromise = null;
    inFlightStateKey = null;
  };

  return {
    syncConfig(data, { noBackend = false } = {}) {
      const nextConfigured = Boolean(data?.configured && !noBackend);
      const nextServerKey = nextConfigured ? backupServerKey(data) : '';
      const nextStateKey = nextConfigured ? backupComparisonStateKey(data) : '';

      const serverChanged = nextServerKey !== currentServerKey || nextConfigured !== configured;
      configured = nextConfigured;
      currentServerKey = nextServerKey;
      currentStateKey = nextStateKey;

      if (serverChanged) {
        abortInFlight();
        if (!configured) {
          initialComparedServer = '';
          lastComparedStateKey = '';
        }
        emit({ diff: null, diffError: '', reach: null, diffLoading: false });
      }
      return {
        shouldInitialCompare: Boolean(
          configured && currentServerKey && initialComparedServer !== currentServerKey
        ),
        serverKey: currentServerKey,
        stateKey: currentStateKey,
      };
    },

    markInitialHandled(serverKey, stateKey) {
      if (serverKey) initialComparedServer = serverKey;
      if (stateKey) lastComparedStateKey = stateKey;
    },

    applyServerAdded(addData, currentData) {
      const srv = addData?.server ?? null;
      const srvKey = srv ? backupServerKey({ configured: true, server: srv }) : currentServerKey;
      const stKey = srvKey
        ? backupComparisonStateKey({
            configured: true,
            server: srv,
            lastBackup: currentData?.lastBackup ?? null,
            job: currentData?.job ?? null,
            lastJob: currentData?.lastJob ?? null,
          })
        : '';
      abortInFlight();
      configured = true;
      currentServerKey = srvKey;
      currentStateKey = stKey;
      if (addData?.diff) {
        initialComparedServer = srvKey;
        lastComparedStateKey = stKey;
        emit({ diff: addData.diff, diffError: '', reach: 'ok', diffLoading: false });
      } else if (addData?.diff_error) {
        initialComparedServer = srvKey;
        lastComparedStateKey = stKey;
        emit({ diff: null, diffError: addData.diff_error, reach: 'error', diffLoading: false });
      }
    },

    requestDiff({ explicit = false, stateKey = currentStateKey } = {}) {
      if (!configured) return Promise.resolve();
      if (!explicit) {
        if (inFlightPromise && inFlightStateKey === stateKey) {
          return inFlightPromise;
        }
        if (lastComparedStateKey && lastComparedStateKey === stateKey) {
          return Promise.resolve();
        }
      }

      abortInFlight();
      const mySeq = seq;
      const myController = new AbortController();
      controller = myController;
      const myServerKey = currentServerKey;
      inFlightStateKey = explicit ? null : stateKey;
      if (stateKey) lastComparedStateKey = stateKey;
      if (myServerKey) initialComparedServer = myServerKey;

      emit({ diffLoading: true, diffError: '' });

      const promise = Promise.resolve(fetchDiff(myController.signal))
        .then((r) => {
          if (
            destroyed ||
            myController.signal.aborted ||
            mySeq !== seq ||
            !configured ||
            myServerKey !== currentServerKey
          ) {
            return;
          }
          controller = null;
          inFlightPromise = null;
          inFlightStateKey = null;
          if (!r?.ok) {
            emit({
              diffLoading: false,
              diff: null,
              diffError: r?.data?.error || 'The backup server could not be reached.',
              reach: 'error',
            });
            return;
          }
          emit({
            diffLoading: false,
            diff: r.data,
            diffError: '',
            reach: 'ok',
          });
        });

      inFlightPromise = promise;
      return promise;
    },

    destroy() {
      destroyed = true;
      abortInFlight();
    },
  };
}
