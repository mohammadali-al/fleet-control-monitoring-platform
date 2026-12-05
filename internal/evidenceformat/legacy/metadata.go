package legacy

import (
	"context"
	"encoding/json"
	"io"

	fev "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

var segmentIDs = map[string]uint32{"session_id": 1, "file": 2, "sha256": 3, "bytes": 4, "records": 5, "dropped": 6, "start_time": 7, "end_time": 8, "schema_version": 9, "compression": 10, "session": 19, "sessions": 20, "path": 21}
var sessionIDs = map[string]uint32{"schema_version": 1, "session_id": 2, "maneuver_id": 3, "run_id": 4, "item_id": 5, "replica": 6, "command": 7, "user": 8, "host": 9, "mode": 10, "agent_start_time": 11, "agent_end_time": 12, "server_time": 13, "clock_offset_ns": 14, "records": 15, "dropped": 16, "session_root_sha256": 18, "agent_signature": 19}

func segment(b []byte) (fev.Fields, []string, error) {
	m, e := object(b)
	if e != nil {
		return nil, nil, e
	}
	f := fev.Fields{}
	_ = f.Set(253, uint64(0))
	unknown := DTO{}
	lex := map[uint32]string{}
	var members []string
	for name, b := range m {
		id, ok := segmentIDs[name]
		if !ok {
			unknown[name] = b
			continue
		}
		if isNull(b) {
			_ = f.Set(id, nil)
			continue
		}
		var value any
		switch id {
		case 3:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				var d fev.Digest
				d, e = fev.ParseDigest(s)
				value = d[:]
				lex[id] = string(b)
			}
		case 4, 5, 6, 9:
			value, e = number(b, false)
		case 7, 8:
			value, e = timestamp(b)
			if e == nil {
				lex[id] = string(b)
			}
		case 10:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				e = enumText(f, 10, 11, s, map[string]uint64{"none": 1, "zstd": 2})
			}
			if e != nil {
				return nil, nil, e
			}
			continue
		case 20:
			members, e = decodeAs[[]string](b)
			if e == nil {
				value = members
				if len(members) > 256 {
					value = members[:256]
				}
			}
		default:
			value, e = decodeAs[string](b)
		}
		if e != nil {
			return nil, nil, e
		}
		if e = f.Set(id, value); e != nil {
			return nil, nil, e
		}
	}
	// Known field spelling is carried as typed extras under a reserved adapter key.
	if len(lex) > 0 {
		b, e := json.Marshal(lex)
		if e != nil {
			return nil, nil, e
		}
		if _, exists := unknown["$fev.source_lexemes"]; exists {
			return nil, nil, fev.Corrupt
		}
		unknown["$fev.source_lexemes"] = b
	}
	if e = extras(f, 254, unknown); e != nil {
		return nil, nil, e
	}
	return f, members, nil
}
func manifestIdentity(m DTO, archive bool) (fev.Fields, error) {
	f := fev.Fields{}
	_ = f.Set(1, []uint64{1, 0})
	kind := uint64(1)
	if archive {
		kind = 2
	}
	_ = f.Set(6, kind)
	unknown := DTO{}
	for name, b := range m {
		var id uint32
		switch name {
		case "schema_version":
			id = 2
		case "machine":
			id = 3
		default:
			unknown[name] = b
			continue
		}
		if isNull(b) {
			_ = f.Set(id, nil)
			continue
		}
		var value any
		var e error
		if id == 2 {
			value, e = number(b, false)
			if e == nil && value.(uint64) != 1 && value.(uint64) != 2 {
				return nil, fev.UnsupportedVersion
			}
		} else {
			value, e = decodeAs[string](b)
		}
		if e != nil {
			return nil, e
		}
		if e = f.Set(id, value); e != nil {
			return nil, e
		}
	}
	if e := extras(f, 254, unknown); e != nil {
		return nil, e
	}
	return f, nil
}
func sessionIdentity(m DTO) (fev.Fields, error) {
	f := fev.Fields{}
	_ = f.Set(21, []uint64{1, 0})
	unknown := DTO{}
	lex := map[uint32]string{}
	for name, b := range m {
		id, ok := sessionIDs[name]
		if !ok {
			unknown[name] = b
			continue
		}
		if isNull(b) {
			_ = f.Set(id, nil)
			continue
		}
		var value any
		var e error
		switch id {
		case 1, 15, 16:
			value, e = number(b, false)
			if id == 1 && e == nil && value.(uint64) != 1 {
				return nil, fev.UnsupportedVersion
			}
		case 6, 14:
			value, e = number(b, true)
		case 10:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				e = enumText(f, 10, 20, s, map[string]uint64{"oneshot": 1, "pty": 2, "replica": 3})
			}
			if e != nil {
				return nil, e
			}
			continue
		case 11, 12, 13:
			value, e = timestamp(b)
			if e == nil {
				lex[id] = string(b)
			}
		case 18:
			s, x := decodeAs[string](b)
			e = x
			if e == nil {
				if s == "" {
					unknown[name] = b
					continue
				}
				var d fev.Digest
				d, e = fev.ParseDigest(s)
				value = d[:]
			}
		default:
			value, e = decodeAs[string](b)
		}
		if e != nil {
			return nil, e
		}
		if e = f.Set(id, value); e != nil {
			return nil, e
		}
	}
	if len(lex) > 0 {
		if e := f.Set(30, lex); e != nil {
			return nil, e
		}
	}
	if e := extras(f, 254, unknown); e != nil {
		return nil, e
	}
	return f, nil
}
func descriptor(f fev.Fields, id uint32, s *tokenStream) error {
	if !s.listPresent {
		return nil
	}
	if s.listNull {
		return f.Set(id, nil)
	}
	var first any
	if s.items > 0 {
		first = uint64(1)
	}
	d, e := fev.NewFields(map[uint32]any{1: s.items, 2: first})
	if e != nil {
		return e
	}
	return f.Set(id, d)
}

// MetadataIterator makes two explicit bounded passes over a caller-provided
// seekable source, so identity precedes arbitrarily many streamed list entries.
// This never assumes the source's JSON member order places identity first.
type MetadataIterator struct {
	ctx                  context.Context
	r                    io.ReadSeeker
	stream               *tokenStream
	Identity             fev.Fields
	Kind                 uint64
	limit, ordinal, page uint64
	pending              []string
	pendingStart         uint64
	identitySent         bool
	done                 bool
}

func metadataIterator(ctx context.Context, r io.ReadSeeker, archive, session bool, maxRows uint64) (*MetadataIterator, error) {
	if ctx == nil || r == nil {
		return nil, fev.Corrupt
	}
	if maxRows == 0 {
		maxRows = 1 << 40
	}
	name := "segments"
	kind := uint64(1)
	if archive {
		kind = 2
	}
	if session {
		name = "segment_sha256s"
		kind = 3
	}
	if _, e := r.Seek(0, io.SeekStart); e != nil {
		return nil, e
	}
	s, e := newStream(ctx, io.LimitReader(r, int64(fev.MaxFile)), name, maxRows)
	if e != nil {
		return nil, e
	}
	for {
		_, e = s.next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
	}
	var identity fev.Fields
	if session {
		identity, e = sessionIdentity(s.top)
	} else {
		identity, e = manifestIdentity(s.top, archive)
	}
	if e != nil {
		return nil, e
	}
	id := uint32(8)
	if session {
		id = 17
	}
	if e = descriptor(identity, id, s); e != nil {
		return nil, e
	}
	if _, e = r.Seek(0, io.SeekStart); e != nil {
		return nil, e
	}
	again, e := newStream(ctx, io.LimitReader(r, int64(fev.MaxFile)), name, maxRows)
	if e != nil {
		return nil, e
	}
	return &MetadataIterator{ctx: ctx, r: r, stream: again, Identity: identity, Kind: kind, limit: maxRows}, nil
}
func NewManifestIterator(ctx context.Context, r io.ReadSeeker, archive bool, maxRows uint64) (*MetadataIterator, error) {
	return metadataIterator(ctx, r, archive, false, maxRows)
}
func NewSessionIterator(ctx context.Context, r io.ReadSeeker, maxRows uint64) (*MetadataIterator, error) {
	return metadataIterator(ctx, r, false, true, maxRows)
}
func (it *MetadataIterator) Next() (fev.Fields, error) {
	if it.done {
		return nil, io.EOF
	}
	if e := it.ctx.Err(); e != nil {
		return nil, e
	}
	if len(it.pending) > 0 {
		count := len(it.pending)
		if count > 256 {
			count = 256
		}
		row, e := fev.NewFields(map[uint32]any{1: it.ordinal - 1, 2: it.pendingStart, 3: it.pending[:count], 253: uint64(1)})
		it.pending = it.pending[count:]
		it.pendingStart += uint64(count)
		return row, e
	}
	b, e := it.stream.next()
	if e == io.EOF {
		it.done = true
		return nil, e
	}
	if e != nil {
		return nil, e
	}
	var row fev.Fields
	if it.Kind == 3 {
		s, e := decodeAs[string](b)
		if e != nil {
			return nil, e
		}
		d, e := fev.ParseDigest(s)
		if e != nil {
			return nil, e
		}
		row, e = fev.NewFields(map[uint32]any{1: it.ordinal, 2: d[:]})
		if e != nil {
			return nil, e
		}
	} else {
		f, members, e := segment(b)
		if e != nil {
			return nil, e
		}
		row = f
		if len(members) > 256 {
			it.pending = members[256:]
			it.pendingStart = 256
		}
	}
	it.ordinal++
	if it.ordinal > it.limit {
		return nil, fev.LimitExceeded
	}
	return row, nil
}
func (it *MetadataIterator) Pages() fev.PageSource {
	return func(ctx context.Context) (fev.Fields, error) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		var row fev.Fields
		var kind uint64
		if !it.identitySent {
			row = it.Identity.Clone()
			kind = 1
			it.identitySent = true
		} else {
			f, e := it.Next()
			if e != nil {
				return nil, e
			}
			row = f
			kind = 2
			if it.Kind == 3 {
				kind = 3
			}
		}
		p, e := fev.NewFields(map[uint32]any{1: kind, 2: it.page, 3: []fev.Fields{row}})
		it.page++
		return p, e
	}
}
