package evidence

import (
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
)

const (
	maxExportCacheEntries  = 1024
	maxExportCacheBytes    = 4 << 20
	maxSectionCommentBytes = 60 << 10
)

type commandKey struct{ machine, session string }
type commandEntry struct {
	key     commandKey
	command *string
	bytes   int
}

// commandCache is owned by a single export. It caches missing metadata too;
// both entry count and retained string bytes are bounded for broad selections.
type commandCache struct {
	load    func(string, string) (capture.SessionManifest, error)
	entries map[commandKey]*list.Element
	lru     list.List
	bytes   int
}

func newCommandCache(a *Archive) *commandCache {
	return &commandCache{load: a.SessionManifest, entries: make(map[commandKey]*list.Element)}
}

func (c *commandCache) get(machine, session string) (*string, error) {
	if session == "" {
		return nil, nil
	}
	key := commandKey{machine, session}
	if el := c.entries[key]; el != nil {
		c.lru.MoveToFront(el)
		return el.Value.(commandEntry).command, nil
	}
	m, err := c.load(machine, session)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var command *string
	if err == nil {
		// Keep only command text, not the whole manifest (and its hash list)
		// alive through a pointer into an escaped struct.
		text := m.Command
		command = &text
	}
	size := len(machine) + len(session)
	if command != nil {
		size += len(*command)
	}
	if size > maxExportCacheBytes {
		return nil, errors.New("evidence: export metadata exceeds cache byte limit")
	}
	for len(c.entries) >= maxExportCacheEntries || c.bytes+size > maxExportCacheBytes {
		el := c.lru.Back()
		old := el.Value.(commandEntry)
		delete(c.entries, old.key)
		c.bytes -= old.bytes
		c.lru.Remove(el)
	}
	c.entries[key] = c.lru.PushFront(commandEntry{key, command, size})
	c.bytes += size
	return command, nil
}

type pcapSession struct {
	Machine   string  `json:"machine"`
	SessionID string  `json:"session_id"`
	Command   *string `json:"command,omitempty"`
}

// sectionComment performs a bounded index-only preflight before packet writes.
// A broad selector lists candidate segment memberships, not an assertion that
// every listed session has packets inside the exact time range. Legacy unknown
// membership is explicit. No packets are decoded to construct this comment.
func (a *Archive) sectionComment(sel Selector) (string, error) {
	machines := []string{sel.Machine}
	if sel.Machine == "" {
		var err error
		machines, err = a.Machines()
		if err != nil {
			return "", err
		}
	}
	comment := struct {
		SessionID          string        `json:"session_id,omitempty"`
		MembershipBasis    string        `json:"membership_basis"`
		MembershipComplete bool          `json:"membership_complete"`
		CommandsOmitted    bool          `json:"commands_omitted,omitempty"`
		Sessions           []pcapSession `json:"sessions"`
	}{SessionID: sel.Session, MembershipBasis: "segment_index_candidates", MembershipComplete: true, Sessions: []pcapSession{}}
	cache := newCommandCache(a)
	seen := make(map[commandKey]bool)
	// This lower bound lets us reject huge ID sets without accumulating
	// unbounded metadata, including when JSON escaping expands identifiers.
	idBytes := 0
	commandBytes := 0
	add := func(machine, id string) error {
		if id == "" || id == UnattributedSession {
			comment.MembershipComplete = false
			return nil
		}
		key := commandKey{machine, id}
		if seen[key] {
			return nil
		}
		encoded, _ := json.Marshal(pcapSession{Machine: machine, SessionID: id})
		idBytes += len(encoded) + 1
		if idBytes > maxSectionCommentBytes {
			return errors.New("evidence: session IDs exceed pcapng SHB comment limit")
		}
		seen[key] = true
		var command *string
		if !comment.CommandsOmitted {
			var err error
			command, err = cache.get(machine, id)
			if err != nil {
				return err
			}
			withCommand, _ := json.Marshal(pcapSession{machine, id, command})
			commandBytes += len(withCommand) - len(encoded)
			// Bound retained commands throughout preflight, not just the final
			// serialized comment. IDs always win over optional commands.
			if idBytes+commandBytes > maxSectionCommentBytes {
				comment.CommandsOmitted = true
				for i := range comment.Sessions {
					comment.Sessions[i].Command = nil
				}
				command = nil
			}
		}
		comment.Sessions = append(comment.Sessions, pcapSession{machine, id, command})
		return nil
	}
	for _, machine := range machines {
		if sel.Session != "" {
			// An explicit machine/session must identify even a zero-packet or
			// unavailable capture. Without a machine, include known metadata.
			if sel.Machine != "" {
				if err := add(machine, sel.Session); err != nil {
					return "", err
				}
			} else if _, err := a.SessionManifest(machine, sel.Session); err == nil {
				if err := add(machine, sel.Session); err != nil {
					return "", err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		segs, err := a.Segments(machine)
		if err != nil {
			return "", err
		}
		for _, seg := range segs {
			if !sel.overlaps(seg) || !sel.hasSession(seg) {
				continue
			}
			if len(seg.Sessions) == 0 {
				comment.MembershipComplete = false
				id := seg.SessionID
				if id == "" {
					id = seg.Session
				}
				if sel.Session == "" || id == sel.Session {
					if err := add(machine, id); err != nil {
						return "", err
					}
				}
				continue
			}
			for _, id := range seg.Sessions {
				if sel.Session == "" || id == sel.Session {
					if err := add(machine, id); err != nil {
						return "", err
					}
				}
			}
			if seg.SessionID == "" {
				comment.MembershipComplete = false
			}
		}
	}
	sort.Slice(comment.Sessions, func(i, j int) bool {
		x, y := comment.Sessions[i], comment.Sessions[j]
		if x.Machine != y.Machine {
			return x.Machine < y.Machine
		}
		return x.SessionID < y.SessionID
	})
	b, err := json.Marshal(comment)
	if err != nil {
		return "", err
	}
	if len(b) > maxSectionCommentBytes {
		comment.CommandsOmitted = true
		for i := range comment.Sessions {
			comment.Sessions[i].Command = nil
		}
		b, err = json.Marshal(comment)
		if err != nil {
			return "", err
		}
	}
	if len(b) > maxSectionCommentBytes {
		return "", fmt.Errorf("evidence: session IDs exceed pcapng SHB comment limit (%d bytes)", len(b))
	}
	return string(b), nil
}
