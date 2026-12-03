// Package legacy supplies explicit bounded adapters for legacy evidence JSON.
// It has no dependency on Fleet's capture, archive or channel packages and never
// walks a directory, activates storage, or writes JSON evidence to a file.
package legacy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf8"

	fev "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

type DTO map[string]json.RawMessage

func encode(v any) (json.RawMessage, error) { b, e := json.Marshal(v); return b, e }
func parse(b []byte) (any, error) {
	if !utf8.Valid(b) {
		return nil, fev.Corrupt
	}
	if len(b) > fev.MaxRecord {
		return nil, fev.LimitExceeded
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, e := parseValue(d, 0)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, fev.Corrupt
	}
	return v, nil
}
func parseValue(d *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, fev.LimitExceeded
	}
	t, e := d.Token()
	if e != nil {
		return nil, fev.Corrupt
	}
	if delim, ok := t.(json.Delim); ok {
		switch delim {
		case '{':
			m := map[string]any{}
			for d.More() {
				if len(m) >= 256 {
					return nil, fev.LimitExceeded
				}
				key, e := d.Token()
				if e != nil {
					return nil, fev.Corrupt
				}
				k, ok := key.(string)
				if !ok {
					return nil, fev.Corrupt
				}
				if _, ok = m[k]; ok {
					return nil, fev.Corrupt
				}
				v, e := parseValue(d, depth+1)
				if e != nil {
					return nil, e
				}
				m[k] = v
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return nil, fev.Corrupt
			}
			return m, nil
		case '[':
			a := []any{}
			for d.More() {
				if len(a) >= 16384 {
					return nil, fev.LimitExceeded
				}
				v, e := parseValue(d, depth+1)
				if e != nil {
					return nil, e
				}
				a = append(a, v)
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return nil, fev.Corrupt
			}
			return a, nil
		}
		return nil, fev.Corrupt
	}
	return t, nil
}
func object(b []byte) (DTO, error) {
	v, e := parse(b)
	if e != nil {
		return nil, e
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fev.Corrupt
	}
	out := DTO{}
	for k, v := range m {
		b, e := json.Marshal(v)
		if e != nil {
			return nil, e
		}
		out[k] = b
	}
	return out, nil
}

// toValue preserves arbitrary JSON numbers as their validated exact lexemes.
func toValue(v any) (any, error) {
	switch v := v.(type) {
	case nil:
		return []any{uint64(0), nil}, nil
	case bool:
		return []any{uint64(1), v}, nil
	case json.Number:
		return []any{uint64(2), string(v)}, nil
	case string:
		return []any{uint64(3), v}, nil
	case []any:
		a := make([]any, len(v))
		for i, x := range v {
			n, e := toValue(x)
			if e != nil {
				return nil, e
			}
			a[i] = n
		}
		return []any{uint64(4), a}, nil
	case map[string]any:
		m := map[string]any{}
		for k, x := range v {
			n, e := toValue(x)
			if e != nil {
				return nil, e
			}
			m[k] = n
		}
		return []any{uint64(5), m}, nil
	}
	return nil, fev.Corrupt
}
func extras(f fev.Fields, id uint32, m DTO) error {
	if len(m) == 0 {
		return nil
	}
	out := map[string]any{}
	for k, b := range m {
		v, e := parse(b)
		if e != nil {
			return e
		}
		n, e := toValue(v)
		if e != nil {
			return e
		}
		out[k] = n
	}
	return f.Set(id, out)
}
func decodeAs[T any](b []byte) (T, error) {
	var v T
	e := json.Unmarshal(b, &v)
	if e != nil {
		return v, fev.Corrupt
	}
	return v, nil
}
func set(f fev.Fields, id uint32, v any) error { return f.Set(id, v) }
func isNull(b []byte) bool                     { return bytes.Equal(bytes.TrimSpace(b), []byte("null")) }
func number(b []byte, signed bool) (any, error) {
	if signed {
		v, e := strconv.ParseInt(string(b), 10, 64)
		if e != nil {
			return nil, fev.Corrupt
		}
		return v, nil
	}
	v, e := strconv.ParseUint(string(b), 10, 64)
	if e != nil {
		return nil, fev.Corrupt
	}
	return v, nil
}

// rawValue reads at most max bytes BEFORE using encoding/json, including strings.
func rawValue(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	depth := 0
	quoted, escaped := false, false
	started := false
	for {
		b, e := r.Peek(1)
		if e != nil {
			if e == io.EOF && started && !quoted && depth == 0 {
				return out, nil
			}
			return nil, fev.Truncated
		}
		c := b[0]
		if !started {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				_, _ = r.ReadByte()
				continue
			}
			started = true
		} else if !quoted && depth == 0 && (c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n') {
			return out, nil
		}
		_, _ = r.ReadByte()
		out = append(out, c)
		if len(out) > max {
			return nil, fev.LimitExceeded
		}
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
				if depth == 0 {
					return out, nil
				}
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '[', '{':
			depth++
			if depth > 16 {
				return nil, fev.LimitExceeded
			}
		case ']', '}':
			depth--
			if depth < 0 {
				return nil, fev.Corrupt
			}
			if depth == 0 {
				return out, nil
			}
		}
	}
}
func punctuation(r *bufio.Reader, want byte) error {
	for {
		c, e := r.ReadByte()
		if e != nil {
			return fev.Truncated
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c != want {
			return fev.Corrupt
		}
		return nil
	}
}
func peek(r *bufio.Reader) (byte, error) {
	for {
		b, e := r.Peek(1)
		if e != nil {
			return 0, e
		}
		if b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t' {
			_, _ = r.ReadByte()
			continue
		}
		return b[0], nil
	}
}

// tokenStream streams one selected top-level array without loading it. Other
// members remain bounded and retain duplicate detection and exact number values.
type tokenStream struct {
	ctx                               context.Context
	r                                 *bufio.Reader
	array                             string
	top                               DTO
	seen                              map[string]bool
	first, inArray, arrayFirst, ended bool
	items                             uint64
	limit                             uint64
	listPresent, listNull             bool
}

func newStream(ctx context.Context, r io.Reader, array string, limit uint64) (*tokenStream, error) {
	s := &tokenStream{ctx: ctx, r: bufio.NewReaderSize(r, 64<<10), array: array, top: DTO{}, seen: map[string]bool{}, first: true, limit: limit}
	if e := punctuation(s.r, '{'); e != nil {
		return nil, e
	}
	return s, nil
}
func (s *tokenStream) next() ([]byte, error) {
	for {
		if e := s.ctx.Err(); e != nil {
			return nil, e
		}
		if s.ended {
			return nil, io.EOF
		}
		if s.inArray {
			c, e := peek(s.r)
			if e != nil {
				return nil, fev.Truncated
			}
			if c == ']' {
				_, _ = s.r.ReadByte()
				s.inArray = false
				continue
			}
			if !s.arrayFirst {
				if e = punctuation(s.r, ','); e != nil {
					return nil, e
				}
				c, e = peek(s.r)
				if e != nil || c == ']' {
					return nil, fev.Corrupt
				}
			}
			s.arrayFirst = false
			b, e := rawValue(s.r, fev.MaxRow)
			if e != nil {
				return nil, e
			}
			if _, e = parse(b); e != nil {
				return nil, e
			}
			s.items++
			if s.items > s.limit {
				return nil, fev.LimitExceeded
			}
			return b, nil
		}
		c, e := peek(s.r)
		if e != nil {
			return nil, fev.Truncated
		}
		if c == '}' {
			_, _ = s.r.ReadByte()
			if _, e = peek(s.r); e != io.EOF {
				return nil, fev.Corrupt
			}
			s.ended = true
			return nil, io.EOF
		}
		if !s.first {
			if e = punctuation(s.r, ','); e != nil {
				return nil, e
			}
		}
		s.first = false
		key, e := rawValue(s.r, fev.MaxRow)
		if e != nil {
			return nil, e
		}
		name, e := decodeAs[string](key)
		if e != nil {
			return nil, e
		}
		if len(s.seen) >= 256 || s.seen[name] {
			return nil, fev.Corrupt
		}
		s.seen[name] = true
		if e = punctuation(s.r, ':'); e != nil {
			return nil, e
		}
		if name == s.array {
			s.listPresent = true
			c, e := peek(s.r)
			if e != nil {
				return nil, e
			}
			if c == '[' {
				_, _ = s.r.ReadByte()
				s.inArray = true
				s.arrayFirst = true
				continue
			}
			b, e := rawValue(s.r, 8)
			if e != nil {
				return nil, e
			}
			if !isNull(b) {
				return nil, fev.Corrupt
			}
			s.listNull = true
			continue
		}
		b, e := rawValue(s.r, fev.MaxRow)
		if e != nil {
			return nil, e
		}
		if _, e = parse(b); e != nil {
			return nil, e
		}
		s.top[name] = b
		total := 0
		for k, v := range s.top {
			total += len(k) + len(v)
		}
		if total > fev.MaxRow {
			return nil, fev.LimitExceeded
		}
	}
}
