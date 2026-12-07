package panel

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func init() {
	registerLiveStream(watchdogHostsStream)
	registerLiveStream(watchdogEventsStream)
	registerLiveStream(watchdogPolicyStream)
	registerLiveStream(watchdogMachineStream)
}

type watchdogEventLogProvider interface {
	WatchdogEventLog(afterEpoch string, afterSeq, throughSeq uint64) (epoch string, events []fleet.WatchdogEvent, expired bool)
}

type watchdogMachineMeta struct {
	Present       bool   `json:"present"`
	ServerVersion string `json:"server_version"`
}

func watchdogObserve(s *server) (observer, *fleet.Observe) {
	ob, ok := s.be.(observer)
	if !ok {
		return nil, nil
	}
	return ob, ob.Observe()
}

func watchdogHostsStream(s *server) liveStream {
	var dayMu sync.Mutex
	var lastDay string
	return liveStream{
		name: "watchdog.hosts",
		dirty: func(_, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventWatchdogHost, fleet.EventMachineRemoved:
				return key, true
			case fleet.EventWatchdogPolicy, fleet.EventWatchdogDay:
				return "*", true
			}
			return "", false
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			ob, o := watchdogObserve(s)
			if o == nil {
				return nil, fleet.ErrUnavailable
			}
			pf := s.loadWatchdogProfile(o)
			now := watchdogNow()
			today := now.In(time.Local).Format("2006-01-02")

			dayMu.Lock()
			rolled := lastDay != "" && lastDay != today
			lastDay = today
			dayMu.Unlock()

			full := keys == nil || rolled
			if !full {
				for _, key := range keys {
					if key == "*" {
						full = true
						break
					}
				}
			}

			out := make(map[string]any)
			if full {
				for _, m := range s.be.Machines() {
					if h, ok := s.projectWatchdogHost(m, pf, ob, now); ok {
						out[m.ID] = h
					}
				}
				return out, nil
			}
			for _, key := range keys {
				if m, ok := s.be.Machine(key); ok {
					if h, keep := s.projectWatchdogHost(m, pf, ob, now); keep {
						out[key] = h
					}
				}
			}
			return out, nil
		},
		metadata: func(rows map[string]liveItem) (any, error) {
			_, o := watchdogObserve(s)
			if o == nil {
				return nil, fleet.ErrUnavailable
			}
			pf := s.loadWatchdogProfile(o)
			hosts := make([]hostState, 0, len(rows))
			for _, row := range rows {
				hosts = append(hosts, row.model.(hostState))
			}
			sort.Slice(hosts, func(i, j int) bool { return hosts[i].Machine < hosts[j].Machine })
			sum, policy := summarizeWatchdogHosts(hosts, pf)
			return wdHostsMeta{Summary: sum, Policy: policy}, nil
		},
	}
}

func parseWatchdogCursor(key string) (string, uint64, bool) {
	epoch, rawSeq, ok := strings.Cut(key, "-")
	if !ok || len(epoch) != 32 || !liveToken(epoch, 32) {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(rawSeq, 10, 64)
	return epoch, seq, err == nil && seq > 0
}

func allowedWatchdogMachines(s *server) map[string]bool {
	allowed := make(map[string]bool)
	for _, m := range s.be.Machines() {
		if m.Role == registry.RoleWorker || m.Role == registry.RoleMonitor {
			allowed[m.ID] = true
		}
	}
	return allowed
}

func filterWatchdogEventLog(evs []fleet.WatchdogEvent, allowed map[string]bool, limit int) []fleet.WatchdogEvent {
	var filtered []fleet.WatchdogEvent
	for _, ev := range evs {
		if allowed[ev.Machine] && ev.ID != "" {
			filtered = append(filtered, ev)
		}
	}
	if limit <= 0 || len(filtered) <= limit {
		return filtered
	}
	// Preserve acceptance order in the returned slice while bounding to the newest limit by Time.
	byTime := append([]fleet.WatchdogEvent(nil), filtered...)
	sort.SliceStable(byTime, func(i, j int) bool { return byTime[i].Time.After(byTime[j].Time) })
	keep := make(map[string]bool, limit)
	for _, ev := range byTime[:limit] {
		keep[ev.ID] = true
	}
	bounded := make([]fleet.WatchdogEvent, 0, limit)
	for _, ev := range filtered {
		if keep[ev.ID] {
			bounded = append(bounded, ev)
		}
	}
	return bounded
}

func marshalWatchdogEventItems(evs []fleet.WatchdogEvent) ([]liveItem, error) {
	items := make([]liveItem, 0, len(evs))
	for _, ev := range evs {
		raw, err := json.Marshal(ev)
		if err != nil {
			return nil, err
		}
		items = append(items, liveItem{Key: ev.ID, Value: raw})
	}
	return items, validateLiveItems(items)
}

func watchdogEventsStream(s *server) liveStream {
	return liveStream{
		name: "watchdog.events",
		dirty: func(_, kind, _ string) (string, bool) {
			return "events", kind == fleet.EventWatchdogEvents
		},
		appendRead: func(_, after string) ([]liveItem, bool, error) {
			_, o := watchdogObserve(s)
			if o == nil {
				return nil, false, fleet.ErrUnavailable
			}
			prov, ok := s.be.(watchdogEventLogProvider)
			if !ok {
				return nil, false, fleet.ErrUnavailable
			}
			allowed := allowedWatchdogMachines(s)
			if after == "" {
				_, evs, _ := prov.WatchdogEventLog("", 0, 0)
				items, err := marshalWatchdogEventItems(filterWatchdogEventLog(evs, allowed, defaultEventLimit))
				return items, false, err
			}
			epoch, seq, valid := parseWatchdogCursor(after)
			if !valid {
				_, evs, _ := prov.WatchdogEventLog("", 0, 0)
				items, err := marshalWatchdogEventItems(filterWatchdogEventLog(evs, allowed, defaultEventLimit))
				return items, true, err
			}
			_, evs, expired := prov.WatchdogEventLog(epoch, seq, 0)
			limit := 0
			if expired {
				limit = defaultEventLimit
			}
			items, err := marshalWatchdogEventItems(filterWatchdogEventLog(evs, allowed, limit))
			return items, expired, err
		},
		appendRange: func(_, after, through string) ([]liveItem, error) {
			_, o := watchdogObserve(s)
			if o == nil {
				return nil, fleet.ErrUnavailable
			}
			prov, ok := s.be.(watchdogEventLogProvider)
			if !ok {
				return nil, fleet.ErrUnavailable
			}
			epoch1, afterSeq, ok1 := parseWatchdogCursor(after)
			epoch2, throughSeq, ok2 := parseWatchdogCursor(through)
			if !ok1 || !ok2 || epoch1 != epoch2 {
				return nil, errLiveHistory
			}
			_, evs, expired := prov.WatchdogEventLog(epoch1, afterSeq, throughSeq)
			if expired {
				return nil, errLiveHistory
			}
			items, err := marshalWatchdogEventItems(filterWatchdogEventLog(evs, allowedWatchdogMachines(s), 0))
			if err != nil {
				return nil, err
			}
			if len(items) == 0 || items[len(items)-1].Key != through {
				return nil, errLiveHistory
			}
			return items, nil
		},
	}
}

func watchdogPolicyStream(s *server) liveStream {
	return liveStream{
		name: "watchdog.policy",
		dirty: func(_, kind, _ string) (string, bool) {
			return "policy", kind == fleet.EventWatchdogPolicy
		},
		load: func(_ string, _ []string) (map[string]any, error) {
			_, o := watchdogObserve(s)
			if o == nil || o.Profile == nil {
				return nil, fleet.ErrUnavailable
			}
			doc, err := buildWatchdogPolicyDoc(o.Profile)
			if err != nil {
				return nil, err
			}
			return map[string]any{"policy": doc}, nil
		},
	}
}

func watchdogMachineStream(s *server) liveStream {
	var dayMu sync.Mutex
	lastDays := make(map[string]string)
	return liveStream{
		name: "watchdog.machine",
		normalize: func(scope string) (string, error) {
			id := strings.TrimSpace(scope)
			if id == "" || len(id) > 160 {
				return "", fleet.ErrBadRequest
			}
			return id, nil
		},
		authorize: func(_ *http.Request, _ string) error {
			if s.be == nil {
				return fleet.ErrUnavailable
			}
			return nil
		},
		dirty: func(scope, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventMachine, fleet.EventMachineRemoved:
				return "machine", key == scope
			case fleet.EventWatchdogHost:
				return "watchdog", key == scope
			case fleet.EventWatchdogPolicy, fleet.EventWatchdogDay:
				return "watchdog", true
			}
			return "", false
		},
		load: func(scope string, keys []string) (map[string]any, error) {
			now := watchdogNow()
			today := now.In(time.Local).Format("2006-01-02")

			dayMu.Lock()
			rolled := lastDays[scope] != "" && lastDays[scope] != today
			lastDays[scope] = today
			dayMu.Unlock()

			wantMachine := keys == nil
			wantWatchdog := keys == nil || rolled
			for _, key := range keys {
				switch key {
				case "machine":
					wantMachine = true
				case "watchdog":
					wantWatchdog = true
				}
			}

			info, ok := s.be.Machine(scope)
			if !ok {
				return map[string]any{}, nil
			}
			if info.PrivateIPs == nil {
				info.PrivateIPs = []string{}
			}
			out := make(map[string]any, 2)
			if wantMachine {
				out["machine"] = info
			}
			if wantWatchdog {
				if wd := s.machineWatchdogStateAt(info, now); wd != nil {
					out["watchdog"] = *wd
				}
			}
			return out, nil
		},
		metadata: func(rows map[string]liveItem) (any, error) {
			_, present := rows["machine"]
			return watchdogMachineMeta{Present: present, ServerVersion: s.serverVersion()}, nil
		},
	}
}
