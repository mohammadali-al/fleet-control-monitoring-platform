package evidenceformat

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

var attribution = []uint32{1, 15, 16, 17, 18}

func validateAddress(f Fields, legacy bool) error {
	if e := schema(f, ids(3)); e != nil {
		return e
	}
	n, e := uintAt(f, 1)
	if e != nil {
		return e
	}
	switch n {
	case 0:
		if !legacy {
			return Corrupt
		}
		if e = require(f, 3); e != nil {
			return e
		}
		if _, ok := f[2]; ok {
			return Corrupt
		}
	case 4, 6:
		v, e := Get[[]byte](f, 2)
		if e != nil {
			return e
		}
		size := 4
		if n == 6 {
			size = 16
		}
		if !v.Present || v.Null || len(v.Value) != size {
			return Corrupt
		}
	default:
		return UnsupportedEnum
	}
	if e := checkType[string](f, 3); e != nil {
		return e
	}
	if n != 0 {
		original, e := Get[string](f, 3)
		if e != nil {
			return e
		}
		if original.Present && !original.Null {
			a, e := netip.ParseAddr(original.Value)
			raw, _ := Get[[]byte](f, 2)
			if e != nil || a.Zone() != "" || a.Is4() != (n == 4) || !bytes.Equal(a.AsSlice(), raw.Value) {
				return Corrupt
			}
		}
	}
	return nil
}
func validateEndpoint(f Fields, legacy bool) error {
	if e := schema(f, ids(3)); e != nil {
		return e
	}
	if e := require(f, 1); e != nil {
		return e
	}
	a, e := Get[Fields](f, 1)
	if e != nil {
		return e
	}
	if e = validateAddress(a.Value, legacy); e != nil {
		return e
	}
	if e = checkType[uint16](f, 2); e != nil {
		return e
	}
	if e = checkType[string](f, 3); e != nil {
		return e
	}
	original, e := Get[string](f, 3)
	if e != nil {
		return e
	}
	family, _ := uintAt(a.Value, 1)
	if original.Present && !original.Null && family != 0 {
		parsed := Endpoint(original.Value)
		pa, e := Get[Fields](parsed, 1)
		if e != nil {
			return e
		}
		pf, e := uintAt(pa.Value, 1)
		if e != nil || pf != family {
			return Corrupt
		}
		pb, _ := Get[[]byte](pa.Value, 2)
		ab, _ := Get[[]byte](a.Value, 2)
		if !bytes.Equal(pb.Value, ab.Value) {
			return Corrupt
		}
		pp, _ := Get[uint16](parsed, 2)
		ap, _ := Get[uint16](f, 2)
		if pp != ap {
			return Corrupt
		}
	}
	return nil
}
func Address(text string) Fields {
	a, e := netip.ParseAddr(text)
	if e != nil || a.Zone() != "" {
		return fields(uint32(1), uint64(0), uint32(3), text)
	}
	family := uint64(6)
	var b []byte
	if a.Is4() {
		family = 4
		v := a.As4()
		b = v[:]
	} else {
		v := a.As16()
		b = v[:]
	}
	f := fields(uint32(1), family, uint32(2), b)
	if text != a.String() {
		_ = f.Set(3, text)
	}
	return f
}
func Endpoint(text string) Fields {
	host, port, e := net.SplitHostPort(text)
	if e == nil {
		p, e := strconv.ParseUint(port, 10, 16)
		if e == nil {
			f := fields(uint32(1), Address(host), uint32(2), uint16(p))
			rendered, e := EndpointText(f)
			if e != nil || rendered != text {
				_ = f.Set(3, text)
			}
			return f
		}
	}
	f := fields(uint32(1), Address(text))
	rendered, e := EndpointText(f)
	if e != nil || rendered != text {
		_ = f.Set(3, text)
	}
	return f
}
func AddressText(f Fields) (string, error) {
	if v, e := Get[string](f, 3); e != nil {
		return "", e
	} else if v.Present && !v.Null {
		return v.Value, nil
	}
	b, e := Get[[]byte](f, 2)
	if e != nil {
		return "", e
	}
	a, ok := netip.AddrFromSlice(b.Value)
	if !ok {
		return "", Corrupt
	}
	return a.String(), nil
}
func EndpointText(f Fields) (string, error) {
	if v, e := Get[string](f, 3); e != nil {
		return "", e
	} else if v.Present && !v.Null {
		return v.Value, nil
	}
	a, e := Get[Fields](f, 1)
	if e != nil {
		return "", e
	}
	s, e := AddressText(a.Value)
	if e != nil {
		return "", e
	}
	p, e := Get[uint16](f, 2)
	if e != nil {
		return "", e
	}
	if p.Present && !p.Null {
		s = net.JoinHostPort(s, strconv.Itoa(int(p.Value)))
	}
	return s, nil
}
func protocolText(f Fields) (string, error) {
	v, e := Get[uint64](f, 3)
	if e != nil || !v.Present || v.Null {
		return "", MissingProvenance
	}
	switch v.Value {
	case 1:
		return "TCP", nil
	case 2:
		return "UDP", nil
	case 3:
		return "ICMP", nil
	case 254:
		return strAt(f, 20)
	}
	return "", UnsupportedEnum
}

var tcpNames = []string{"FIN", "SYN", "RST", "PSH", "ACK", "URG", "ECE", "CWR", "NS"}

func Flags(protocol, text string) Fields {
	if protocol == "TCP" {
		var mask uint16
		seen := map[string]bool{}
		for _, p := range strings.Split(text, ",") {
			if p == "" && text == "" {
				continue
			}
			found := false
			for i, s := range tcpNames {
				if p == s && !seen[s] {
					mask |= 1 << i
					seen[s] = true
					found = true
					break
				}
			}
			if !found {
				return fields(uint32(1), uint64(254), uint32(5), text)
			}
		}
		f := fields(uint32(1), uint64(1), uint32(2), mask)
		canonical, _ := FlagsText(f)
		if canonical != text {
			_ = f.Set(5, text)
		}
		return f
	}
	if protocol == "ICMP" {
		p := strings.Split(text, "/")
		if len(p) == 2 {
			t, e := strconv.ParseUint(p[0], 10, 8)
			c, e2 := strconv.ParseUint(p[1], 10, 8)
			if e == nil && e2 == nil {
				f := fields(uint32(1), uint64(2), uint32(3), uint8(t), uint32(4), uint8(c))
				canonical, _ := FlagsText(f)
				if canonical != text {
					_ = f.Set(5, text)
				}
				return f
			}
		}
	}
	if text == "" {
		return fields(uint32(1), uint64(3))
	}
	return fields(uint32(1), uint64(254), uint32(5), text)
}
func FlagsText(f Fields) (string, error) {
	if v, e := Get[string](f, 5); e != nil {
		return "", e
	} else if v.Present && !v.Null {
		return v.Value, nil
	}
	k, e := uintAt(f, 1)
	if e != nil {
		return "", e
	}
	switch k {
	case 1:
		v, e := Get[uint16](f, 2)
		if e != nil {
			return "", e
		}
		var out []string
		for i, n := range tcpNames {
			if v.Value&(1<<i) != 0 {
				out = append(out, n)
			}
		}
		return strings.Join(out, ","), nil
	case 2:
		t, e := uintAt(f, 3)
		if e != nil {
			return "", e
		}
		c, e := uintAt(f, 4)
		return fmt.Sprintf("%d/%d", t, c), e
	case 3:
		return "", nil
	}
	return "", Corrupt
}
func validateFlags(f Fields) error {
	if e := schema(f, ids(5)); e != nil {
		return e
	}
	if e := enum(f, 1, 1, 2, 3, 254); e != nil {
		return e
	}
	k, e := uintAt(f, 1)
	if e != nil {
		return e
	}
	switch k {
	case 1:
		if e := require(f, 2); e != nil {
			return e
		}
		m, e := uintAt(f, 2)
		if e != nil {
			return e
		}
		if m > 511 {
			return UnsupportedFeature
		}
		if _, ok := f[3]; ok {
			return Corrupt
		}
		if _, ok := f[4]; ok {
			return Corrupt
		}
	case 2:
		if e := require(f, 3, 4); e != nil {
			return e
		}
		if _, ok := f[2]; ok {
			return Corrupt
		}
		if e := checkType[uint8](f, 3); e != nil {
			return e
		}
		if e := checkType[uint8](f, 4); e != nil {
			return e
		}
	case 3:
		for _, k := range []uint32{2, 3, 4} {
			if _, ok := f[k]; ok {
				return Corrupt
			}
		}
	case 254:
		if e := require(f, 5); e != nil {
			return e
		}
	}
	if e := checkType[string](f, 5); e != nil {
		return e
	}
	if v, ok := f[5]; ok && k != 254 {
		without := f.Clone()
		delete(without, 5)
		canonical, e := FlagsText(without)
		if e != nil {
			return e
		}
		var original string
		if dec.Unmarshal(v, &original) != nil {
			return Corrupt
		}
		parsed := Flags(map[uint64]string{1: "TCP", 2: "ICMP", 3: "UDP"}[k], original)
		delete(parsed, 5)
		semantic := Fields{}
		for _, id := range []uint32{1, 2, 3, 4} {
			if v, ok := without[id]; ok {
				semantic[id] = v
			}
		}
		b, _ := EncodeFields(semantic)
		c, _ := EncodeFields(parsed)
		if !bytes.Equal(b, c) && canonical != original {
			return Corrupt
		}
	}
	return nil
}

// ValidateRecord never repairs hashes, trims bytes, or fills absent legacy fields.
func ValidateRecord(r Record, legacy bool) error {
	f := r.Fields
	// context_ref belongs only to packet wire records, never expanded values.
	if _, ok := f[19]; ok {
		return Corrupt
	}
	if _, e := EncodeFields(r.Context); len(r.Context) > 0 && e != nil {
		return e
	}
	if e := types(r.Context, []uint32{1, 15, 16, 17}, nil, []uint32{18}, nil, nil); e != nil {
		return e
	}
	context := r.Context.Clone()
	if context == nil {
		context = Fields{}
	}
	for _, k := range attribution {
		if v, ok := f[k]; ok {
			context[k] = v
		}
	}
	if e := schema(context, map[uint32]bool{0: true, 1: true, 15: true, 16: true, 17: true, 18: true}); e != nil {
		return e
	}
	b, e := EncodeFields(f)
	if e != nil {
		return e
	}
	if len(b) > MaxRecord {
		return LimitExceeded
	}
	if e = schema(f, ids(24)); e != nil {
		return e
	}
	if e = validateRecordAux(f); e != nil {
		return e
	}
	if !legacy {
		// Attribution can be unknown before a reflector/route result exists.
		// Presence remains mandatory; null never substitutes a packet endpoint.
		if _, ok := f[14]; !ok {
			return Corrupt
		}
		if e = require(f, 1, 2, 3, 4, 5, 6, 10, 11, 12); e != nil {
			return e
		}
	}
	for _, k := range []uint32{1, 15, 16, 17, 20, 21} {
		if e = checkType[string](f, k); e != nil {
			return e
		}
	}
	for _, k := range []uint32{7, 8} {
		if e = checkType[uint32](f, k); e != nil {
			return e
		}
	}
	if e = checkType[uint16](f, 9); e != nil {
		return e
	}
	if e = checkType[int64](f, 18); e != nil {
		return e
	}
	if e = checkType[uint64](f, 11); e != nil {
		return e
	}
	if e = timeField(f, 2); e != nil {
		return e
	}
	if e = digestField(f, 12); e != nil {
		return e
	}
	if e = enum(f, 3, 1, 2, 3, 254); e != nil {
		return e
	}
	if e = enum(f, 10, 1, 2, 254); e != nil {
		return e
	}
	for _, pair := range [][2]uint32{{3, 20}, {10, 21}} {
		v, e := Get[uint64](f, pair[0])
		if e != nil {
			return e
		}
		_, has := f[pair[1]]
		if v.Present && !v.Null && v.Value == 254 {
			if e = require(f, pair[1]); e != nil {
				return e
			}
		} else if has {
			return Corrupt
		}
	}
	for _, k := range []uint32{4, 5, 14, 6} {
		v, e := Get[Fields](f, k)
		if e != nil {
			return e
		}
		if v.Present && !v.Null {
			if k == 14 {
				e = validateAddress(v.Value, legacy)
			} else if k == 6 {
				e = validateFlags(v.Value)
			} else {
				e = validateEndpoint(v.Value, legacy)
			}
			if e != nil {
				return e
			}
		}
	}
	if !legacy {
		p, _ := uintAt(f, 3)
		if p == 254 {
			return UnsupportedEnum
		}
		flags, _ := Get[Fields](f, 6)
		kind, _ := uintAt(flags.Value, 1)
		if p == 1 && kind != 1 || p == 2 && kind != 3 || p == 3 && kind != 2 {
			return Corrupt
		}
		for _, k := range []uint32{4, 5} {
			v, _ := Get[Fields](f, k)
			port, _ := Get[uint16](v.Value, 2)
			if p == 3 && port.Present || p != 3 && (!port.Present || port.Null) {
				return Corrupt
			}
		}
	}
	head, e := Get[[]byte](f, 13)
	if e != nil {
		return e
	}
	length, e := Get[uint64](f, 11)
	if e != nil {
		return e
	}
	status, e := Get[uint64](f, 10)
	if e != nil {
		return e
	}
	digest, e := Get[[]byte](f, 12)
	if e != nil {
		return e
	}
	if length.Present && !length.Null && uint64(len(head.Value)) > length.Value {
		return Corrupt
	}
	if status.Present && !status.Null && status.Value == 1 && length.Present && !length.Null && digest.Present && !digest.Null {
		sum := sha256.Sum256(head.Value)
		if uint64(len(head.Value)) != length.Value || !bytes.Equal(sum[:], digest.Value) {
			return Corrupt
		}
	}
	if !legacy && status.Value == 2 && (uint64(len(head.Value)) >= length.Value || len(head.Value) > 4096) {
		return Corrupt
	}
	return nil
}
