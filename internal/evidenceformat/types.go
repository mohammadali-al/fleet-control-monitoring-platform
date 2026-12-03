// Package evidenceformat implements the standalone FEV 1.0 evidence codec.
// It never selects a runtime format, scans a filesystem, or starts capture.
// The normative wire contract is T-0103's review-1.md. Values retain presence
// and unknown optional fields; callers must not flatten them into omitempty DTOs.
package evidenceformat

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/fxamacker/cbor/v2"
)

var (
	Corrupt                = errors.New("fev: corrupt")
	Truncated              = errors.New("fev: truncated")
	Unfinalized            = errors.New("fev: unfinalized")
	UnsupportedVersion     = errors.New("fev: unsupported version")
	UnsupportedCodec       = errors.New("fev: unsupported codec")
	UnsupportedFeature     = errors.New("fev: unsupported feature")
	UnsupportedEnum        = errors.New("fev: unsupported enum")
	LimitExceeded          = errors.New("fev: limit exceeded")
	RollRequired           = errors.New("fev: roll required; record not accepted")
	TimeRange              = errors.New("fev: time range")
	UnavailableGranularity = errors.New("fev: unavailable granularity")
	MissingProvenance      = errors.New("fev: missing or ambiguous provenance")
)

const (
	HeaderSize      = 96
	FrameSize       = 96
	FooterSize      = 192
	MaxFile         = uint64(1 << 40)
	MaxDecoded      = 4 << 20
	MaxStored       = 5 << 20
	MaxRecord       = 1 << 20
	MaxPage         = 1 << 20
	MaxRow          = 256 << 10
	MaxContexts     = 256
	MaxContextBytes = 64 << 10
	MaxRecords      = 16384
	MaxIndex        = 256 << 20
	MaxSortMemory   = 8 << 20
	MergeFanIn      = 16
)

type Digest [32]byte
type Raw = cbor.RawMessage

// Fields preserves absent (no member), null (CBOR f6), zero and raw extensions.
type Fields map[uint32]Raw
type Value[T any] struct {
	Present, Null bool
	Value         T
}

func Get[T any](f Fields, id uint32) (v Value[T], err error) {
	b, ok := f[id]
	if !ok {
		return v, nil
	}
	v.Present = true
	if len(b) > 0 && b[0]>>5 == 6 {
		return v, fmt.Errorf("%w: tagged known field %d", Corrupt, id)
	}
	if len(b) == 1 && b[0] == 0xf6 {
		v.Null = true
		return v, nil
	}
	err = dec.Unmarshal(b, &v.Value)
	if err != nil {
		err = fmt.Errorf("%w: field %d: %v", Corrupt, id, err)
	}
	return
}
func (f Fields) Set(id uint32, value any) error {
	b, e := enc.Marshal(value)
	if e != nil {
		return e
	}
	f[id] = b
	return nil
}
func (f Fields) Clone() Fields {
	g := make(Fields, len(f))
	for k, v := range f {
		g[k] = append(Raw(nil), v...)
	}
	return g
}

// NewFields encodes supplied values without discarding construction errors.
func NewFields(values map[uint32]any) (Fields, error) {
	f := Fields{}
	for k, v := range values {
		if e := f.Set(k, v); e != nil {
			return nil, e
		}
	}
	return f, nil
}

// fields is a private convenience for constant key/value pairs only.
func fields(values ...any) Fields {
	f := Fields{}
	if len(values)%2 != 0 {
		return nil
	}
	for i := 0; i < len(values); i += 2 {
		id, ok := values[i].(uint32)
		if !ok {
			return nil
		}
		if e := f.Set(id, values[i+1]); e != nil {
			return nil
		}
	}
	return f
}

func uintAt(f Fields, k uint32) (uint64, error) {
	v, e := Get[uint64](f, k)
	if e != nil {
		return 0, e
	}
	if !v.Present || v.Null {
		return 0, fmt.Errorf("%w: missing uint %d", Corrupt, k)
	}
	return v.Value, nil
}
func strAt(f Fields, k uint32) (string, error) {
	v, e := Get[string](f, k)
	if e != nil {
		return "", e
	}
	if !v.Present || v.Null {
		return "", Corrupt
	}
	return v.Value, nil
}
func null(f Fields, k uint32) bool { v, ok := f[k]; return ok && len(v) == 1 && v[0] == 0xf6 }
func add(a, b uint64) (uint64, error) {
	if a > math.MaxUint64-b {
		return 0, LimitExceeded
	}
	return a + b, nil
}
func check(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// Limits can only lower interoperability maxima. Zero selects finite defaults.
// WorkBytes bounds total I/O per iterator; Rows bounds total yielded rows.
type Limits struct {
	FileBytes, IndexBytes, ScratchBytes, WorkBytes, Rows uint64
	SortMemory, BlockTarget                              int
}

func (l Limits) normalized() (Limits, error) {
	if l.FileBytes == 0 {
		l.FileBytes = MaxFile
	}
	if l.IndexBytes == 0 {
		l.IndexBytes = MaxIndex
	}
	if l.ScratchBytes == 0 {
		l.ScratchBytes = 512 << 20
	}
	if l.WorkBytes == 0 {
		l.WorkBytes = 4 * MaxFile
	}
	if l.Rows == 0 {
		l.Rows = 1 << 40
	}
	if l.SortMemory == 0 {
		l.SortMemory = MaxSortMemory
	}
	if l.BlockTarget == 0 {
		l.BlockTarget = 1 << 20
	}
	if l.FileBytes > MaxFile || l.IndexBytes > MaxIndex || l.SortMemory > MaxSortMemory || l.SortMemory < MaxRow*2 || l.BlockTarget < 1 || l.BlockTarget > MaxDecoded || l.ScratchBytes > MaxFile {
		return l, LimitExceeded
	}
	return l, nil
}

// Timestamp is an exact instant plus original numeric offset, including Go year 1.
type Timestamp struct {
	Seconds int64
	Nanos   uint32
	Offset  int32
}

func FromTime(t time.Time) (Timestamp, error) {
	_, off := t.Zone()
	v := Timestamp{t.Unix(), uint32(t.Nanosecond()), int32(off)}
	_, e := v.Time()
	return v, e
}
func (t Timestamp) Time() (time.Time, error) {
	if t.Nanos >= 1e9 || t.Offset < -86399 || t.Offset > 86399 {
		return time.Time{}, TimeRange
	}
	v := time.Unix(t.Seconds, int64(t.Nanos)).In(time.FixedZone("", int(t.Offset)))
	if v.Year() < 1 || v.Year() > 9999 {
		return time.Time{}, TimeRange
	}
	return v, nil
}
func (t Timestamp) UnixNano() (int64, error) {
	if _, e := t.Time(); e != nil {
		return 0, e
	}
	// The negative boundary has a nonzero remainder; avoid an intermediate overflow.
	if t.Seconds < -9223372037 || t.Seconds > 9223372036 {
		return 0, TimeRange
	}
	if t.Seconds == -9223372037 {
		if t.Nanos < 145224192 {
			return 0, TimeRange
		}
		return math.MinInt64 + int64(t.Nanos-145224192), nil
	}
	n := t.Seconds * 1e9
	if n > math.MaxInt64-int64(t.Nanos) {
		return 0, TimeRange
	}
	return n + int64(t.Nanos), nil
}
func (t Timestamp) Compare(u Timestamp) int {
	if t.Seconds < u.Seconds {
		return -1
	}
	if t.Seconds > u.Seconds {
		return 1
	}
	if t.Nanos < u.Nanos {
		return -1
	}
	if t.Nanos > u.Nanos {
		return 1
	}
	return 0
}
func (t Timestamp) MarshalCBOR() ([]byte, error) {
	if _, e := t.Time(); e != nil {
		return nil, e
	}
	return enc.Marshal([]any{t.Seconds, t.Nanos, t.Offset})
}
func (t *Timestamp) UnmarshalCBOR(b []byte) error {
	if t == nil || len(b) == 0 || b[0]>>5 != 4 {
		return Corrupt
	}
	var a []Raw
	if e := dec.Unmarshal(b, &a); e != nil || len(a) != 3 {
		return TimeRange
	}
	for _, v := range a {
		if len(v) == 0 || v[0]>>5 == 6 {
			return Corrupt
		}
	}
	if e := dec.Unmarshal(a[0], &t.Seconds); e != nil {
		return TimeRange
	}
	if e := dec.Unmarshal(a[1], &t.Nanos); e != nil {
		return TimeRange
	}
	if e := dec.Unmarshal(a[2], &t.Offset); e != nil {
		return TimeRange
	}
	_, e := t.Time()
	return e
}

type Record struct {
	Fields  Fields
	Context Fields
}

func (r Record) Clone() Record { return Record{Fields: r.Fields.Clone(), Context: r.Context.Clone()} }

type Header struct {
	LogicalID Digest
	Minor     uint16
}
type Finalized struct {
	Bytes, Records, Frames            uint64
	SHA256, PrefixSHA256, IndexSHA256 Digest
}
type Metadata struct {
	RootExtensions, RootPageExtensions Fields
	PageExtensions                     func(context.Context, uint64, uint64) (Fields, error)
	RowExtensions                      func(context.Context, uint64, Fields) (Fields, error)
	Machine                            Value[string]
	Dropped                            Value[uint64]
	Completeness                       uint64
	Policy                             Fields
	Provenance                         func(context.Context) (Fields, error)
}

func ParseDigest(s string) (Digest, error) {
	var d Digest
	b, e := hex.DecodeString(s)
	if e != nil || len(b) != 32 {
		return d, Corrupt
	}
	copy(d[:], b)
	return d, nil
}
func SessionFilename(id string) string {
	s := sha256.Sum256([]byte(id))
	return fmt.Sprintf("session-%x.cbor", s)
}
func identity(domain string, parts ...[]byte) Digest {
	h := sha256.New()
	h.Write([]byte(domain))
	for _, p := range parts {
		h.Write(p)
	}
	var d Digest
	copy(d[:], h.Sum(nil))
	return d
}
func lengthText(s string) []byte {
	b := make([]byte, 8+len(s))
	binary.LittleEndian.PutUint64(b, uint64(len(s)))
	copy(b[8:], s)
	return b
}
func MachineID(machine string) Digest { return identity("fleet.machine.v1\x00", lengthText(machine)) }
func SessionID(machine Digest, id string) Digest {
	return identity("fleet.session.v1\x00", machine[:], lengthText(id))
}
func LegacySegmentID(machine, source Digest) Digest {
	return identity("fleet.legacy-segment.v1\x00", machine[:], source[:])
}
func NewSegmentID(machine Digest) (Digest, error) {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		return Digest{}, e
	}
	return identity("fleet.segment.v1\x00", machine[:], b[:]), nil
}

// SessionRoot consumes the authoritative source order, preserving repeated digests.
func SessionRoot(ctx context.Context, next func() (Digest, error)) (Digest, error) {
	h := sha256.New()
	var buf [64]byte
	for {
		if e := check(ctx); e != nil {
			return Digest{}, e
		}
		d, e := next()
		if e == io.EOF {
			var out Digest
			copy(out[:], h.Sum(nil))
			return out, nil
		}
		if e != nil {
			return Digest{}, e
		}
		hex.Encode(buf[:], d[:])
		h.Write(buf[:])
	}
}

// MappedRoot never infers order from paths/times; resolver must reject ambiguity.
func MappedRoot(ctx context.Context, next func() (Digest, error), resolve func(Digest) (Digest, error)) (Digest, error) {
	return SessionRoot(ctx, func() (Digest, error) {
		d, e := next()
		if e != nil {
			return d, e
		}
		return resolve(d)
	})
}
func VerifyOpaque(ctx context.Context, r io.Reader, size uint64, want Digest) error {
	if size > MaxFile {
		return LimitExceeded
	}
	h := sha256.New()
	b := make([]byte, 64<<10)
	var n uint64
	for {
		if e := check(ctx); e != nil {
			return e
		}
		k, e := r.Read(b)
		if k > 0 {
			n += uint64(k)
			if n > size {
				return Corrupt
			}
			h.Write(b[:k])
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if k == 0 {
			return io.ErrNoProgress
		}
	}
	if n != size || !equalHash(h.Sum(nil), want[:]) {
		return Corrupt
	}
	return nil
}
