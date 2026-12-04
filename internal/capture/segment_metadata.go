package capture

import (
	"bytes"
	"encoding/json"
)

// Alias avoids recursion and preserves required-vs-unknown legacy count presence.
type segmentJSON SegmentEntry

func (e *SegmentEntry) UnmarshalJSON(b []byte) error {
	var v segmentJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*e = SegmentEntry(v)
	r, rok := raw["records"]
	d, dok := raw["dropped"]
	e.RecordsKnown = rok && !bytes.Equal(bytes.TrimSpace(r), []byte("null"))
	e.DroppedKnown = dok && !bytes.Equal(bytes.TrimSpace(d), []byte("null"))
	return nil
}
func (e SegmentEntry) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(segmentJSON(e))
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	if !e.RecordsKnown && e.Records == 0 {
		delete(raw, "records")
	}
	if !e.DroppedKnown && e.Dropped == 0 {
		delete(raw, "dropped")
	}
	return json.Marshal(raw)
}
