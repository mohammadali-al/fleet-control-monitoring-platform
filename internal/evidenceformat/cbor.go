package evidenceformat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/fxamacker/cbor/v2"
)

type encoderMode struct {
	mode cbor.EncMode
	err  error
}

func (m encoderMode) Marshal(v any) ([]byte, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.mode.Marshal(v)
}

type decoderMode struct {
	mode cbor.DecMode
	err  error
}

func (m decoderMode) Unmarshal(b []byte, v any) error {
	if m.err != nil {
		return m.err
	}
	return m.mode.Unmarshal(b, v)
}
func codecModes() (encoderMode, decoderMode) {
	e, err := cbor.CoreDetEncOptions().EncMode()
	if err != nil {
		return encoderMode{err: err}, decoderMode{err: err}
	}
	d, err := (cbor.DecOptions{DupMapKey: cbor.DupMapKeyEnforcedAPF, IndefLength: cbor.IndefLengthForbidden, MaxNestedLevels: 16, MaxArrayElements: 16384, MaxMapPairs: 256}).DecMode()
	return encoderMode{mode: e, err: err}, decoderMode{mode: d, err: err}
}

var enc, dec = codecModes()

func equalHash(a, b []byte) bool { return bytes.Equal(a, b) }

// preflight bounds the shape before the CBOR library can allocate collections.
func preflight(b []byte, max int) error {
	if len(b) == 0 || len(b) > max {
		return LimitExceeded
	}
	p := 0
	if e := scan(b, &p, 0); e != nil {
		return e
	}
	if p != len(b) {
		return Corrupt
	}
	return nil
}
func scan(b []byte, p *int, depth int) error {
	if depth > 16 {
		return LimitExceeded
	}
	if *p >= len(b) {
		return Truncated
	}
	start := *p
	v := b[*p]
	*p++
	major, ai := v>>5, v&31
	var n uint64
	if ai < 24 {
		n = uint64(ai)
	} else {
		sizes := map[byte]int{24: 1, 25: 2, 26: 4, 27: 8}
		s, ok := sizes[ai]
		if !ok {
			return Corrupt
		}
		if s > len(b)-*p {
			return Truncated
		}
		for _, x := range b[*p : *p+s] {
			n = n<<8 | uint64(x)
		}
		*p += s
		if major != 7 && (s == 1 && n < 24 || s == 2 && n <= 255 || s == 4 && n <= 65535 || s == 8 && n <= math.MaxUint32) {
			return Corrupt
		}
	}
	switch major {
	case 0, 1:
		return nil
	case 2, 3:
		if n > MaxRecord {
			return LimitExceeded
		}
		if n > uint64(len(b)-*p) {
			return Truncated
		}
		if major == 3 && !utf8.Valid(b[*p:*p+int(n)]) {
			return Corrupt
		}
		*p += int(n)
	case 4, 5:
		max := uint64(16384)
		if major == 5 {
			max = 256
		}
		if n > max {
			return LimitExceeded
		}
		var previous []byte
		for i := uint64(0); i < n; i++ {
			if major == 5 {
				k := *p
				if e := scan(b, p, depth+1); e != nil {
					return e
				}
				key := b[k:*p]
				if previous != nil && bytes.Compare(previous, key) >= 0 {
					return Corrupt
				}
				previous = key
			}
			if e := scan(b, p, depth+1); e != nil {
				return e
			}
		}
	case 6:
		if e := scan(b, p, depth+1); e != nil {
			return e
		}
	case 7:
		if ai == 20 || ai == 21 || ai == 22 {
			return nil
		}
		if ai < 25 || ai > 27 {
			return Corrupt
		}
		var x float64
		if e := dec.Unmarshal(b[start:*p], &x); e != nil {
			return Corrupt
		}
		out, e := enc.Marshal(x)
		if e != nil || !bytes.Equal(out, b[start:*p]) {
			return Corrupt
		}
	default:
		return Corrupt
	}
	return nil
}
func EncodeFields(f Fields) ([]byte, error) {
	b, e := enc.Marshal(f)
	if e != nil {
		return nil, e
	}
	if e = preflight(b, MaxRecord); e != nil {
		return nil, e
	}
	return b, nil
}
func DecodeFields(b []byte) (Fields, error) {
	if e := preflight(b, MaxRecord); e != nil {
		return nil, e
	}
	if b[0]>>5 != 5 {
		return nil, Corrupt
	}
	var f Fields
	if e := dec.Unmarshal(b, &f); e != nil {
		return nil, fmt.Errorf("%w: %v", Corrupt, e)
	}
	// Raw values retain their representation; schema keys must also be exact
	// untagged uint32s, with no decoder coercion of tagged/alternate key types.
	canonical, e := enc.Marshal(f)
	if e != nil || !bytes.Equal(canonical, b) {
		return nil, Corrupt
	}
	return f, nil
}

// schema rejects retired keys and unsupported required IDs, retaining optional IDs.
func schema(f Fields, known map[uint32]bool) error {
	for k := range f {
		if k == math.MaxUint32 || k == 255 {
			return UnsupportedFeature
		}
	}
	if b, ok := f[0]; ok {
		if len(b) == 0 || b[0]>>5 != 4 {
			return Corrupt
		}
		var ids []uint32
		if e := dec.Unmarshal(b, &ids); e != nil {
			return Corrupt
		}
		var prev uint32
		for i, k := range ids {
			if i > 0 && k <= prev {
				return Corrupt
			}
			if !known[k] {
				return UnsupportedFeature
			}
			if _, ok := f[k]; !ok {
				return Corrupt
			}
			prev = k
		}
	}
	return nil
}
func ids(max uint32, extra ...uint32) map[uint32]bool {
	m := map[uint32]bool{0: true}
	for i := uint32(1); i <= max; i++ {
		m[i] = true
	}
	for _, i := range extra {
		m[i] = true
	}
	return m
}
func checkType[T any](f Fields, k uint32) error { _, e := Get[T](f, k); return e }
func require(f Fields, keys ...uint32) error {
	for _, k := range keys {
		if _, ok := f[k]; !ok || null(f, k) {
			return fmt.Errorf("%w: missing %d", Corrupt, k)
		}
	}
	return nil
}
func digestField(f Fields, k uint32) error {
	v, e := Get[[]byte](f, k)
	if e != nil {
		return e
	}
	if v.Present && !v.Null && len(v.Value) != 32 {
		return Corrupt
	}
	return nil
}
func enum(f Fields, k uint32, valid ...uint64) error {
	v, e := Get[uint64](f, k)
	if e != nil {
		return e
	}
	if !v.Present || v.Null {
		return nil
	}
	for _, n := range valid {
		if n == v.Value {
			return nil
		}
	}
	return UnsupportedEnum
}
func timeField(f Fields, k uint32) error { return checkType[Timestamp](f, k) }
func version(f Fields, k uint32) error {
	v, e := Get[[]uint64](f, k)
	if e != nil {
		return e
	}
	if v.Present && !v.Null && (len(v.Value) != 2 || v.Value[0] != 1) {
		return UnsupportedVersion
	}
	return nil
}
func writeU32(b *[]byte, n uint32) {
	var x [4]byte
	binary.LittleEndian.PutUint32(x[:], n)
	*b = append(*b, x[:]...)
}
