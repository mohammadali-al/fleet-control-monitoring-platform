import { useCallback, useContext, useMemo } from 'react';
import { api } from '../lib/api';
import { useEvents } from '../lib/events';
import { LiveStateContext, useLiveState } from '../lib/liveState';
import { deriveViewStatus, reconcileTopic, registerPlanningAdapters } from '../lib/livePlanning';

registerPlanningAdapters();

const EMPTY_LIST = [];
const selectManeuvers = (d) => d.maneuvers;
const selectRuns = (d) => d.runs;
const selectMonitorConfig = (d) => ({
  jobs: Array.isArray(d.jobs) ? d.jobs : EMPTY_LIST,
  agents: Array.isArray(d.agents) ? d.agents : EMPTY_LIST,
  legacy: Boolean(d.legacy),
});

/**
 * Live-data hook for Projects, per-project Tests, the system-wide single
 * active-test lock, Maneuver references, and Monitor jobs.
 */
export function useProjects() {
  const store = useContext(LiveStateContext);
  const projectsView = useLiveState('projects');
  const maneuversView = useLiveState('maneuver.definitions', undefined, { select: selectManeuvers });
  const runsView = useLiveState('maneuver.runs', undefined, { select: selectRuns });
  const monitorConfigView = useLiveState('monitor.config', undefined, { select: selectMonitorConfig });

  const projects = projectsView.data?.projects ?? EMPTY_LIST;
  const active = projectsView.data?.active ?? null;
  const maneuvers = maneuversView.data ?? EMPTY_LIST;
  const runs = runsView.data ?? EMPTY_LIST;
  const monitorJobs = monitorConfigView.data?.jobs ?? EMPTY_LIST;
  const monitorAgents = monitorConfigView.data?.agents ?? EMPTY_LIST;
  const isLegacyProjects = Boolean(projectsView.data?.legacy);

  const { noBackend, error, loading } = useMemo(
    () => deriveViewStatus(projectsView, 'projects'),
    [projectsView]
  );

  // On legacy servers without the projects live stream, a maneuver transition
  // reconciles the projects topic alone instead of refetching all four datasets.
  const handleLegacyEvent = useCallback(
    (msg) => {
      if (!isLegacyProjects) return;
      if (!msg || msg.type !== 'maneuver' || !msg.maneuver) return;
      if (['running', 'completed', 'aborted', 'stopped'].includes(msg.maneuver.state)) {
        projectsView.refresh();
      }
    },
    [isLegacyProjects, projectsView.refresh]
  );

  useEvents(handleLegacyEvent);

  const refresh = useCallback(
    () =>
      Promise.all([
        projectsView.refresh(),
        maneuversView.refresh(),
        runsView.refresh(),
        monitorConfigView.refresh(),
      ]),
    [projectsView.refresh, maneuversView.refresh, runsView.refresh, monitorConfigView.refresh]
  );

  const createProject = useCallback(
    async (payload) => {
      const r = await api('POST', '/api/projects', payload);
      if (r.ok) {
        const saved = r.data?.project;
        await reconcileTopic(store, 'projects', projectsView.refresh, (data) =>
          Boolean(saved?.id && data?.projects?.some((p) => p.id === saved.id && p.updated_at === saved.updated_at))
        );
      }
      return r;
    },
    [store, projectsView.refresh]
  );

  const updateProject = useCallback(
    async (id, payload) => {
      const r = await api('PUT', `/api/projects/${encodeURIComponent(id)}`, payload);
      if (r.ok) {
        const saved = r.data?.project;
        await reconcileTopic(store, 'projects', projectsView.refresh, (data) =>
          Boolean(saved?.id && data?.projects?.some((p) => p.id === saved.id && p.updated_at === saved.updated_at))
        );
      }
      return r;
    },
    [store, projectsView.refresh]
  );

  const deleteProject = useCallback(
    async (id) => {
      const r = await api('DELETE', `/api/projects/${encodeURIComponent(id)}`, {});
      if (r.ok) {
        await reconcileTopic(store, 'projects', projectsView.refresh, (data) =>
          Boolean(data?.projects && !data.projects.some((p) => p.id === id))
        );
      }
      return r;
    },
    [store, projectsView.refresh]
  );

  const createTest = useCallback(
    async (projectId, payload) => {
      const r = await api('POST', `/api/projects/${encodeURIComponent(projectId)}/tests`, payload);
      if (r.ok) {
        const saved = r.data?.test;
        await reconcileTopic(store, 'projects', projectsView.refresh, (data) => {
          const proj = data?.projects?.find((p) => p.id === projectId);
          return Boolean(saved?.id && proj?.tests?.some((t) => t.id === saved.id));
        });
      }
      return r;
    },
    [store, projectsView.refresh]
  );

  const deleteTest = useCallback(
    async (projectId, testId) => {
      const r = await api(
        'DELETE',
        `/api/projects/${encodeURIComponent(projectId)}/tests/${encodeURIComponent(testId)}`,
        {}
      );
      if (r.ok) {
        await reconcileTopic(store, 'projects', projectsView.refresh, (data) => {
          const proj = data?.projects?.find((p) => p.id === projectId);
          return Boolean(proj && !proj.tests?.some((t) => t.id === testId));
        });
      }
      return r;
    },
    [store, projectsView.refresh]
  );

  const startTest = useCallback(
    async (projectId, testId, payload) => {
      const r = await api(
        'POST',
        `/api/projects/${encodeURIComponent(projectId)}/tests/${encodeURIComponent(testId)}/start`,
        payload
      );
      const tasks = [
        reconcileTopic(
          store,
          'projects',
          projectsView.refresh,
          r.ok
            ? (data) => {
                const proj = data?.projects?.find((p) => p.id === projectId);
                const test = proj?.tests?.find((t) => t.id === testId);
                return Boolean(test && test.updated_at === r.data?.test?.updated_at);
              }
            : undefined
        ),
      ];
      if (r.ok && r.data?.run?.run_id) {
        const run = r.data.run;
        tasks.push(
          reconcileTopic(store, 'maneuver.runs', runsView.refresh, (data) =>
            Boolean(data?.runs?.some((item) => item.run_id === run.run_id))
          )
        );
      }
      if (r.ok && (payload?.create_monitor || r.data?.test?.monitor?.mode === 'created')) {
        const jobId = r.data?.test?.monitor?.job_id;
        tasks.push(
          reconcileTopic(store, 'monitor.config', monitorConfigView.refresh, (data) =>
            Boolean(!jobId || data?.jobs?.some((j) => j.id === jobId))
          )
        );
      }
      await Promise.all(tasks);
      return r;
    },
    [store, projectsView.refresh, runsView.refresh, monitorConfigView.refresh]
  );

  const stopTest = useCallback(
    async (projectId, testId, payload = {}) => {
      const r = await api(
        'POST',
        `/api/projects/${encodeURIComponent(projectId)}/tests/${encodeURIComponent(testId)}/stop`,
        payload
      );
      const tasks = [
        reconcileTopic(
          store,
          'projects',
          projectsView.refresh,
          r.ok
            ? (data) => {
                const proj = data?.projects?.find((p) => p.id === projectId);
                const test = proj?.tests?.find((t) => t.id === testId);
                return Boolean(test && test.updated_at === r.data?.test?.updated_at && !data.active);
              }
            : undefined
        ),
      ];
      if (r.ok && r.data?.run?.run_id) {
        const run = r.data.run;
        tasks.push(
          reconcileTopic(store, 'maneuver.runs', runsView.refresh, (data) =>
            Boolean(data?.runs?.some((item) => item.run_id === run.run_id && item.updated_at === run.updated_at))
          )
        );
      }
      await Promise.all(tasks);
      return r;
    },
    [store, projectsView.refresh, runsView.refresh]
  );

  return {
    projects,
    active,
    maneuvers,
    runs,
    monitorJobs,
    monitorAgents,
    noBackend,
    error,
    loading,
    refresh,
    createProject,
    updateProject,
    deleteProject,
    createTest,
    deleteTest,
    startTest,
    stopTest,
  };
}
