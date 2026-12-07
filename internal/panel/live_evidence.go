package panel

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func init() {
	registerLiveStream(evidenceSyncStream)
	registerLiveStream(evidenceSessionsStream)
	registerLiveStream(evidenceManifestStream)
}

func evidenceOperator(*http.Request, string) error { return nil }

func evidenceObserve(s *server) (observer, *fleet.Observe) {
	ob, ok := s.be.(observer)
	if !ok {
		return nil, nil
	}
	return ob, ob.Observe()
}

func evidenceSafeComponent(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsAny(s, "/\\\x00")
}

type evSyncDisk struct {
	State       string  `json:"state"`
	UsedPercent float64 `json:"used_percent"`
	WarnAt      int     `json:"warn_at"`
	PauseAt     int     `json:"pause_at"`
}

type evSyncMeta struct {
	Disk evSyncDisk `json:"disk"`
}

type evManifestSegment struct {
	File         string    `json:"file"`
	Session      string    `json:"session"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Bytes        int64     `json:"bytes"`
	Records      int       `json:"records"`
	RecordsKnown bool      `json:"records_known"`
	Dropped      uint64    `json:"dropped"`
	SHA256       string    `json:"sha256"`
}

type evMachineCache struct {
	segs         []evidence.ArchivedSegment
	segErr       error
	archived     int
	bytes        int64
	baseSessions map[string]*evSession
}

// evidenceIndex shares archive metadata reads, command metadata, and worker
// connection state across evidence.sync, evidence.manifest, and all scopes of
// evidence.sessions on a server instance.
type evidenceIndex struct {
	mu          sync.Mutex
	sub         *fleet.DirtySubscription
	initialized bool
	machines    map[string]*evMachineCache
	cmds        map[string]fleet.Command
	online      map[string]bool
}

type evidenceIndexEntry struct {
	id  uint64
	ref weak.Pointer[evidenceIndex]
}

var (
	evidenceIndexMu  sync.Mutex
	evidenceIndexSeq uint64
	evidenceIndexMap = map[uintptr]evidenceIndexEntry{}
)

func getEvidenceIndex(s *server) *evidenceIndex {
	if s == nil {
		return newEvidenceIndex(nil)
	}
	key := reflect.ValueOf(s).Pointer()
	evidenceIndexMu.Lock()
	defer evidenceIndexMu.Unlock()
	if entry, ok := evidenceIndexMap[key]; ok {
		if idx := entry.ref.Value(); idx != nil {
			return idx
		}
	}
	evidenceIndexSeq++
	id := evidenceIndexSeq
	idx := newEvidenceIndex(s)
	evidenceIndexMap[key] = evidenceIndexEntry{id: id, ref: weak.Make(idx)}
	runtime.AddCleanup(s, func(target struct {
		key uintptr
		id  uint64
	}) {
		evidenceIndexMu.Lock()
		if cur, ok := evidenceIndexMap[target.key]; ok && cur.id == target.id {
			delete(evidenceIndexMap, target.key)
		}
		evidenceIndexMu.Unlock()
	}, struct {
		key uintptr
		id  uint64
	}{key: key, id: id})
	return idx
}

func newEvidenceIndex(s *server) *evidenceIndex {
	idx := &evidenceIndex{
		machines: make(map[string]*evMachineCache),
		cmds:     make(map[string]fleet.Command),
		online:   make(map[string]bool),
	}
	if _, isObs := s.be.(observer); isObs {
		if bus := s.be.Bus(); bus != nil {
			sub := bus.SubscribeDirty(func(kind, key string) (string, bool) {
				switch kind {
				case fleet.EventArchiveChanged:
					machine, _, _ := strings.Cut(key, "\x00")
					if machine != "" {
						return "arch:" + machine, true
					}
					return "arch:*", true
				case fleet.EventCommandMeta:
					if key != "" {
						return "cmd:" + key, true
					}
				case fleet.EventMachineConnection:
					if key != "" {
						return "conn:" + key, true
					}
				case fleet.EventMachineRemoved:
					if key != "" {
						return "rem:" + key, true
					}
				}
				return "", false
			})
			idx.sub = sub
			runtime.AddCleanup(idx, func(d *fleet.DirtySubscription) {
				d.Close()
			}, sub)
		}
	}
	return idx
}

func (idx *evidenceIndex) sync(s *server, arch *evidence.Archive) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	var dirtyKeys []string
	var overflow bool
	if idx.sub != nil {
		dirtyKeys, overflow = idx.sub.Take()
	}

	if !idx.initialized || overflow {
		archMachines, err := arch.Machines()
		if err != nil {
			return err
		}
		cmds := make(map[string]fleet.Command)
		for _, c := range s.be.Commands() {
			cmds[c.Session] = c
		}
		online := make(map[string]bool)
		for _, m := range s.be.Machines() {
			online[m.ID] = m.State == fleet.StateOnline
		}
		machines := make(map[string]*evMachineCache, len(archMachines))
		for _, machine := range archMachines {
			machines[machine] = idx.loadMachineArchive(s, arch, machine)
		}
		idx.machines = machines
		idx.cmds = cmds
		idx.online = online
		idx.initialized = true
		return nil
	}

	if len(dirtyKeys) == 0 {
		return nil
	}

	archAll := false
	archMachines := make(map[string]bool)
	type cmdRef struct{ machine, session string }
	var cmdRefs []cmdRef
	connMachines := make(map[string]bool)
	remMachines := make(map[string]bool)

	for _, dk := range dirtyKeys {
		switch {
		case dk == "arch:*":
			archAll = true
		case strings.HasPrefix(dk, "arch:"):
			archMachines[strings.TrimPrefix(dk, "arch:")] = true
		case strings.HasPrefix(dk, "cmd:"):
			m, sess, ok := strings.Cut(strings.TrimPrefix(dk, "cmd:"), "/")
			if ok && sess != "" {
				cmdRefs = append(cmdRefs, cmdRef{machine: m, session: sess})
			}
		case strings.HasPrefix(dk, "conn:"):
			connMachines[strings.TrimPrefix(dk, "conn:")] = true
		case strings.HasPrefix(dk, "rem:"):
			remMachines[strings.TrimPrefix(dk, "rem:")] = true
		}
	}

	if archAll {
		list, err := arch.Machines()
		if err != nil {
			return err
		}
		for _, machine := range list {
			archMachines[machine] = true
		}
	}

	if len(archMachines) > 0 {
		cmds := make(map[string]fleet.Command)
		for _, c := range s.be.Commands() {
			cmds[c.Session] = c
		}
		idx.cmds = cmds
		for machine := range archMachines {
			idx.machines[machine] = idx.loadMachineArchive(s, arch, machine)
			if m, ok := s.be.Machine(machine); ok {
				idx.online[machine] = m.State == fleet.StateOnline
			}
		}
	}

	var affectedCmds []string
	for _, ref := range cmdRefs {
		md := idx.machines[ref.machine]
		if md == nil || md.baseSessions[ref.session] == nil {
			continue
		}
		affectedCmds = append(affectedCmds, ref.session)
	}
	if len(affectedCmds) > 4 {
		cmds := make(map[string]fleet.Command)
		for _, c := range s.be.Commands() {
			cmds[c.Session] = c
		}
		idx.cmds = cmds
	} else {
		for _, sessID := range affectedCmds {
			if c, _, ok := s.be.Command(sessID); ok {
				idx.cmds[sessID] = c
			} else {
				delete(idx.cmds, sessID)
			}
		}
	}

	for machine := range connMachines {
		if m, ok := s.be.Machine(machine); ok {
			idx.online[machine] = m.State == fleet.StateOnline
		} else {
			delete(idx.online, machine)
		}
	}
	for machine := range remMachines {
		delete(idx.online, machine)
	}
	return nil
}

func (idx *evidenceIndex) loadMachineArchive(s *server, arch *evidence.Archive, machine string) *evMachineCache {
	segs, err := arch.Segments(machine)
	if err != nil {
		s.log.Warn("evidence: list segments", "component", "panel", "machine", machine, "err", err)
		return &evMachineCache{segErr: err, baseSessions: map[string]*evSession{}}
	}
	mc := &evMachineCache{
		segs:         segs,
		archived:     len(segs),
		baseSessions: make(map[string]*evSession),
	}
	for _, seg := range segs {
		mc.bytes += seg.Bytes
		ids := seg.Sessions
		if len(ids) == 0 {
			ids = []string{seg.Session}
		}
		counts, known := segmentSessionPackets(arch, machine, seg, ids)
		shared := len(ids) > 1
		for _, id := range ids {
			e := mc.baseSessions[id]
			if e == nil {
				e = &evSession{
					Session:      id,
					Machine:      machine,
					Started:      seg.StartTime,
					Ended:        seg.EndTime,
					PacketsKnown: true,
					DroppedKnown: true,
				}
				mc.baseSessions[id] = e
			}
			if seg.StartTime.Before(e.Started) {
				e.Started = seg.StartTime
			}
			if seg.EndTime.After(e.Ended) {
				e.Ended = seg.EndTime
			}
			e.Segments++
			if known {
				e.Packets += counts[id]
				e.Dropped += seg.Dropped
			} else {
				e.PacketsKnown = false
				e.DroppedKnown = false
			}
			if shared {
				e.Shared = true
			}
		}
	}
	return mc
}

func (idx *evidenceIndex) buildSessionLocked(machine string, base *evSession) evSession {
	row := *base
	row.Online = idx.online[machine]
	if c, ok := idx.cmds[base.Session]; ok {
		row.Kind, row.Command, row.User = c.Mode, c.Command, c.User
	}
	return row
}

func (idx *evidenceIndex) syncTotalsLocked(machine string) (archived int, bytes int64) {
	if mc := idx.machines[machine]; mc != nil && mc.segErr == nil {
		return mc.archived, mc.bytes
	}
	return 0, 0
}

func evidenceSyncStream(s *server) liveStream {
	idx := getEvidenceIndex(s)
	return liveStream{
		name: "evidence.sync",
		dirty: func(_ string, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventEvidenceSync, fleet.EventMachineConnection, fleet.EventMachineRemoved:
				if key != "" {
					return key, true
				}
			case fleet.EventArchiveChanged:
				machine, _, _ := strings.Cut(key, "\x00")
				if machine != "" {
					return machine, true
				}
			case fleet.EventArchiveDisk:
				return "*disk", true
			}
			return "", false
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			ob, o := evidenceObserve(s)
			if o == nil || o.Archive == nil {
				return nil, fleet.ErrUnavailable
			}
			if err := idx.sync(s, o.Archive); err != nil {
				return nil, err
			}
			statuses := ob.SyncStatuses()
			buildRow := func(m fleet.MachineInfo) evSyncRow {
				row := evSyncRow{
					Machine: m.ID,
					State:   m.State,
					Sync:    fleet.SyncStatus{Machine: m.ID, State: "idle"},
				}
				if st, ok := statuses[m.ID]; ok {
					row.Sync = st
				}
				row.Archived, row.Bytes = idx.syncTotalsLocked(m.ID)
				return row
			}

			out := make(map[string]any)
			if keys == nil {
				machines := s.be.Machines()
				idx.mu.Lock()
				for _, m := range machines {
					if m.Role != registry.RoleWorker || m.Removed {
						continue
					}
					out[m.ID] = buildRow(m)
				}
				idx.mu.Unlock()
				return out, nil
			}
			seen := make(map[string]bool, len(keys))
			var want []string
			for _, key := range keys {
				if key == "*disk" || seen[key] {
					continue
				}
				seen[key] = true
				want = append(want, key)
			}
			if len(want) == 0 {
				return out, nil
			}
			fetched := make(map[string]fleet.MachineInfo, len(want))
			for _, key := range want {
				if m, ok := s.be.Machine(key); ok && m.Role == registry.RoleWorker && !m.Removed {
					fetched[key] = m
				}
			}
			idx.mu.Lock()
			for _, key := range want {
				if m, ok := fetched[key]; ok {
					out[key] = buildRow(m)
				}
			}
			idx.mu.Unlock()
			return out, nil
		},
		metadata: func(_ map[string]liveItem) (any, error) {
			_, o := evidenceObserve(s)
			if o == nil || o.Archive == nil {
				return nil, fleet.ErrUnavailable
			}
			st, use := o.Archive.Guard()
			return evSyncMeta{
				Disk: evSyncDisk{
					State:       st.String(),
					UsedPercent: use,
					WarnAt:      evidence.DefaultWarnPercent,
					PauseAt:     evidence.DefaultPausePercent,
				},
			}, nil
		},
	}
}

func normalizeEvidenceSessionsScope(scope string) (string, error) {
	if len(scope) > 160 {
		return "", fleet.ErrBadRequest
	}
	if scope == "" {
		return "", nil
	}
	vals, err := url.ParseQuery(scope)
	if err != nil {
		return "", fleet.ErrBadRequest
	}
	for key, v := range vals {
		if len(v) != 1 || (key != "q" && key != "machine" && key != "kind") {
			return "", fleet.ErrBadRequest
		}
	}
	q := strings.ToLower(strings.TrimSpace(vals.Get("q")))
	machine := vals.Get("machine")
	kind := vals.Get("kind")
	out := make(url.Values)
	if kind != "" {
		out.Set("kind", kind)
	}
	if machine != "" {
		out.Set("machine", machine)
	}
	if q != "" {
		out.Set("q", q)
	}
	norm := out.Encode()
	if len(norm) > 160 {
		return "", fleet.ErrBadRequest
	}
	return norm, nil
}

func parseEvidenceSessionsScope(scope string) (machine, kind, q string) {
	if scope == "" {
		return "", "", ""
	}
	vals, err := url.ParseQuery(scope)
	if err != nil {
		return "", "", ""
	}
	return vals.Get("machine"), vals.Get("kind"), vals.Get("q")
}

func matchesEvidenceSession(row evSession, wantMachine, wantKind, wantQ string) bool {
	if wantMachine != "" && row.Machine != wantMachine {
		return false
	}
	if wantKind != "" && row.Kind != wantKind {
		return false
	}
	if wantQ != "" && !strings.Contains(strings.ToLower(row.Session+" "+row.Machine+" "+row.Command), wantQ) {
		return false
	}
	return true
}

func evidenceSessionsStream(s *server) liveStream {
	idx := getEvidenceIndex(s)
	return liveStream{
		name:      "evidence.sessions",
		normalize: normalizeEvidenceSessionsScope,
		authorize: evidenceOperator,
		dirty: func(scope, kind, key string) (string, bool) {
			wantMachine, _, _ := parseEvidenceSessionsScope(scope)
			switch kind {
			case fleet.EventArchiveChanged:
				machine, session, _ := strings.Cut(key, "\x00")
				if machine == "" {
					return "*", true
				}
				if wantMachine != "" && wantMachine != machine {
					return "", false
				}
				if session != "" {
					return machine + "/" + session, true
				}
				return "*", true
			case fleet.EventCommandMeta:
				machine, _, ok := strings.Cut(key, "/")
				if !ok || key == "" {
					return "", false
				}
				if wantMachine != "" && wantMachine != machine {
					return "", false
				}
				return key, true
			case fleet.EventMachineConnection, fleet.EventMachineRemoved:
				if key == "" {
					return "", false
				}
				if wantMachine != "" && wantMachine != key {
					return "", false
				}
				return "conn:" + key, true
			}
			return "", false
		},
		load: func(scope string, keys []string) (map[string]any, error) {
			_, o := evidenceObserve(s)
			if o == nil || o.Archive == nil {
				return nil, fleet.ErrUnavailable
			}
			if err := idx.sync(s, o.Archive); err != nil {
				return nil, err
			}
			wantMachine, wantKind, wantQ := parseEvidenceSessionsScope(scope)
			out := make(map[string]any)

			idx.mu.Lock()
			defer idx.mu.Unlock()

			if keys == nil {
				for machine, mc := range idx.machines {
					if mc.segErr != nil || (wantMachine != "" && wantMachine != machine) {
						continue
					}
					for id, base := range mc.baseSessions {
						row := idx.buildSessionLocked(machine, base)
						if matchesEvidenceSession(row, wantMachine, wantKind, wantQ) {
							out[machine+"/"+id] = row
						}
					}
				}
				return out, nil
			}

			seen := make(map[string]bool, len(keys))
			for _, key := range keys {
				if seen[key] {
					continue
				}
				seen[key] = true
				if machine, ok := strings.CutPrefix(key, "conn:"); ok {
					mc := idx.machines[machine]
					if mc == nil || mc.segErr != nil || (wantMachine != "" && wantMachine != machine) {
						continue
					}
					for id, base := range mc.baseSessions {
						row := idx.buildSessionLocked(machine, base)
						if matchesEvidenceSession(row, wantMachine, wantKind, wantQ) {
							out[machine+"/"+id] = row
						}
					}
					continue
				}
				machine, sessID, ok := strings.Cut(key, "/")
				if !ok || (wantMachine != "" && wantMachine != machine) {
					continue
				}
				mc := idx.machines[machine]
				if mc == nil || mc.segErr != nil {
					continue
				}
				base := mc.baseSessions[sessID]
				if base == nil {
					continue
				}
				row := idx.buildSessionLocked(machine, base)
				if matchesEvidenceSession(row, wantMachine, wantKind, wantQ) {
					out[key] = row
				}
			}
			return out, nil
		},
	}
}

func evidenceManifestStream(s *server) liveStream {
	idx := getEvidenceIndex(s)
	return liveStream{
		name: "evidence.manifest",
		normalize: func(scope string) (string, error) {
			machine := strings.TrimSpace(scope)
			if machine == "" || len(machine) > 160 || !evidenceSafeComponent(machine) {
				return "", fleet.ErrBadRequest
			}
			return machine, nil
		},
		authorize: func(_ *http.Request, scope string) error {
			_, o := evidenceObserve(s)
			if o == nil || o.Archive == nil {
				return nil
			}
			if info, err := os.Stat(filepath.Join(o.Archive.Root(), scope)); err == nil && info.IsDir() {
				if _, segErr := o.Archive.Segments(scope); segErr != nil {
					return fleet.ErrUnknown
				}
				return nil
			}
			if _, ok := s.be.Machine(scope); ok {
				return nil
			}
			return fleet.ErrUnknown
		},
		dirty: func(scope, kind, key string) (string, bool) {
			if kind == fleet.EventArchiveChanged {
				machine, _, _ := strings.Cut(key, "\x00")
				if machine == "" || machine == scope {
					return "*", true
				}
			}
			return "", false
		},
		load: func(scope string, _ []string) (map[string]any, error) {
			_, o := evidenceObserve(s)
			if o == nil || o.Archive == nil {
				return nil, fleet.ErrUnavailable
			}
			if err := idx.sync(s, o.Archive); err != nil {
				return nil, err
			}
			idx.mu.Lock()
			mc := idx.machines[scope]
			var segs []evidence.ArchivedSegment
			var segErr error
			if mc != nil {
				segs = mc.segs
				segErr = mc.segErr
			}
			idx.mu.Unlock()

			if segErr != nil {
				return nil, segErr
			}
			out := make(map[string]any, len(segs))
			for _, sg := range segs {
				out[sg.File] = evManifestSegment{
					File:         sg.File,
					Session:      sg.Session,
					Start:        sg.StartTime,
					End:          sg.EndTime,
					Bytes:        sg.Bytes,
					Records:      sg.Records,
					RecordsKnown: sg.Format != "legacy",
					Dropped:      sg.Dropped,
					SHA256:       sg.SHA256,
				}
			}
			return out, nil
		},
	}
}
