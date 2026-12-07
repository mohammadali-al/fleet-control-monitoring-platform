import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../lib/api';
import {
  backupComparisonStateKey,
  createBackupDiffController,
  createBackupRunTracker,
  formatJobCompletionStatus,
  formatScheduledCompletionStatus,
  isBackupNoBackendError,
  reconcileBackupRuns,
  recordSubmittedJob,
  registerBackupAdapters,
} from '../lib/backupLive';
import { useEvents } from '../lib/events';
import { useLiveState } from '../lib/liveState';

registerBackupAdapters();

export function useBackup() {
  const backupLive = useLiveState('backup.status');

  const noBackend = Boolean(
    (backupLive.status === 'unavailable' || backupLive.status === 'stale') &&
      backupLive.data === undefined &&
      isBackupNoBackendError(backupLive.error)
  );
  const data = noBackend ? undefined : backupLive.data;
  const legacy = Boolean(data?.legacy);

  const [status, setStatus] = useState(null);
  const [diffState, setDiffState] = useState({
    diff: null,
    diffLoading: false,
    diffError: '',
    reach: null,
  });
  const [reminderDismissed, setReminderDismissed] = useState(false);
  const [legacyRunRequested, setLegacyRunRequested] = useState(false);
  const [, setOptimisticTick] = useState(0);

  const mountedRef = useRef(true);
  const trackerRef = useRef(null);
  if (!trackerRef.current) {
    trackerRef.current = createBackupRunTracker();
  }
  const latestDataRef = useRef(data);
  latestDataRef.current = data;
  const legacyRef = useRef(legacy);
  legacyRef.current = legacy;
  const refreshRef = useRef(backupLive.refresh);
  refreshRef.current = backupLive.refresh;
  const lastReminderKeyRef = useRef('');

  const diffCtrlRef = useRef(null);
  if (!diffCtrlRef.current) {
    diffCtrlRef.current = createBackupDiffController({
      fetchDiff: (signal) => api('GET', '/api/backup/diff', undefined, { signal }),
      onState: (patch) => {
        if (!mountedRef.current) return;
        setDiffState((prev) => ({ ...prev, ...patch }));
      },
    });
  }

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      diffCtrlRef.current?.destroy();
    };
  }, []);

  // Reconcile server configuration, comparison lifecycle, and run transitions.
  useEffect(() => {
    if (noBackend) {
      diffCtrlRef.current.syncConfig(undefined, { noBackend: true });
      setReminderDismissed(false);
      lastReminderKeyRef.current = '';
      setLegacyRunRequested(false);
      return;
    }
    if (backupLive.status !== 'ready' || !data) {
      return;
    }

    const remKey = data.reminder
      ? `${data.reminder.kind || ''}:${data.reminder.message || ''}`
      : '';
    if (remKey !== lastReminderKeyRef.current) {
      lastReminderKeyRef.current = remKey;
      setReminderDismissed(false);
    }

    const cfgPlan = diffCtrlRef.current.syncConfig(data, { noBackend: false });
    const hadPending = Boolean(trackerRef.current.pendingPostJob);
    const { newlyCompletedJobs, newlyCompletedScheduled } = reconcileBackupRuns(
      trackerRef.current,
      data
    );
    if (hadPending && !trackerRef.current.pendingPostJob) {
      setOptimisticTick((t) => t + 1);
    }

    if (legacy && data.job?.state === 'running') {
      setLegacyRunRequested(false);
    }

    if (newlyCompletedJobs.length > 0) {
      const latest = newlyCompletedJobs[newlyCompletedJobs.length - 1];
      setStatus(formatJobCompletionStatus(latest));
    } else if (newlyCompletedScheduled) {
      setStatus(formatScheduledCompletionStatus(newlyCompletedScheduled));
    }

    if (cfgPlan.shouldInitialCompare) {
      diffCtrlRef.current.requestDiff({ explicit: false, stateKey: cfgPlan.stateKey });
    } else if (
      data.configured &&
      (newlyCompletedJobs.length > 0 || newlyCompletedScheduled)
    ) {
      diffCtrlRef.current.requestDiff({
        explicit: false,
        stateKey: backupComparisonStateKey(data),
      });
    }
  }, [noBackend, backupLive.status, data, legacy]);

  // Legacy-only reconnect resync and 2 s active-job polling fallback.
  useEvents(null, () => {
    if (legacyRef.current) {
      refreshRef.current();
    }
  });

  const legacyPolling = Boolean(
    legacy && !noBackend && (legacyRunRequested || data?.job?.state === 'running')
  );
  useEffect(() => {
    if (!legacyPolling) return undefined;
    const iv = window.setInterval(() => {
      refreshRef.current();
    }, 2000);
    return () => window.clearInterval(iv);
  }, [legacyPolling]);

  const loadDiff = useCallback(() => {
    return diffCtrlRef.current.requestDiff({ explicit: true });
  }, []);

  const runBackup = useCallback(async () => {
    const r = await api('POST', '/api/backup/run', {});
    if (!mountedRef.current) return r;
    if (!r.ok) {
      setStatus({ kind: 'danger', msg: r.data.error || 'The backup could not be started.' });
      return r;
    }
    const res = recordSubmittedJob(trackerRef.current, r.data.job, latestDataRef.current);
    if (!res.stale) {
      setStatus({
        kind: 'info',
        msg: 'Backup started. Files are copied additively and each one is verified on the backup server.',
      });
      setOptimisticTick((t) => t + 1);
    }
    if (legacyRef.current) {
      if (!res.stale) setLegacyRunRequested(true);
      refreshRef.current();
    }
    return r;
  }, []);

  const runImport = useCallback(async (overwrite) => {
    const r = await api('POST', '/api/backup/import', {
      confirm: true,
      overwrite: Boolean(overwrite),
    });
    if (!mountedRef.current) return r;
    if (!r.ok) {
      setStatus({ kind: 'danger', msg: r.data.error || 'The import could not be started.' });
      return r;
    }
    const res = recordSubmittedJob(trackerRef.current, r.data.job, latestDataRef.current);
    if (!res.stale) {
      setStatus({ kind: 'info', msg: 'Import started.' });
      setOptimisticTick((t) => t + 1);
    }
    if (legacyRef.current) {
      if (!res.stale) setLegacyRunRequested(true);
      refreshRef.current();
    }
    return r;
  }, []);

  const dismissReminder = useCallback(async () => {
    const r = await api('POST', '/api/backup/reminder/dismiss', {});
    if (!mountedRef.current) return r;
    if (r.ok) {
      setReminderDismissed(true);
    }
    if (legacyRef.current) {
      refreshRef.current();
    }
    return r;
  }, []);

  const saveSchedule = useCallback(async ({ enabled, hour, minute }) => {
    const r = await api('POST', '/api/backup/schedule', { enabled, hour, minute });
    if (!mountedRef.current) return r;
    if (r.ok && legacyRef.current) {
      refreshRef.current();
    }
    return r;
  }, []);

  const addServer = useCallback(async ({ host, port, user, password }) => {
    const r = await api('POST', '/api/backup/server', { host, port, user, password });
    if (!mountedRef.current) return r;
    if (r.ok) {
      diffCtrlRef.current.applyServerAdded(r.data, latestDataRef.current);
      if (legacyRef.current) {
        refreshRef.current();
      }
    }
    return r;
  }, []);

  const effectiveJob = noBackend
    ? null
    : trackerRef.current.pendingPostJob || data?.job || null;
  const configured = Boolean(!noBackend && data?.configured);
  const reminder = noBackend || reminderDismissed ? null : data?.reminder ?? null;

  let noServerMsg =
    'No backup server is configured yet. Add one on the right: the archive exists in one place only until you do.';
  if (noBackend) {
    noServerMsg =
      backupLive.error &&
      backupLive.error !== 'source_unavailable' &&
      backupLive.error !== 'HTTP 503'
        ? backupLive.error
        : 'The backup service is unavailable.';
  } else if (backupLive.status === 'unavailable' && data === undefined) {
    noServerMsg = backupLive.error || 'The backup service is unavailable.';
  } else if (backupLive.status === 'loading' && data === undefined) {
    noServerMsg = 'Loading...';
  }

  return {
    noBackend,
    noServerMsg,
    configured,
    server: configured ? data?.server ?? null : null,
    lastBackup: noBackend ? null : data?.lastBackup ?? null,
    job: effectiveJob,
    reminder,
    schedule: noBackend ? null : data?.schedule ?? null,
    suggested: noBackend ? null : data?.suggested ?? null,
    status,
    setStatus,
    diff: diffState.diff,
    diffLoading: diffState.diffLoading,
    diffError: diffState.diffError,
    reach: diffState.reach,
    loadDiff,
    runBackup,
    runImport,
    dismissReminder,
    saveSchedule,
    addServer,
  };
}
