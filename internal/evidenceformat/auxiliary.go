package evidenceformat

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"
)

// These fields are known schema members, so optional/critical status never
// exempts them from type checking. EncodeFields has bounded their entire shape
// before any nested typed allocation here.
func validateRecordAux(f Fields) error {
	if _, ok := f[23]; ok {
		if _, e := uintAt(f, 23); e != nil {
			return e
		}
	}
	if raw, ok := f[22]; ok {
		if e := validateLegacyObject(raw, 0); e != nil {
			return e
		}
	}
	if raw, ok := f[24]; ok {
		if len(raw) == 0 || raw[0]>>5 != 5 {
			return Corrupt
		}
		v, e := Get[map[uint32]Raw](f, 24)
		if e != nil {
			return e
		}
		for id, raw := range v.Value {
			text, e := Get[string](Fields{1: raw}, 1)
			if e != nil || text.Null {
				return Corrupt
			}
			if e := validateRecordLexeme(f, id, text.Value); e != nil {
				return e
			}
		}
	}
	return nil
}

func validateLegacyObject(raw Raw, depth int) error {
	if depth > 16 {
		return LimitExceeded
	}
	if len(raw) == 0 || raw[0]>>5 != 5 {
		return Corrupt
	}
	v, e := Get[map[string]Raw](Fields{1: raw}, 1)
	if e != nil {
		return e
	}
	for _, value := range v.Value {
		if e := validateLegacyValue(value, depth+1); e != nil {
			return e
		}
	}
	return nil
}

func validateLegacyValue(raw Raw, depth int) error {
	if depth > 16 {
		return LimitExceeded
	}
	v, e := Get[[]Raw](Fields{1: raw}, 1)
	if e != nil || v.Null || len(v.Value) != 2 {
		return Corrupt
	}
	kind, e := uintAt(Fields{1: v.Value[0]}, 1)
	if e != nil {
		return e
	}
	value := Fields{1: v.Value[1]}
	switch kind {
	case 0:
		if !null(value, 1) {
			return Corrupt
		}
	case 1:
		x, e := Get[bool](value, 1)
		if e != nil || x.Null {
			return Corrupt
		}
	case 2, 3:
		x, e := Get[string](value, 1)
		if e != nil || x.Null {
			return Corrupt
		}
		if kind == 2 {
			var n json.Number
			// Unmarshal into Number accepts quoted numbers too; the first byte
			// check rules those out without parsing through float64.
			if len(x.Value) == 0 || !(x.Value[0] == '-' || x.Value[0] >= '0' && x.Value[0] <= '9') || json.Unmarshal([]byte(x.Value), &n) != nil || n.String() != x.Value {
				return Corrupt
			}
		}
	case 4:
		x, e := Get[[]Raw](value, 1)
		if e != nil || x.Null {
			return Corrupt
		}
		for _, raw := range x.Value {
			if e := validateLegacyValue(raw, depth+1); e != nil {
				return e
			}
		}
	case 5:
		return validateLegacyObject(v.Value[1], depth+1)
	default:
		return UnsupportedEnum
	}
	return nil
}

// A lexical override must denote the same known scalar, never contradictory
// evidence. JSON parsing here validates only one bounded scalar, not a document.
func validateRecordLexeme(f Fields, id uint32, lexeme string) error {
	raw, ok := f[id]
	if !ok || id < 1 || id > 18 || !json.Valid([]byte(lexeme)) {
		return Corrupt
	}
	if bytes.Equal(bytes.TrimSpace([]byte(lexeme)), []byte("null")) {
		if !null(f, id) {
			return Corrupt
		}
		return nil
	}
	var value any
	var text string
	var e error
	switch id {
	case 7, 8, 9, 11:
		value, e = strconv.ParseUint(lexeme, 10, 64)
	case 18:
		value, e = strconv.ParseInt(lexeme, 10, 64)
	case 13:
		var payload []byte
		e = json.Unmarshal([]byte(lexeme), &payload)
		value = payload
	default:
		if e = json.Unmarshal([]byte(lexeme), &text); e != nil {
			return Corrupt
		}
		switch id {
		case 2:
			var t time.Time
			t, e = time.Parse(time.RFC3339Nano, text)
			if e == nil {
				value, e = FromTime(t)
			}
		case 3, 10:
			codes := map[string]uint64{"TCP": 1, "UDP": 2, "ICMP": 3}
			escape := uint32(20)
			if id == 10 {
				codes = map[string]uint64{"full": 1, "trimmed": 2}
				escape = 21
			}
			n, ok := codes[text]
			if !ok {
				n = 254
				original, err := strAt(f, escape)
				if err != nil || original != text {
					return Corrupt
				}
			}
			value = n
		case 4, 5:
			value = Endpoint(text)
		case 6:
			protocol, _ := protocolText(f)
			value = Flags(protocol, text)
		case 12:
			var d Digest
			d, e = ParseDigest(text)
			value = d[:]
		case 14:
			value = Address(text)
		default:
			value = text
		}
	}
	if e != nil {
		return Corrupt
	}
	b, e := enc.Marshal(value)
	if e != nil || !bytes.Equal(b, raw) {
		return Corrupt
	}
	return nil
}
