package panel

import (
	"sort"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/project"
)

func init() {
	registerLiveStream(projectLiveStream)
	registerLiveStream(maneuverDefsLiveStream)
	registerLiveStream(maneuverRunsLiveStream)
	registerLiveStream(baselineLiveStream)
}

type liveProject struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	CreatedBy   string            `json:"created_by,omitempty"`
	UpdatedBy   string            `json:"updated_by,omitempty"`
}

func liveProjectFrom(p project.Project) liveProject {
	return liveProject{
		ID:          p.ID,
		Name:        p.Name,
		Description: p.Description,
		Metadata:    p.Metadata,
		CreatedAt:   p.CreatedAt,
		UpdatedAt:   p.UpdatedAt,
		CreatedBy:   p.CreatedBy,
		UpdatedBy:   p.UpdatedBy,
	}
}

type projectsMeta struct {
	Active *project.ActiveTestLock `json:"active"`
}

func projectLiveStream(s *server) liveStream {
	_, _ = s.projectStore()
	return liveStream{
		name: "projects",
		dirty: func(_, kind, key string) (string, bool) {
			return key, kind == fleet.EventProject && key != ""
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			st, err := s.projectStore()
			if err != nil {
				return nil, err
			}
			cut := st.SnapshotCut(keys)
			out := make(map[string]any, len(cut.Projects)+len(cut.Tests))
			for _, p := range cut.Projects {
				out["p:"+p.ID] = liveProjectFrom(p)
				if keys == nil {
					for _, t := range p.Tests {
						out["t:"+p.ID+":"+t.ID] = t
					}
				}
			}
			for _, t := range cut.Tests {
				out["t:"+t.ProjectID+":"+t.ID] = t
			}
			return out, nil
		},
		metadata: func(rows map[string]liveItem) (any, error) {
			keys := make([]string, 0)
			for k := range rows {
				if strings.HasPrefix(k, "t:") {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			var lock *project.ActiveTestLock
			for _, k := range keys {
				t, ok := rows[k].model.(project.Test)
				if !ok || t.Status != project.StatusRunning {
					continue
				}
				projName := t.ProjectID
				if prow, ok := rows["p:"+t.ProjectID]; ok {
					if lp, ok := prow.model.(liveProject); ok && lp.Name != "" {
						projName = lp.Name
					}
				}
				acq := t.CreatedAt
				if t.StartedAt != nil {
					acq = *t.StartedAt
				}
				lock = &project.ActiveTestLock{
					ProjectID:     t.ProjectID,
					ProjectName:   projName,
					TestID:        t.ID,
					TestName:      t.Name,
					ManeuverID:    t.ManeuverID,
					ManeuverRunID: t.ManeuverRunID,
					MonitorJobID:  t.Monitor.JobID,
					StartedBy:     t.StartedBy,
					AcquiredAt:    acq,
				}
				break
			}
			return projectsMeta{Active: lock}, nil
		},
	}
}

func maneuverDefsLiveStream(s *server) liveStream {
	_, _ = s.maneuverStore()
	return liveStream{
		name: "maneuver.definitions",
		dirty: func(_, kind, key string) (string, bool) {
			return key, kind == eventManeuverDef && key != ""
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			st, err := s.maneuverStore()
			if err != nil {
				return nil, err
			}
			out := make(map[string]any)
			if keys == nil {
				for _, m := range st.List() {
					out[m.ID] = m
				}
				return out, nil
			}
			for _, key := range keys {
				if m, ok := st.Get(key); ok {
					out[key] = m
				}
			}
			return out, nil
		},
	}
}

type maneuverRunsMeta struct {
	Order []string `json:"order"`
}

func maneuverRunsLiveStream(s *server) liveStream {
	return liveStream{
		name: "maneuver.runs",
		dirty: func(_, kind, key string) (string, bool) {
			return key, kind == fleet.EventManeuverRun && key != ""
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			mr, ok := s.be.(maneuverRunner)
			if !ok {
				return map[string]any{}, nil
			}
			out := make(map[string]any)
			if keys == nil {
				for _, r := range mr.ManeuverRuns() {
					out[r.RunID] = r
				}
				return out, nil
			}
			for _, key := range keys {
				if r, ok := mr.ManeuverRun(key); ok {
					out[key] = r
				}
			}
			return out, nil
		},
		metadata: func(rows map[string]liveItem) (any, error) {
			mr, ok := s.be.(maneuverRunner)
			if !ok {
				return maneuverRunsMeta{Order: []string{}}, nil
			}
			order := make([]string, 0, len(rows))
			for _, r := range mr.ManeuverRuns() {
				if _, exists := rows[r.RunID]; exists {
					order = append(order, r.RunID)
				}
			}
			return maneuverRunsMeta{Order: order}, nil
		},
	}
}

func baselineLiveStream(s *server) liveStream {
	_, _ = s.baselineStore()
	return liveStream{
		name: "baseline.items",
		dirty: func(_, kind, key string) (string, bool) {
			return key, kind == eventBaselineItem && key != ""
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			st, err := s.baselineStore()
			if err != nil {
				return nil, err
			}
			out := make(map[string]any)
			if keys == nil {
				for _, it := range st.List() {
					out[it.ID] = it
				}
				return out, nil
			}
			for _, key := range keys {
				if it, ok := st.Get(key); ok {
					out[key] = it
				}
			}
			return out, nil
		},
	}
}
