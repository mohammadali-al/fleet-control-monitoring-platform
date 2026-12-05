package capture

import (
	"fmt"
	"slices"
)

// SessionManifestFilename returns the same fixed-length hashed key used by
// WriteSessionManifest. Session IDs are never interpolated into paths.
func SessionManifestFilename(sessionID string) string { return sessionManifestName(sessionID) }

// ReconcileSessionEntries compares metadata against already byte-verified
// entries in authoritative capture order. It does not read packets or files;
// callers with non-flat storage must verify each indexed object themselves.
// A partial/pruned set is never accepted as complete.
func ReconcileSessionEntries(m SessionManifest, entries []SegmentEntry) error {
	rebuilt := m
	rebuilt.setSegments(entries)
	if m.Records != rebuilt.Records || m.Dropped != rebuilt.Dropped ||
		!slices.Equal(m.SegmentSHA256s, rebuilt.SegmentSHA256s) || m.SessionRootSHA256 != rebuilt.SessionRootSHA256 {
		return fmt.Errorf("capture: session %s segment counts, ordered hashes or root differ", m.SessionID)
	}
	return nil
}
