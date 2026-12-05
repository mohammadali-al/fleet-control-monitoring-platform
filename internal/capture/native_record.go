package capture

import (
	"fmt"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

// NativeRecord maps native typed evidence directly; JSON omitempty cannot erase zeros.
func NativeRecord(r Record) (f.Record, error) {
	t, e := f.FromTime(r.Timestamp)
	if e != nil {
		return f.Record{}, e
	}
	hash, e := f.ParseDigest(r.PayloadSHA256)
	if e != nil {
		return f.Record{}, e
	}
	p := map[string]uint64{ProtoTCP: 1, ProtoUDP: 2, ProtoICMP: 3}[r.Protocol]
	status := map[string]uint64{PayloadFull: 1, PayloadTrimmed: 2}[r.PayloadStatus]
	if p == 0 || status == 0 || r.PayloadBytesFull < 0 {
		return f.Record{}, fmt.Errorf("capture: invalid native record")
	}
	var src any
	if r.SrcIPUsed != "" {
		src = f.Address(r.SrcIPUsed)
	}
	head := r.PayloadHead
	if head == nil {
		head = []byte{}
	}
	fields, e := f.NewFields(map[uint32]any{1: r.SessionID, 2: t, 3: p, 4: f.Endpoint(r.Src), 5: f.Endpoint(r.Dst), 6: f.Flags(r.Protocol, r.Flags), 10: status, 11: uint64(r.PayloadBytesFull), 12: hash, 13: head, 14: src, 15: r.ManeuverID, 16: r.RunID, 17: r.ItemID, 18: int64(r.Replica)})
	if e != nil {
		return f.Record{}, e
	}
	if p == 1 {
		if e = fields.Set(7, r.Seq); e != nil {
			return f.Record{}, e
		}
		_ = fields.Set(8, r.Ack)
		_ = fields.Set(9, r.Window)
	}
	out := f.Record{Fields: fields}
	return out, f.ValidateRecord(out, false)
}
