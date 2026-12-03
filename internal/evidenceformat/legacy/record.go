package legacy

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"time"

	fev "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

var recordIDs = map[string]uint32{"session_id": 1, "timestamp": 2, "protocol": 3, "src": 4, "dst": 5, "flags": 6, "seq": 7, "ack": 8, "window": 9, "payload_status": 10, "payload_bytes_full": 11, "payload_sha256": 12, "payload_head": 13, "src_ip_used": 14, "maneuver_id": 15, "run_id": 16, "item_id": 17, "replica": 18}

func enumText(f fev.Fields, id, escape uint32, s string, values map[string]uint64) error {
	n, ok := values[s]
	if !ok {
		n = 254
		if e := set(f, escape, s); e != nil {
			return e
		}
	}
	return set(f, id, n)
}
func timestamp(b []byte) (fev.Timestamp, error) {
	t, e := decodeAs[time.Time](b)
	if e != nil {
		return fev.Timestamp{}, e
	}
	return fev.FromTime(t)
}
func FromLegacyDTO(dto any) (fev.Record, error) {
	b, e := json.Marshal(dto)
	if e != nil {
		return fev.Record{}, e
	}
	return ParseRecord(b)
}
func ParseRecord(b []byte) (fev.Record, error) {
	m, e := object(b)
	if e != nil {
		return fev.Record{}, e
	}
	f := fev.Fields{}
	unknown := DTO{}
	lexemes := map[uint32]string{}
	protocol := ""
	if b, ok := m["protocol"]; ok && !isNull(b) {
		protocol, e = decodeAs[string](b)
		if e != nil {
			return fev.Record{}, e
		}
	}
	for name, b := range m {
		id, ok := recordIDs[name]
		if !ok {
			unknown[name] = b
			continue
		}
		if isNull(b) {
			if e = set(f, id, nil); e != nil {
				return fev.Record{}, e
			}
			continue
		}
		var value any
		switch id {
		case 2:
			value, e = timestamp(b)
			if e == nil {
				lexemes[id] = string(b)
			}
		case 3:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				e = enumText(f, 3, 20, s, map[string]uint64{"TCP": 1, "UDP": 2, "ICMP": 3})
			}
			if e != nil {
				return fev.Record{}, e
			}
			continue
		case 4, 5:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				value = fev.Endpoint(s)
			}
		case 6:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				value = fev.Flags(protocol, s)
			}
		case 7, 8, 9, 11:
			value, e = number(b, false)
		case 10:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				e = enumText(f, 10, 21, s, map[string]uint64{"full": 1, "trimmed": 2})
			}
			if e != nil {
				return fev.Record{}, e
			}
			continue
		case 12:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				var d fev.Digest
				d, e = fev.ParseDigest(s)
				value = d[:]
				lexemes[id] = string(b)
			}
		case 13:
			value, e = decodeAs[[]byte](b)
		case 14:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				value = fev.Address(s)
			}
		case 18:
			value, e = number(b, true)
		default:
			value, e = decodeAs[string](b)
		}
		if e != nil {
			return fev.Record{}, e
		}
		if e = set(f, id, value); e != nil {
			return fev.Record{}, e
		}
	}
	if e = extras(f, 22, unknown); e != nil {
		return fev.Record{}, e
	}
	if len(lexemes) > 0 {
		if e = f.Set(24, lexemes); e != nil {
			return fev.Record{}, e
		}
	}
	r := fev.Record{Fields: f}
	return r, fev.ValidateRecord(r, true)
}

type RecordIterator struct {
	ctx   context.Context
	r     *bufio.Reader
	rows  uint64
	limit uint64
}

func NewRecordIterator(ctx context.Context, r io.Reader, maxRows uint64) (*RecordIterator, error) {
	if ctx == nil || r == nil {
		return nil, fev.Corrupt
	}
	if maxRows == 0 {
		maxRows = 1 << 40
	}
	return &RecordIterator{ctx: ctx, r: bufio.NewReaderSize(r, 64<<10), limit: maxRows}, nil
}
func (it *RecordIterator) Next() (fev.Record, error) {
	for {
		if e := it.ctx.Err(); e != nil {
			return fev.Record{}, e
		}
		var line []byte
		for {
			b, e := it.r.ReadSlice('\n')
			if len(line)+len(b) > fev.MaxRecord {
				return fev.Record{}, fev.LimitExceeded
			}
			line = append(line, b...)
			if e == bufio.ErrBufferFull {
				continue
			}
			if e != nil && e != io.EOF {
				return fev.Record{}, e
			}
			if len(line) == 0 && e == io.EOF {
				return fev.Record{}, io.EOF
			}
			break
		}
		if len(line) == 0 {
			continue
		}
		it.rows++
		if it.rows > it.limit {
			return fev.Record{}, fev.LimitExceeded
		}
		return ParseRecord(line)
	}
}

// ToLegacyDTO is an in-memory bridge only. Unrepresentable binary extensions fail.
func ToLegacyDTO(r fev.Record) (DTO, error) {
	if e := fev.ValidateRecord(r, true); e != nil {
		return nil, e
	}
	if len(r.Context) > 0 {
		return nil, fev.UnsupportedFeature
	}
	f := r.Fields
	for id := range f {
		if id == 0 || id == 23 || id > 24 {
			return nil, fev.UnsupportedFeature
		}
	}
	out := DTO{}
	for name, id := range recordIDs {
		b, ok := f[id]
		if !ok {
			continue
		}
		if len(b) == 1 && b[0] == 0xf6 {
			out[name] = json.RawMessage("null")
			continue
		}
		var value any
		var e error
		switch id {
		case 2:
			v, x := fev.Get[fev.Timestamp](f, id)
			e = x
			if e == nil {
				value, e = v.Value.Time()
			}
		case 3:
			v, x := fev.Get[uint64](f, id)
			e = x
			value = map[uint64]string{1: "TCP", 2: "UDP", 3: "ICMP"}[v.Value]
			if v.Value == 254 {
				s, x := fev.Get[string](f, 20)
				value = s.Value
				e = x
			}
		case 4, 5, 6, 14:
			v, x := fev.Get[fev.Fields](f, id)
			e = x
			if e == nil {
				if e = rejectNestedExtensions(id, v.Value); e != nil {
					return nil, e
				}
				switch id {
				case 4, 5:
					value, e = fev.EndpointText(v.Value)
				case 6:
					value, e = fev.FlagsText(v.Value)
				case 14:
					value, e = fev.AddressText(v.Value)
				}
			}
		case 7, 8, 9, 11:
			v, x := fev.Get[uint64](f, id)
			value = v.Value
			e = x
		case 10:
			v, x := fev.Get[uint64](f, id)
			e = x
			value = map[uint64]string{1: "full", 2: "trimmed"}[v.Value]
			if v.Value == 254 {
				s, x := fev.Get[string](f, 21)
				value = s.Value
				e = x
			}
		case 12:
			v, x := fev.Get[[]byte](f, id)
			value = hex.EncodeToString(v.Value)
			e = x
		case 13:
			v, x := fev.Get[[]byte](f, id)
			value = v.Value
			e = x
		case 18:
			v, x := fev.Get[int64](f, id)
			value = v.Value
			e = x
		default:
			v, x := fev.Get[string](f, id)
			value = v.Value
			e = x
		}
		if e != nil {
			return nil, e
		}
		out[name], e = encode(value)
		if e != nil {
			return nil, e
		}
	}
	if v, e := fev.Get[map[string]fev.Raw](f, 22); e != nil {
		return nil, e
	} else if v.Present && !v.Null {
		for k, b := range v.Value {
			if _, ok := recordIDs[k]; ok {
				return nil, fev.Corrupt
			}
			j, e := jsonValue(b, 0)
			if e != nil {
				return nil, e
			}
			out[k] = j
		}
	}
	lex, e := fev.Get[map[uint32]string](f, 24)
	if e != nil {
		return nil, e
	}
	for id, s := range lex.Value {
		if id != 2 && id != 12 {
			return nil, fev.UnsupportedFeature
		}
		var name string
		for n, k := range recordIDs {
			if k == id {
				name = n
			}
		}
		if _, ok := out[name]; !ok {
			return nil, fev.Corrupt
		}
		test := DTO{name: json.RawMessage(s)}
		parsed, e := FromLegacyDTO(test)
		if e != nil {
			return nil, e
		}
		a, ok := parsed.Fields[id]
		if !ok || !rawEqual(a, f[id]) {
			return nil, fev.Corrupt
		}
		out[name] = json.RawMessage(s)
	}
	return out, nil
}
func rawEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func rejectNestedExtensions(id uint32, f fev.Fields) error {
	max := uint32(3)
	if id == 6 {
		max = 5
	}
	for k := range f {
		if k == 0 || k > max {
			return fev.UnsupportedFeature
		}
	}
	if id == 4 || id == 5 {
		a, e := fev.Get[fev.Fields](f, 1)
		if e != nil {
			return e
		}
		return rejectNestedExtensions(14, a.Value)
	}
	return nil
}
