package evidenceformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"testing"
)

func TestKnownAuxiliaryFieldsAndContextTypes(t *testing.T) {
	cases := []struct {
		name  string
		id    uint32
		value any
	}{
		{"extras-scalar", 22, "bad"},
		{"extras-null", 22, nil},
		{"extras-untyped", 22, map[string]any{"x": true}},
		{"extras-invalid-number", 22, map[string]any{"x": []any{2, "01"}}},
		{"extras-quoted-number", 22, map[string]any{"x": []any{2, `"1"`}}},
		{"extras-null-bool", 22, map[string]any{"x": []any{1, nil}}},
		{"extras-future-kind", 22, map[string]any{"x": []any{6, "x"}}},
		{"source-schema-text", 23, "1"},
		{"source-schema-null", 23, nil},
		{"source-schema-negative", 23, -1},
		{"lexemes-scalar", 24, "bad"},
		{"lexemes-null", 24, nil},
		{"lexemes-key-text", 24, map[string]string{"2": `"1970-01-01T00:00:00Z"`}},
		{"lexemes-value-null", 24, map[uint32]any{2: nil}},
		{"lexemes-missing-field", 24, map[uint32]string{7: "0"}},
		{"lexemes-contradiction", 24, map[uint32]string{1: `"different"`}},
		{"lexemes-nonscalar", 24, map[uint32]string{1: `[]`}},
		{"structural-context-ref", 19, uint64(0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, critical := range []bool{false, true} {
				f := fields(uint32(1), "s")
				mustSet(t, f, tc.id, tc.value)
				if critical {
					mustSet(t, f, 0, []uint32{tc.id})
				}
				if e := ValidateRecord(Record{Fields: f}, true); e == nil {
					t.Fatalf("invalid known auxiliary field accepted (critical=%t)", critical)
				}
			}
		})
	}
	for _, id := range attribution {
		f := fields(uint32(1), "s", uint32(15), "m", uint32(16), "r", uint32(17), "i", uint32(18), int64(0))
		ctx := Fields{}
		var bad any = uint64(1)
		if id == 18 {
			bad = "1"
		}
		mustSet(t, ctx, id, bad)
		if e := ValidateRecord(Record{Fields: f, Context: ctx}, true); e == nil {
			t.Fatalf("record override masked malformed context attribute %d", id)
		}
	}
	f := fields(uint32(1), "s", uint32(7), uint32(0), uint32(23), uint64(2), uint32(24), map[uint32]string{1: `"s"`, 7: "0"}, uint32(22), map[string]any{"future": []any{5, map[string]any{"huge": []any{2, "184467440737095516160123"}, "array": []any{4, []any{[]any{0, nil}, []any{1, true}}}}}})
	if e := ValidateRecord(Record{Fields: f}, true); e != nil {
		t.Fatal(e)
	}
	data, _, factory := buildFixture(t, []Record{{Fields: f}}, WriterOptions{Legacy: true}, Metadata{})
	roundTrip(t, data, []Record{{Fields: f}}, factory)
}

func TestCriticalRegistryRequiresUntaggedArray(t *testing.T) {
	for _, raw := range []Raw{{0xf6}, {0xd9, 0xd9, 0xf7, 0x80}, {0xa0}} {
		r := Record{Fields: Fields{0: raw}}
		if e := ValidateRecord(r, true); e == nil {
			t.Fatalf("non-array critical registry accepted: %x", raw)
		}
	}
	if e := ValidateRecord(Record{Fields: fields(uint32(0), []uint32{})}, true); e != nil {
		t.Fatal(e)
	}
}

func TestPacketReaderValidatesMaskedContextAttribute(t *testing.T) {
	data, _, factory := buildFixture(t, []Record{fixture(t, "s", 0, nil)}, WriterOptions{}, Metadata{})
	f, e := parseFrame(data[HeaderSize : HeaderSize+FrameSize])
	if e != nil {
		t.Fatal(e)
	}
	body, e := decodeBlock(data[HeaderSize+FrameSize:HeaderSize+FrameSize+int(f.c)], f.u)
	if e != nil {
		t.Fatal(e)
	}
	n := int(binary.LittleEndian.Uint32(body))
	var contexts []Fields
	if e = dec.Unmarshal(body[4:4+n], &contexts); e != nil {
		t.Fatal(e)
	}
	mustSet(t, contexts[0], 1, uint64(123))
	contextBytes, e := enc.Marshal(contexts)
	if e != nil {
		t.Fatal(e)
	}
	pos := 4 + n
	recordLength := int(binary.LittleEndian.Uint32(body[pos:]))
	wire, e := DecodeFields(body[pos+4 : pos+4+recordLength])
	if e != nil {
		t.Fatal(e)
	}
	mustSet(t, wire, 1, "s")
	recordBytes, e := EncodeFields(wire)
	if e != nil {
		t.Fatal(e)
	}
	var forged []byte
	writeU32(&forged, uint32(len(contextBytes)))
	forged = append(forged, contextBytes...)
	writeU32(&forged, uint32(len(recordBytes)))
	forged = append(forged, recordBytes...)
	z, e := newEncoder()
	if e != nil {
		t.Fatal(e)
	}
	compressed := z.EncodeAll(forged, nil)
	_ = z.Close()
	f.c, f.u, f.digest = uint64(len(compressed)), uint64(len(forged)), sha256.Sum256(compressed)
	packet := append(append(append([]byte(nil), data[:HeaderSize]...), frameBytes(f)...), compressed...)
	r, e := NewPacketReader(testContext, bytes.NewReader(packet), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if _, e = r.Next(); e == nil {
		t.Fatal("typed record override hid malformed shared context")
	}
}
