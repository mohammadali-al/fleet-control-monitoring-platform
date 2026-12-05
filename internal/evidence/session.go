package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
)

// Metadata bounds leave space below the channel's existing 4 MiB envelope cap.
// Oversized offers fail as a whole; this protocol version has no pagination.
const (
	MaxManifestBytes        = 3 << 20
	MaxSessionManifests     = 1024
	MaxSessionManifestBytes = 256 << 10
	MaxSessionHashes        = 2048
	MaxSessionIDBytes       = 4096
)

// ErrSessionIncomplete means provenance or required segment bytes are absent.
// It is distinct from a mismatch and never means verification succeeded.
var ErrSessionIncomplete = errors.New("evidence: session provenance incomplete")

func validDigest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func validateSession(m capture.SessionManifest) error {
	if m.SchemaVersion != 1 || m.SessionID == "" || len(m.SessionID) > MaxSessionIDBytes || m.Records < 0 || len(m.SegmentSHA256s) > MaxSessionHashes {
		return errors.New("evidence: invalid session schema, id, count or hash limit")
	}
	h := sha256.New()
	for _, sum := range m.SegmentSHA256s {
		if !validDigest(sum) {
			return errors.New("evidence: invalid session segment digest")
		}
		_, _ = io.WriteString(h, sum)
	}
	if !validDigest(m.SessionRootSHA256) || hex.EncodeToString(h.Sum(nil)) != m.SessionRootSHA256 {
		return errors.New("evidence: session root differs from ordered hashes")
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > MaxSessionManifestBytes {
		return errors.New("evidence: session metadata exceeds byte limit")
	}
	return nil
}

// decodeSessionRecord checks presence before Go's zero-value normalization.
// Unknown commands/counts must not become immutable known-empty/zero metadata.
// T-0100 explicitly writes these fields even for zero-packet/PTY sessions.
func decodeSessionRecord(data []byte) (capture.SessionManifest, error) {
	var m capture.SessionManifest
	if len(data) > MaxSessionManifestBytes {
		return m, errors.New("evidence: session metadata exceeds byte limit")
	}
	var required struct {
		Command *string `json:"command"`
		Records *int    `json:"records"`
		Dropped *uint64 `json:"dropped"`
	}
	if err := json.Unmarshal(data, &required); err != nil {
		return m, err
	}
	if required.Command == nil || required.Records == nil || required.Dropped == nil {
		return m, errors.New("evidence: session metadata requires string command and numeric records/dropped fields")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	return m, validateSession(m)
}

// decodeManifest bounds both the whole body and individual records before
// allocating typed session values. Unknown optional fields remain tolerated.
func decodeManifest(payload []byte) (ManifestMsg, error) {
	var msg ManifestMsg
	if len(payload) > MaxManifestBytes {
		return msg, errors.New("evidence: manifest exceeds byte limit")
	}
	var wire struct {
		Machine  string                 `json:"machine"`
		Segments []capture.SegmentEntry `json:"segments"`
		Sessions json.RawMessage        `json:"sessions"`
		Err      string                 `json:"error"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		return msg, err
	}
	if wire.Err != "" {
		return msg, fmt.Errorf("evidence: agent manifest error: %s", wire.Err)
	}
	msg.Machine, msg.Segments = wire.Machine, wire.Segments
	if len(wire.Sessions) == 0 || bytes.Equal(bytes.TrimSpace(wire.Sessions), []byte("null")) {
		return msg, nil
	}
	dec := json.NewDecoder(bytes.NewReader(wire.Sessions))
	token, err := dec.Token()
	if err != nil || token != json.Delim('[') {
		return msg, errors.New("evidence: sessions must be an array")
	}
	seen := make(map[string]bool)
	for dec.More() {
		if len(msg.Sessions) >= MaxSessionManifests {
			return msg, errors.New("evidence: too many session manifests")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return msg, err
		}
		if len(raw) > MaxSessionManifestBytes {
			return msg, errors.New("evidence: session metadata exceeds byte limit")
		}
		m, err := decodeSessionRecord(raw)
		if err != nil {
			return msg, err
		}
		if seen[m.SessionID] {
			return msg, errors.New("evidence: duplicate session metadata")
		}
		seen[m.SessionID] = true
		msg.Sessions = append(msg.Sessions, m)
	}
	return msg, nil
}

func readSessionFile(path string) (capture.SessionManifest, error) {
	var m capture.SessionManifest
	info, err := os.Lstat(path)
	if err != nil {
		return m, err
	}
	if !info.Mode().IsRegular() {
		return m, errors.New("evidence: session metadata is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return m, err
	}
	if !st.Mode().IsRegular() {
		return m, errors.New("evidence: session metadata is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxSessionManifestBytes+1))
	if err != nil {
		return m, err
	}
	if len(b) > MaxSessionManifestBytes {
		return m, errors.New("evidence: session metadata exceeds byte limit")
	}
	m, err = decodeSessionRecord(b)
	if err != nil {
		return m, err
	}
	if filepath.Base(path) != capture.SessionManifestFilename(m.SessionID) {
		return m, errors.New("evidence: session metadata filename differs from id")
	}
	return m, nil
}

func (a *Agent) sessionManifests() ([]capture.SessionManifest, error) {
	d, err := os.Open(a.cfg.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var out []capture.SessionManifest
	var total int
	for {
		entries, err := d.ReadDir(128)
		if err != nil && err != io.EOF {
			return nil, err
		}
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "session-") || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if len(out) >= MaxSessionManifests {
				return nil, errors.New("evidence: too many session manifests")
			}
			if e.Type()&os.ModeSymlink != 0 {
				return nil, errors.New("evidence: symlink session metadata refused")
			}
			m, err := readSessionFile(filepath.Join(a.cfg.Dir, e.Name()))
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(m)
			total += len(b)
			if total > MaxManifestBytes {
				return nil, errors.New("evidence: session offer exceeds byte limit")
			}
			out = append(out, m)
		}
		if err == io.EOF {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out, nil
}

// StoreSessionManifest atomically retains finalized Tier-0 metadata at machine
// root, independently of segment retention. Replay never rewrites prior bytes;
// conflicts (even command-only changes with the same root) preserve the original.
func (a *Archive) StoreSessionManifest(machine string, m capture.SessionManifest) error {
	if err := validateSession(m); err != nil {
		return err
	}
	dir, err := a.machineDir(machine)
	if err != nil {
		return err
	}
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	old, err := a.SessionManifest(machine, m.SessionID)
	if err == nil {
		before, _ := json.Marshal(old)
		after, _ := json.Marshal(m)
		if bytes.Equal(before, after) {
			return nil
		}
		return fmt.Errorf("evidence: conflicting finalized session metadata for %q", m.SessionID)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := a.CheckIntake(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return capture.WriteSessionManifest(dir, m)
}

// SessionManifest reads retained metadata without opening any packet segment.
func (a *Archive) SessionManifest(machine, sessionID string) (capture.SessionManifest, error) {
	var m capture.SessionManifest
	dir, err := a.machineDir(machine)
	if err != nil {
		return m, err
	}
	if sessionID == "" || len(sessionID) > MaxSessionIDBytes {
		return m, errors.New("evidence: invalid session id")
	}
	m, err = readSessionFile(filepath.Join(dir, capture.SessionManifestFilename(sessionID)))
	if err == nil && m.SessionID != sessionID {
		return m, errors.New("evidence: session metadata id mismatch")
	}
	return m, err
}

// ReconcileSession verifies indexed objects in place, then compares counts and
// root in the retained hash order. Archive timestamp sorting is not capture order.
func (a *Archive) ReconcileSession(machine, sessionID string) error {
	m, err := a.SessionManifest(machine, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: metadata absent", ErrSessionIncomplete)
	}
	if err != nil {
		return err
	}
	segs, err := a.Segments(machine)
	if err != nil {
		return err
	}
	byHash := make(map[string][]ArchivedSegment)
	count := 0
	for _, s := range segs {
		if s.SessionID != sessionID {
			// Legacy packet membership cannot stand in for the missing
			// authoritative per-segment session provenance, even for an
			// offered zero-packet session.
			if (Selector{Session: sessionID}).hasSession(s) {
				if s.SessionID == "" {
					return fmt.Errorf("%w: segment attribution unavailable", ErrSessionIncomplete)
				}
				return errors.New("evidence: contradictory segment session attribution")
			}
			continue
		}
		if len(s.Sessions) != 1 || s.Sessions[0] != sessionID {
			return errors.New("evidence: indexed session attribution mismatch")
		}
		byHash[s.SHA256] = append(byHash[s.SHA256], s)
		count++
	}
	ordered := make([]capture.SegmentEntry, 0, len(m.SegmentSHA256s))
	var records int
	var dropped uint64
	for _, sum := range m.SegmentSHA256s {
		matches := byHash[sum]
		if len(matches) == 0 {
			if count < len(m.SegmentSHA256s) {
				return fmt.Errorf("%w: required hash absent", ErrSessionIncomplete)
			}
			return errors.New("evidence: archived session hashes differ")
		}
		s := matches[0]
		byHash[sum] = matches[1:]
		// Require the canonical indexed archive path; never trust an arbitrary
		// path from a corrupt manifest when opening objects for verification.
		if !safeComponent(s.Session) || !safeComponent(s.File) || s.Path != s.Session+"/"+s.File {
			return errors.New("evidence: unsafe indexed archive path")
		}
		if s.Records < 0 || s.Bytes < 0 || s.Records > int(^uint(0)>>1)-records || s.Dropped > ^uint64(0)-dropped {
			return errors.New("evidence: invalid or overflowing session counts")
		}
		records += s.Records
		dropped += s.Dropped
		f, err := a.OpenSegment(machine, s)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: segment bytes absent", ErrSessionIncomplete)
		}
		if err != nil {
			return err
		}
		h := sha256.New()
		n, readErr := io.Copy(h, f)
		closeErr := f.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n != s.Bytes || hex.EncodeToString(h.Sum(nil)) != sum {
			return errors.New("evidence: archived session segment bytes differ")
		}
		ordered = append(ordered, s.SegmentEntry)
	}
	if count != len(ordered) {
		return errors.New("evidence: extra archived session segments")
	}
	return capture.ReconcileSessionEntries(m, ordered)
}
