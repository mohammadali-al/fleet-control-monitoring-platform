package legacy

import (
	"encoding/json"
	"fmt"

	fev "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

func jsonValue(raw fev.Raw, depth int) (json.RawMessage, error) {
	if depth > 16 {
		return nil, fev.LimitExceeded
	}
	wrapper := fev.Fields{1: raw}
	a, e := fev.Get[[]fev.Raw](wrapper, 1)
	if e != nil || len(a.Value) != 2 {
		return nil, fev.Corrupt
	}
	k, e := fev.Get[uint64](fev.Fields{1: a.Value[0]}, 1)
	if e != nil {
		return nil, e
	}
	v := fev.Fields{1: a.Value[1]}
	switch k.Value {
	case 0:
		if len(a.Value[1]) != 1 || a.Value[1][0] != 0xf6 {
			return nil, fev.Corrupt
		}
		return json.RawMessage("null"), nil
	case 1:
		x, e := fev.Get[bool](v, 1)
		if e != nil || x.Null {
			return nil, fev.Corrupt
		}
		return encode(x.Value)
	case 2:
		x, e := fev.Get[string](v, 1)
		if e != nil || x.Null {
			return nil, fev.Corrupt
		}
		value, e := parse([]byte(x.Value))
		if e != nil {
			return nil, e
		}
		if _, ok := value.(json.Number); !ok {
			return nil, fev.Corrupt
		}
		return json.RawMessage(x.Value), nil
	case 3:
		x, e := fev.Get[string](v, 1)
		if e != nil || x.Null {
			return nil, fev.Corrupt
		}
		return encode(x.Value)
	case 4:
		x, e := fev.Get[[]fev.Raw](v, 1)
		if e != nil || x.Null {
			return nil, fev.Corrupt
		}
		out := make([]json.RawMessage, len(x.Value))
		for i, b := range x.Value {
			out[i], e = jsonValue(b, depth+1)
			if e != nil {
				return nil, e
			}
		}
		return encode(out)
	case 5:
		x, e := fev.Get[map[string]fev.Raw](v, 1)
		if e != nil || x.Null {
			return nil, fev.Corrupt
		}
		out := DTO{}
		for k, b := range x.Value {
			out[k], e = jsonValue(b, depth+1)
			if e != nil {
				return nil, e
			}
		}
		return encode(out)
	}
	return nil, fmt.Errorf("%w: JSON value kind", fev.Corrupt)
}
