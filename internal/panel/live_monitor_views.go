package panel

import (
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func init() {
	registerLiveStream(monitorConfigStream)
	registerLiveStream(monitorOverlayStream)
}

func monitorConfigStream(s *server) liveStream {
	return liveStream{
		name: "monitor.config",
		dirty: func(_, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventMonitorJobs:
				return "config", true
			case fleet.EventMachine, fleet.EventMachineRemoved:
				return "agent:" + key, true
			}
			return "", false
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			o := monitorObserve(s)
			if o == nil || o.Jobs == nil {
				return nil, fleet.ErrUnavailable
			}
			if keys == nil {
				return map[string]any{"config": s.monitorConfig(o.Jobs)}, nil
			}
			for _, key := range keys {
				agent, isAgent := strings.CutPrefix(key, "agent:")
				if !isAgent {
					return map[string]any{"config": s.monitorConfig(o.Jobs)}, nil
				}
				machine, found := s.be.Machine(agent)
				if !found || machine.Role == registry.RoleMonitor {
					return map[string]any{"config": s.monitorConfig(o.Jobs)}, nil
				}
			}
			return nil, nil
		},
	}
}

const (
	monitorOverlayBinSize = 5 * time.Second
	monitorOverlayBins    = maxWindowSec / int(monitorOverlayBinSize/time.Second)
)

type monitorOverlayBin struct {
	monInterval
	Sessions map[string]*int `json:"sessions,omitempty"`
}

type monitorOverlayKey struct{ machine, session string }

type monitorOverlayCache struct {
	start  time.Time
	counts evidence.MonitorCounts
}

func monitorOverlayStream(s *server) liveStream {
	var lastEnd time.Time
	var lastCommands []monCommand
	cache := make(map[monitorOverlayKey]monitorOverlayCache)
	return liveStream{
		name: "monitor.overlays",
		dirty: func(_, kind, key string) (string, bool) {
			switch kind {
			case fleet.EventExec:
				return "command:" + key, true
			case fleet.EventArchiveChanged:
				return "archive:" + key, true
			}
			return "", false
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			o := monitorObserve(s)
			if o == nil {
				return nil, fleet.ErrUnavailable
			}
			now := time.Now().UTC()
			end := now.Truncate(monitorOverlayBinSize).Add(monitorOverlayBinSize)
			start := end.Add(-maxWindowSec * time.Second)
			commands := monitorOverlayCommands(s.be.Commands(), now.Add(-maxWindowSec*time.Second))
			dirty := false
			for _, key := range keys {
				if raw, ok := strings.CutPrefix(key, "archive:"); ok {
					machine, session, _ := strings.Cut(raw, "\x00")
					for id := range cache {
						if id.machine == machine && (session == "" || id.session == session) {
							delete(cache, id)
							dirty = true
						}
					}
				}
			}
			if keys != nil && !dirty && end.Equal(lastEnd) && reflect.DeepEqual(lastCommands, commands) {
				return nil, nil
			}
			lastEnd, lastCommands = end, commands
			out := make(map[string]any)
			bins := make([]monitorOverlayBin, monitorOverlayBins)
			for i := range bins {
				from := start.Add(time.Duration(i) * monitorOverlayBinSize)
				bins[i] = monitorOverlayBin{monInterval: monInterval{Start: from, End: from.Add(monitorOverlayBinSize), PacketsKnown: true}}
			}
			nextCache := make(map[monitorOverlayKey]monitorOverlayCache)
			segments := make(map[string][]evidence.ArchivedSegment)
			for _, cmd := range commands {
				id := monitorOverlayKey{cmd.Machine, cmd.Session}
				if o.Archive != nil {
					state, ok := cache[id]
					if !ok {
						segs := monitorArchiveSegments(o.Archive, segments, cmd.Machine)
						state = monitorOverlayCache{start, o.Archive.MonitorPacketCounts(cmd.Machine, cmd.Session, segs, start, monitorOverlayBinSize, len(bins))}
					} else if shift := int(start.Sub(state.start) / monitorOverlayBinSize); shift > 0 {
						if shift > len(bins) {
							shift = len(bins)
						}
						segs := monitorArchiveSegments(o.Archive, segments, cmd.Machine)
						newBins := o.Archive.MonitorPacketCounts(cmd.Machine, cmd.Session, segs, end.Add(-time.Duration(shift)*monitorOverlayBinSize), monitorOverlayBinSize, shift)
						state = monitorOverlayCache{start, evidence.MonitorCounts{
							Archived: newBins.Archived, Total: newBins.Total,
							Bins: append(append([]evidence.MonitorCount(nil), state.counts.Bins[shift:]...), newBins.Bins...),
						}}
					}
					nextCache[id] = state
					if counts := state.counts; counts.Archived {
						cmd.Packets = counts.Total
						for i, b := range counts.Bins {
							if bins[i].Sessions == nil {
								bins[i].Sessions = make(map[string]*int)
							}
							var n *int
							if b.Known {
								n = &b.Packets
							}
							bins[i].Sessions[cmd.Session] = n
							bins[i].Packets += b.Packets
							bins[i].PacketsKnown = bins[i].PacketsKnown && b.Known
						}
					}
				}
				out["cmd:"+cmd.Session] = cmd
			}
			cache = nextCache
			for _, bin := range bins {
				out["bin:"+strconv.FormatInt(bin.Start.Unix(), 10)] = bin
			}
			return out, nil
		},
	}
}

func monitorArchiveSegments(archive *evidence.Archive, cache map[string][]evidence.ArchivedSegment, machine string) []evidence.ArchivedSegment {
	segs, ok := cache[machine]
	if !ok {
		segs, _ = archive.Segments(machine)
		cache[machine] = segs
	}
	return segs
}

func monitorOverlayCommands(all []fleet.Command, since time.Time) []monCommand {
	var out []monCommand
	for _, c := range all {
		if c.Mode == "pty" || c.Started == nil || c.Finished != nil && c.Finished.Before(since) {
			continue
		}
		out = append(out, monCommand{
			Session: c.Session, Machine: c.Machine, Command: c.Command, User: c.User, Mode: c.Mode,
			Shot: c.Shot, Start: *c.Started, End: c.Finished,
		})
	}
	return out
}
