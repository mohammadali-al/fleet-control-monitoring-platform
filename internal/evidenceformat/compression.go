package evidenceformat

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/klauspost/compress/zstd"
	stdzstd "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat/internal/stdzstd"
)

// Only encoder APIs from klauspost are allowed. Decoding uses the licensed stdlib copy.
func newEncoder() (*zstd.Encoder, error) {
	return newEncoderLevel(1)
}
func newEncoderLevel(level int) (*zstd.Encoder, error) {
	if level == 0 {
		level = 1
	}
	if level < 1 || level > 3 {
		return nil, LimitExceeded
	}
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)), zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(MaxDecoded), zstd.WithEncoderCRC(true), zstd.WithSingleSegment(true))
}

// GuardZstd validates exact one-frame framing before the entropy decoder allocates.
func GuardZstd(b []byte, u uint64) error {
	if len(b) < 6 || len(b) > MaxStored || u > MaxDecoded {
		return LimitExceeded
	}
	if binary.LittleEndian.Uint32(b) != 0xfd2fb528 {
		return Corrupt
	}
	d := b[4]
	if d&0x1b != 0 || d&4 == 0 {
		return UnsupportedFeature
	}
	p := 5
	single := d&32 != 0
	var window uint64
	if !single {
		if p >= len(b) {
			return Truncated
		}
		w := b[p]
		p++
		window = uint64(1) << (uint(w>>3) + 10)
		window += window / 8 * uint64(w&7)
		if window > MaxDecoded {
			return LimitExceeded
		}
	}
	size := []int{0, 2, 4, 8}[d>>6]
	if single && size == 0 {
		size = 1
	}
	if size == 0 {
		return Corrupt
	}
	if size > len(b)-p {
		return Truncated
	}
	var content uint64
	for i := 0; i < size; i++ {
		content |= uint64(b[p+i]) << uint(8*i)
	}
	p += size
	if size == 2 {
		content += 256
	}
	if content != u {
		return Corrupt
	}
	if single && content > MaxDecoded {
		return LimitExceeded
	}
	for {
		if len(b)-p < 3 {
			return Truncated
		}
		v := uint32(b[p]) | uint32(b[p+1])<<8 | uint32(b[p+2])<<16
		p += 3
		last := v&1 != 0
		typ := (v >> 1) & 3
		n := int(v >> 3)
		if n > 128<<10 {
			return Corrupt
		}
		if typ == 3 {
			return Corrupt
		}
		if typ == 1 {
			n = 1
		}
		if n > len(b)-p {
			return Truncated
		}
		p += n
		if last {
			break
		}
	}
	if len(b)-p != 4 {
		return Corrupt
	}
	return nil
}
func decodeBlock(b []byte, u uint64) ([]byte, error) {
	if e := GuardZstd(b, u); e != nil {
		return nil, e
	}
	r := stdzstd.NewReader(bytes.NewReader(b))
	out, e := io.ReadAll(io.LimitReader(r, int64(u)+1))
	if e != nil {
		return nil, Corrupt
	}
	if uint64(len(out)) != u {
		return nil, Corrupt
	}
	var x [1]byte
	n, e := r.Read(x[:])
	if n != 0 || e != io.EOF {
		return nil, Corrupt
	}
	return out, nil
}
