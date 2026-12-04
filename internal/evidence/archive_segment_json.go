package evidence

import (
	"encoding/json"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
)

// SegmentEntry's count-presence codec must not hide archive wrapper fields via
// promoted MarshalJSON/UnmarshalJSON methods on the embedded entry.
func (s ArchivedSegment) MarshalJSON() ([]byte, error) {
	b, e := json.Marshal(s.SegmentEntry)
	if e != nil {
		return nil, e
	}
	var m map[string]json.RawMessage
	if e = json.Unmarshal(b, &m); e != nil {
		return nil, e
	}
	for k, v := range map[string]any{"session": s.Session, "sessions": s.Sessions, "path": s.Path, "format": s.Format, "logical_id": s.LogicalID, "membership_known": s.MembershipKnown, "counts_known": s.CountsKnown} {
		raw, e := json.Marshal(v)
		if e != nil {
			return nil, e
		}
		m[k] = raw
	}
	return json.Marshal(m)
}
func (s *ArchivedSegment) UnmarshalJSON(b []byte) error {
	var e capture.SegmentEntry
	if err := json.Unmarshal(b, &e); err != nil {
		return err
	}
	var v struct {
		Session         string
		Sessions        []string
		Path            string
		Format          string
		LogicalID       string `json:"logical_id"`
		MembershipKnown bool   `json:"membership_known"`
		CountsKnown     bool   `json:"counts_known"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = ArchivedSegment{SegmentEntry: e, Session: v.Session, Sessions: v.Sessions, Path: v.Path, Format: v.Format, LogicalID: v.LogicalID, MembershipKnown: v.MembershipKnown, CountsKnown: v.CountsKnown}
	return nil
}
