package capture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// SessionManifest is durable Tier-0 metadata, retained independently of raw
// segments. Agent times are UTC; null server fields mean correlation is unknown.
type SessionManifest struct {
	SchemaVersion     int        `json:"schema_version"`
	SessionID         string     `json:"session_id"`
	ManeuverID        string     `json:"maneuver_id"`
	RunID             string     `json:"run_id"`
	ItemID            string     `json:"item_id"`
	Replica           int        `json:"replica"`
	Command           string     `json:"command"`
	User              string     `json:"user"`
	Host              string     `json:"host"`
	Mode              string     `json:"mode"`
	AgentStartTime    time.Time  `json:"agent_start_time"`
	AgentEndTime      time.Time  `json:"agent_end_time"`
	ServerTime        *time.Time `json:"server_time"`
	ClockOffsetNS     *int64     `json:"clock_offset_ns"`
	Records           int        `json:"records"`
	Dropped           uint64     `json:"dropped"`
	SegmentSHA256s    []string   `json:"segment_sha256s"`
	SessionRootSHA256 string     `json:"session_root_sha256"`
	AgentSignature    *string    `json:"agent_signature"` // reserved; signing is not implemented
}

func buildSessionManifest(id string, meta SessionMeta, end time.Time, entries []SegmentEntry) SessionManifest {
	m := SessionManifest{
		SchemaVersion:  1,
		SessionID:      id,
		ManeuverID:     meta.ManeuverID,
		RunID:          meta.RunID,
		ItemID:         meta.ItemID,
		Replica:        meta.Replica,
		Command:        meta.Command,
		User:           meta.User,
		Host:           meta.Host,
		Mode:           meta.Mode,
		AgentStartTime: meta.StartTime.UTC(),
		AgentEndTime:   end.UTC(),
	}
	m.setSegments(entries)
	return m
}

// setSegments preserves manifest (capture) order, excluding other sessions and
// legacy entries with unknown session IDs. The root is SHA-256 of concatenated
// lowercase hexadecimal segment SHA-256 strings (64 ASCII bytes per segment,
// no separator). An empty session uses SHA-256 of the empty string.
func (m *SessionManifest) setSegments(entries []SegmentEntry) {
	m.Records, m.Dropped = 0, 0
	m.SegmentSHA256s = make([]string, 0)
	h := sha256.New()
	for _, e := range entries {
		if e.SessionID != m.SessionID {
			continue
		}
		m.Records += e.Records
		m.Dropped += e.Dropped
		m.SegmentSHA256s = append(m.SegmentSHA256s, e.SHA256)
		_, _ = io.WriteString(h, e.SHA256)
	}
	m.SessionRootSHA256 = hex.EncodeToString(h.Sum(nil))
}

// sessionManifestName uses the SHA-256 of the session ID as a safe, fixed-length
// key. Each record sits beside manifest.json; independent files avoid lost
// updates when concurrent sessions finish in the same machine directory.
func sessionManifestName(id string) string {
	key := sha256.Sum256([]byte(id))
	return fmt.Sprintf("session-%x.json", key)
}

// WriteSessionManifest atomically persists a record in an existing machine
// directory, syncing both file content and the directory entry before success.
// Rewriting one session never removes another session's durable metadata.
func WriteSessionManifest(dir string, m SessionManifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("capture: encode session manifest: %w", err)
	}
	f, err := os.CreateTemp(dir, ".session-*.tmp")
	if err != nil {
		return fmt.Errorf("capture: session manifest temp: %w", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o640); err != nil {
		return fmt.Errorf("capture: session manifest permissions: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("capture: write session manifest: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("capture: sync session manifest: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("capture: close session manifest: %w", err)
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, sessionManifestName(m.SessionID))); err != nil {
		return fmt.Errorf("capture: replace session manifest: %w", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("capture: open session manifest directory: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("capture: sync session manifest directory: %w", err)
	}
	return nil
}

// LoadSessionManifest loads a completed session's retained metadata. It does
// not require its raw segments to still exist.
func LoadSessionManifest(dir, sessionID string) (SessionManifest, error) {
	var m SessionManifest
	data, err := os.ReadFile(filepath.Join(dir, sessionManifestName(sessionID)))
	if err != nil {
		return m, fmt.Errorf("capture: read session manifest: %w", err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("capture: parse session manifest: %w", err)
	}
	if m.SessionID != sessionID {
		return m, fmt.Errorf("capture: session manifest ID %q != requested %q", m.SessionID, sessionID)
	}
	return m, nil
}

// RebuildSessionManifest retains command/clock metadata from m and rebuilds its
// segment-derived counts, ordered hashes and root. Entries must be supplied in
// capture order (normally Manifest.Entries). Each selected segment is rehashed
// from disk and checked against its index; missing or changed bytes are errors.
// Command/user/host metadata cannot be recovered from packet segments alone.
func RebuildSessionManifest(dir string, m SessionManifest, entries []SegmentEntry) (SessionManifest, error) {
	verified := make([]SegmentEntry, 0)
	for _, e := range entries {
		if e.SessionID != m.SessionID {
			continue
		}
		if e.File == "" || e.File == "." || filepath.Base(e.File) != e.File {
			return m, fmt.Errorf("capture: invalid segment filename %q", e.File)
		}
		f, err := os.Open(filepath.Join(dir, e.File))
		if err != nil {
			return m, fmt.Errorf("capture: rebuild session segment %s: %w", e.File, err)
		}
		h := sha256.New()
		n, readErr := io.Copy(h, f)
		closeErr := f.Close()
		if readErr != nil {
			return m, fmt.Errorf("capture: hash session segment %s: %w", e.File, readErr)
		}
		if closeErr != nil {
			return m, fmt.Errorf("capture: close session segment %s: %w", e.File, closeErr)
		}
		actual := hex.EncodeToString(h.Sum(nil))
		if n != e.Bytes || actual != e.SHA256 {
			return m, fmt.Errorf("capture: session segment %s differs from segment manifest", e.File)
		}
		e.SHA256 = actual
		verified = append(verified, e)
	}
	m.setSegments(verified)
	return m, nil
}

// ReconcileSessionManifest validates retained segment metadata against the
// segments currently on disk. It never silently accepts a partial/pruned set.
func ReconcileSessionManifest(dir string, m SessionManifest, entries []SegmentEntry) error {
	rebuilt, err := RebuildSessionManifest(dir, m, entries)
	if err != nil {
		return err
	}
	if m.Records != rebuilt.Records || m.Dropped != rebuilt.Dropped ||
		!slices.Equal(m.SegmentSHA256s, rebuilt.SegmentSHA256s) || m.SessionRootSHA256 != rebuilt.SessionRootSHA256 {
		return fmt.Errorf("capture: session %s segment counts, ordered hashes or root differ", m.SessionID)
	}
	return nil
}
