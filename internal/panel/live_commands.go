package panel

import (
	"net/http"
	"sort"
	"strings"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

const commandOutputBatch = 8

type commandOutputBackend interface {
	LiveCommandOutput(sessions, keys []string) map[string]any
	LiveCommandPreviews(ids []string) map[string][]fleet.CommandOutputRecord
}

func init() {
	registerLiveStream(commandListStream)
	registerLiveStream(commandOutputStream)
}

// Like the existing Commands API, the authenticated operator has access to
// fleet-wide command status and one-shot output. Shell attachment still
// performs its own owner check.
func commandOperator(*http.Request, string) error { return nil }

func commandListStream(s *server) liveStream {
	type row struct {
		fleet.Command
		Preview []fleet.CommandOutputRecord `json:"output_preview,omitempty"`
	}
	return liveStream{
		name: "commands.list",
		normalize: func(scope string) (string, error) {
			switch scope {
			case exec.ModeOneShot, "pty.active":
				return scope, nil
			default:
				return "", fleet.ErrBadRequest
			}
		},
		authorize: commandOperator,
		dirty: func(scope, kind, key string) (string, bool) {
			if scope == exec.ModeOneShot {
				return key, kind == fleet.CommandOneShotDirty
			}
			return key, kind == fleet.CommandPTYDirty
		},
		load: func(scope string, keys []string) (map[string]any, error) {
			mode := exec.ModeOneShot
			active := scope == "pty.active"
			if active {
				mode = exec.ModePTY
			}
			selected := make(map[string]bool, len(keys))
			for _, key := range keys {
				selected[key] = true
			}
			result := make(map[string]any)
			var ids []string
			for _, c := range commandRows(s.be.Commands(), mode, active) {
				if keys == nil || selected[c.Session] {
					result[c.Session] = row{Command: c}
					ids = append(ids, c.Session)
				}
			}
			if output, ok := s.be.(commandOutputBackend); ok && !active && len(ids) != 0 {
				for id, preview := range output.LiveCommandPreviews(ids) {
					r := result[id].(row)
					r.Preview = preview
					result[id] = r
				}
			}
			return result, nil
		},
	}
}

// A scope takes a bounded set of sessions. The projection revision and ETag
// identify a consistent vector of the per-session byte heads. Updates carry
// only changed slots and heads; a lost revision can use the usual live replay
// or a paged, consistent cut of the same records.
func commandOutputStream(s *server) liveStream {
	return liveStream{
		name:      "commands.output",
		normalize: normalizeCommandOutputScope,
		authorize: commandOperator,
		dirty: func(scope, kind, key string) (string, bool) {
			id, _, _ := strings.Cut(key, ":")
			return key, kind == fleet.CommandOutputDirty && strings.Contains(","+scope+",", ","+id+",")
		},
		load: func(scope string, keys []string) (map[string]any, error) {
			output, ok := s.be.(commandOutputBackend)
			if !ok {
				return nil, fleet.ErrUnavailable
			}
			return output.LiveCommandOutput(strings.Split(scope, ","), keys), nil
		},
	}
}

func normalizeCommandOutputScope(scope string) (string, error) {
	ids := strings.Split(scope, ",")
	if len(ids) > commandOutputBatch {
		return "", fleet.ErrBadRequest
	}
	sort.Strings(ids)
	for i, id := range ids {
		if !exec.ValidSessionID(id) || (i > 0 && id == ids[i-1]) {
			return "", fleet.ErrBadRequest
		}
	}
	return strings.Join(ids, ","), nil
}

// Limit expensive output recovery independently of list snapshots. Each
// request uses the normal T-0133 snapshot, pagination and session fencing.
var commandOutputRecovery = make(chan struct{}, 2)

func (s *server) snapshotLiveTopic(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("stream") == "commands.output" {
		select {
		case commandOutputRecovery <- struct{}{}:
			defer func() { <-commandOutputRecovery }()
		case <-r.Context().Done():
			return
		}
	}
	s.liveSnapshot(w, r)
}
