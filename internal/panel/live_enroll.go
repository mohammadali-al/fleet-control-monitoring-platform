package panel

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"sync"
	"weak"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/enroll"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

const (
	eventEnrollToken  = "enroll_token"
	enrollScopeHeader = "X-Live-Scope"
)

func init() {
	registerLiveStream(enrollMachinesLiveStream)
	registerLiveStream(enrollTokenLiveStream)
}

type enrollMachinesMeta struct {
	Enabled bool `json:"enabled"`
}

type enrollTokenStatus struct {
	State     string `json:"state"`
	MachineID string `json:"machine_id,omitempty"`
}

var (
	enrollHookMu  sync.Mutex
	enrollHookSeq uint64
	enrollHooked  = map[uintptr]struct {
		id  uint64
		svc map[*enroll.Service]struct{}
	}{}
)

func (s *server) enrollService() *enroll.Service {
	if s == nil || s.be == nil {
		return nil
	}
	var svc *enroll.Service
	if ep, ok := s.be.(interface{ EnrollService() any }); ok {
		svc, _ = ep.EnrollService().(*enroll.Service)
	} else if ep, ok := s.be.(interface{ EnrollService() *enroll.Service }); ok {
		svc = ep.EnrollService()
	}
	if svc == nil {
		return nil
	}
	skey := reflect.ValueOf(s).Pointer()
	enrollHookMu.Lock()
	entry := enrollHooked[skey]
	if entry.svc == nil {
		enrollHookSeq++
		entry.id = enrollHookSeq
		entry.svc = make(map[*enroll.Service]struct{})
		enrollHooked[skey] = entry
		id := entry.id
		runtime.AddCleanup(s, func(target struct {
			key uintptr
			id  uint64
		}) {
			enrollHookMu.Lock()
			if cur, ok := enrollHooked[target.key]; ok && cur.id == target.id {
				delete(enrollHooked, target.key)
			}
			enrollHookMu.Unlock()
		}, struct {
			key uintptr
			id  uint64
		}{key: skey, id: id})
	}
	_, seen := entry.svc[svc]
	if !seen {
		entry.svc[svc] = struct{}{}
	}
	enrollHookMu.Unlock()
	if !seen {
		ws := weak.Make(s)
		svc.OnTokenRelease(func(handle string) {
			srv := ws.Value()
			if srv == nil || srv.streams == nil {
				return
			}
			srv.streams.releaseEnrollTokenHandle(handle)
		})
	}
	return svc
}

func (h *liveRegistry) releaseEnrollTokenHandle(handle string) {
	h.mu.Lock()
	for key, p := range h.scopes {
		if key.stream == "enroll.token" && key.scope == handle && p.refs == 0 {
			h.evict(p)
		}
	}
	for id, cut := range h.cuts {
		if cut.key.stream == "enroll.token" && cut.key.scope == handle {
			delete(h.cuts, id)
		}
	}
	h.mu.Unlock()
}

func enrollMachinesLiveStream(s *server) liveStream {
	return liveStream{
		name: "enroll.machines",
		dirty: func(_, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventMachine, fleet.EventMachineRemoved, fleet.EventMachineConnection:
				if key == "" {
					return "*", true
				}
				return key, true
			}
			return "", false
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			svc := s.enrollService()
			if svc == nil {
				return map[string]any{}, nil
			}
			rows := make(map[string]any)
			full := keys == nil
			if !full {
				for _, k := range keys {
					if k == "*" {
						full = true
						break
					}
				}
			}
			if full {
				for _, m := range svc.Machines() {
					rows[m.ID] = m
				}
				return rows, nil
			}
			for _, key := range keys {
				if m, ok := svc.Machine(key); ok {
					rows[key] = m
				}
			}
			return rows, nil
		},
		metadata: func(_ map[string]liveItem) (any, error) {
			return enrollMachinesMeta{Enabled: s.enrollService() != nil}, nil
		},
	}
}

func enrollTokenLiveStream(s *server) liveStream {
	return liveStream{
		name: "enroll.token",
		normalize: func(scope string) (string, error) {
			if !liveToken(scope, 160) {
				return "", fleet.ErrBadRequest
			}
			return scope, nil
		},
		authorize: func(r *http.Request, scope string) error {
			svc := s.enrollService()
			if svc == nil {
				return fleet.ErrUnavailable
			}
			if !svc.AuthorizeToken(scope, operatorFrom(r)) {
				return fleet.ErrForbidden
			}
			return nil
		},
		dirty: func(scope, kind, key string) (string, bool) {
			return "status", kind == eventEnrollToken && key == scope
		},
		load: func(scope string, _ []string) (map[string]any, error) {
			svc := s.enrollService()
			if svc == nil {
				return nil, fleet.ErrUnavailable
			}
			state, machineID, ok := svc.TokenStatusByHandle(scope)
			if !ok {
				return nil, fleet.ErrForbidden
			}
			return map[string]any{
				"status": enrollTokenStatus{State: state, MachineID: machineID},
			}, nil
		},
	}
}

func (s *server) liveEnrollTokenSnapshot(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > 2048 || len(q) != 0 {
		writeLiveError(w, http.StatusBadRequest, "invalid_query")
		return
	}
	handle := r.Header.Get(enrollScopeHeader)
	if handle == "" {
		writeLiveError(w, http.StatusBadRequest, "scope_unavailable")
		return
	}
	reg := s.streams
	source, key, status := reg.resolve(r, "enroll.token", handle)
	if status != http.StatusOK {
		writeLiveError(w, status, "scope_unavailable")
		return
	}
	session := liveSession(r)
	w.Header().Set("X-Live-Session", session)
	p, release, err := reg.acquire(source, key)
	if err != nil {
		writeLiveError(w, http.StatusServiceUnavailable, "stream_busy")
		return
	}
	defer release()
	cut, unchanged, err := p.snapshot(r.Header.Get("If-None-Match"), "")
	switch {
	case errors.Is(err, errLiveHistory):
		writeLiveError(w, http.StatusGone, "history_expired")
		return
	case err != nil:
		writeLiveError(w, http.StatusServiceUnavailable, "source_unavailable")
		return
	}
	w.Header().Set("ETag", cut.etag())
	if unchanged {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, cut.page("", 0))
}
