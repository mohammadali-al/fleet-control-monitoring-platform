package evidenceformat

func types(f Fields, strings, unsigned, signed, times, digests []uint32) error {
	for _, k := range strings {
		if e := checkType[string](f, k); e != nil {
			return e
		}
	}
	for _, k := range unsigned {
		if e := checkType[uint64](f, k); e != nil {
			return e
		}
	}
	for _, k := range signed {
		if e := checkType[int64](f, k); e != nil {
			return e
		}
	}
	for _, k := range times {
		if e := timeField(f, k); e != nil {
			return e
		}
	}
	for _, k := range digests {
		if e := digestField(f, k); e != nil {
			return e
		}
	}
	return nil
}
func validatePolicy(f Fields) error {
	if e := schema(f, ids(6)); e != nil {
		return e
	}
	if e := types(f, []uint32{4, 5}, []uint32{2, 3}, nil, nil, nil); e != nil {
		return e
	}
	if e := checkType[bool](f, 6); e != nil {
		return e
	}
	return enum(f, 1, 1, 2, 3)
}
func validateProvenance(f Fields, inside bool) error {
	if e := schema(f, ids(18, 254)); e != nil {
		return e
	}
	if inside {
		if _, ok := f[5]; ok {
			return Corrupt
		}
	}
	if e := types(f, []uint32{2, 15, 16}, []uint32{3, 9, 11, 12, 17, 18}, nil, nil, []uint32{4, 5, 6, 10, 13, 14}); e != nil {
		return e
	}
	if e := enum(f, 1, 1, 2); e != nil {
		return e
	}
	if e := enum(f, 18, 1, 2, 3); e != nil {
		return e
	}
	return version(f, 8)
}
func validateIndexRow(kind uint64, f Fields) error {
	var e error
	switch kind {
	case 1:
		if e = schema(f, ids(12)); e != nil {
			return e
		}
		if e = require(f, 1, 2, 3, 4, 5, 6, 7, 8); e != nil {
			return e
		}
		return types(f, nil, []uint32{1, 2, 3, 4, 5, 6, 7}, nil, []uint32{9, 10, 11, 12}, []uint32{8})
	case 2:
		if e = schema(f, ids(14)); e != nil {
			return e
		}
		if e = require(f, 2, 3, 4, 13, 14); e != nil {
			return e
		}
		if e = types(f, []uint32{1}, []uint32{2, 3, 4, 5, 10, 11, 13, 14}, nil, []uint32{6, 7, 8, 9}, nil); e != nil {
			return e
		}
		if e = enum(f, 2, 1, 2, 3); e != nil {
			return e
		}
		state, _ := uintAt(f, 2)
		if state != 3 && !null(f, 1) || state == 3 && null(f, 1) {
			return Corrupt
		}
		if e = enum(f, 11, 1, 2, 3); e != nil {
			return e
		}
		return policyField(f, 12)
	case 3:
		if e = schema(f, ids(9)); e != nil {
			return e
		}
		if e = require(f, 1, 2, 3, 4, 5, 6); e != nil {
			return e
		}
		var bucket []Raw
		if e = dec.Unmarshal(f[1], &bucket); e != nil || len(bucket) != 2 {
			return Corrupt
		}
		bf, e := bucketFields(f[1])
		if e != nil {
			return e
		}
		if e = types(bf, []uint32{1}, []uint32{2}, nil, nil, nil); e != nil {
			return e
		}
		if e = enum(bf, 2, 1, 2, 3); e != nil {
			return e
		}
		var proto []Raw
		if e = dec.Unmarshal(f[2], &proto); e != nil || len(proto) != 2 {
			return Corrupt
		}
		pf := Fields{3: proto[0]}
		n, e := uintAt(pf, 3)
		if e != nil {
			return e
		}
		if n == 254 {
			pf[20] = proto[1]
		}
		if _, e = protocolText(pf); e != nil {
			return e
		}
		for _, k := range []uint32{3, 4} {
			v, e := Get[Fields](f, k)
			if e != nil {
				return e
			}
			if e = validateEndpoint(v.Value, true); e != nil {
				return e
			}
		}
		return types(f, nil, []uint32{5, 6, 7}, nil, []uint32{8, 9}, nil)
	case 4:
		if e = schema(f, ids(5)); e != nil {
			return e
		}
		if e = require(f, 1, 2, 3, 4); e != nil {
			return e
		}
		bf, e := bucketFields(f[1])
		if e != nil {
			return e
		}
		if e = enum(bf, 2, 1, 2, 3); e != nil {
			return e
		}
		return types(f, nil, []uint32{3, 4, 5}, []uint32{2}, nil, nil)
	case 5:
		return validateProvenance(f, true)
	case 6:
		if e = schema(f, ids(20)); e != nil {
			return e
		}
		if e = require(f, 1, 3, 4, 11, 13, 14, 15, 16, 17, 18, 19, 20); e != nil {
			return e
		}
		if e = types(f, []uint32{2}, []uint32{3, 4, 5, 10, 11, 17, 18, 20}, nil, []uint32{6, 7, 8, 9}, []uint32{1}); e != nil {
			return e
		}
		for _, k := range []uint32{15, 16} {
			if e = checkType[bool](f, k); e != nil {
				return e
			}
		}
		if e = version(f, 14); e != nil {
			return e
		}
		if e = version(f, 19); e != nil {
			return e
		}
		if e = enum(f, 11, 1, 2, 3); e != nil {
			return e
		}
		if e = policyField(f, 12); e != nil {
			return e
		}
		if v, _ := uintAt(f, 17); v != 1 {
			return UnsupportedFeature
		}
		return nil
	}
	return UnsupportedFeature
}
func policyField(f Fields, k uint32) error {
	v, e := Get[Fields](f, k)
	if e != nil {
		return e
	}
	if v.Present && !v.Null {
		return validatePolicy(v.Value)
	}
	return nil
}
func validateDocumentRow(doc, kind uint64, f Fields) error {
	if kind == 4 {
		return validateProvenance(f, false)
	}
	switch kind {
	case 1:
		if doc == 3 {
			if e := schema(f, ids(30, 254)); e != nil {
				return e
			}
			if e := types(f, []uint32{2, 3, 4, 5, 7, 8, 9, 19, 20}, []uint32{1, 10, 15, 16, 22, 24, 25, 27, 28}, []uint32{6, 14}, []uint32{11, 12, 13}, []uint32{18, 23}); e != nil {
				return e
			}
			if e := enum(f, 10, 1, 2, 3, 254); e != nil {
				return e
			}
			mode, _ := Get[uint64](f, 10)
			if mode.Present && !mode.Null && mode.Value == 254 {
				if e := require(f, 20); e != nil {
					return e
				}
			} else if _, ok := f[20]; ok {
				return Corrupt
			}
			if e := version(f, 21); e != nil {
				return e
			}
			if e := enum(f, 22, 1); e != nil {
				return e
			}
			if e := checkType[bool](f, 29); e != nil {
				return e
			}
			if e := policyField(f, 26); e != nil {
				return e
			}
			return listField(f, 17)
		}
		if e := schema(f, ids(9, 254)); e != nil {
			return e
		}
		if e := types(f, []uint32{3}, []uint32{2, 4, 6, 7}, nil, nil, []uint32{5}); e != nil {
			return e
		}
		if e := version(f, 1); e != nil {
			return e
		}
		if e := enum(f, 6, 1, 2); e != nil {
			return e
		}
		if e := listField(f, 8); e != nil {
			return e
		}
		return listField(f, 9)
	case 2:
		if doc == 3 {
			return Corrupt
		}
		v, e := Get[uint64](f, 253)
		if e != nil {
			return e
		}
		if !v.Present || v.Null {
			return Corrupt
		}
		if v.Value == 1 {
			if e = schema(f, ids(3, 253)); e != nil {
				return e
			}
			if e = require(f, 1, 2, 3); e != nil {
				return e
			}
			if e = types(f, nil, []uint32{1, 2}, nil, nil, nil); e != nil {
				return e
			}
			a, e := Get[[]string](f, 3)
			if e != nil {
				return e
			}
			if len(a.Value) > 256 {
				return LimitExceeded
			}
			return nil
		}
		if v.Value != 0 {
			return UnsupportedEnum
		}
		if e = schema(f, ids(24, 253, 254)); e != nil {
			return e
		}
		if e = types(f, []uint32{1, 2, 11, 19, 21}, []uint32{4, 5, 6, 9, 10, 13, 22}, nil, []uint32{7, 8, 17, 18}, []uint32{3, 12, 16, 23, 24}); e != nil {
			return e
		}
		if e = enum(f, 10, 1, 2, 254); e != nil {
			return e
		}
		if e = enum(f, 13, 1, 2); e != nil {
			return e
		}
		for _, k := range []uint32{14, 15} {
			if e = version(f, k); e != nil {
				return e
			}
		}
		a, e := Get[[]string](f, 20)
		if e != nil {
			return e
		}
		if len(a.Value) > 256 {
			return LimitExceeded
		}
		return nil
	case 3:
		if doc != 3 {
			return Corrupt
		}
		if e := schema(f, ids(3)); e != nil {
			return e
		}
		if e := require(f, 1, 2); e != nil {
			return e
		}
		return types(f, nil, []uint32{1}, nil, nil, []uint32{2, 3})
	case 5:
		if doc == 3 {
			return Corrupt
		}
		if e := schema(f, ids(6)); e != nil {
			return e
		}
		return types(f, []uint32{1, 2}, []uint32{4, 5}, nil, nil, []uint32{3, 6})
	}
	return UnsupportedFeature
}
func listField(f Fields, k uint32) error {
	v, e := Get[Fields](f, k)
	if e != nil {
		return e
	}
	if !v.Present || v.Null {
		return nil
	}
	if e = schema(v.Value, ids(2)); e != nil {
		return e
	}
	n, e := uintAt(v.Value, 1)
	if e != nil {
		return e
	}
	if n == 0 {
		if !null(v.Value, 2) {
			return Corrupt
		}
	} else {
		if _, e = uintAt(v.Value, 2); e != nil {
			return e
		}
	}
	return nil
}

func indexKnown(kind uint64) map[uint32]bool {
	switch kind {
	case 1:
		return ids(12)
	case 2:
		return ids(14)
	case 3:
		return ids(9)
	case 4:
		return ids(5)
	case 5:
		return ids(18, 254)
	case 6:
		return ids(20)
	}
	return nil
}

// mergeExtensions is deliberately strict: callers cannot override generated facts.
func mergeExtensions(dst, extra Fields, known map[uint32]bool) error {
	for k, v := range extra {
		if known[k] || k == 255 || k == ^uint32(0) {
			return UnsupportedFeature
		}
		if e := preflight(v, MaxRecord); e != nil {
			return e
		}
		dst[k] = append(Raw(nil), v...)
	}
	return nil
}
