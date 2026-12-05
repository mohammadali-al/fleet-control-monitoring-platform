package capture

import (
	"encoding/json"
	"testing"
)

func TestLegacySegmentCountPresence(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		known     bool
	}{{"omitted", `{"file":"seg.ndjson"}`, false}, {"null", `{"file":"seg.ndjson","records":null,"dropped":null}`, false}, {"explicit zero", `{"file":"seg.ndjson","records":0,"dropped":0}`, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var e SegmentEntry
			if err := json.Unmarshal([]byte(tc.raw), &e); err != nil {
				t.Fatal(err)
			}
			if e.RecordsKnown != tc.known || e.DroppedKnown != tc.known {
				t.Fatal("count presence lost", e)
			}
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			json.Unmarshal(raw, &fields)
			_, rok := fields["records"]
			_, dok := fields["dropped"]
			if rok != tc.known || dok != tc.known {
				t.Fatal("unknown counts fabricated", string(raw))
			}
		})
	}
}
