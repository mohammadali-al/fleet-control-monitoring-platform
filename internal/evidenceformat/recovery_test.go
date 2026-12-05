package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"runtime"
	"syscall"
	"testing"
)

func TestRecoveryLargeContextStreamsAndRejectsWholeCorruptBlock(t *testing.T) {
	// The encoded block is small, but retaining all expanded contexts would use
	// 1GiB. Observe live heap during the streaming callback, not total allocation.
	ctx := context.Background()
	var dst bytes.Buffer
	w, e := NewWriter(ctx, &dst, Header{}, WriterOptions{Legacy: true, Limits: Limits{BlockTarget: MaxDecoded}}, func() (Scratch, error) { return &recoveryMemoryScratch{}, nil })
	if e != nil {
		t.Fatal(e)
	}
	extra, _ := NewFields(map[uint32]any{2048: bytes.Repeat([]byte("c"), 63000)})
	for i := 0; i < MaxRecords; i++ {
		if e = w.Append(Record{Fields: Fields{}, Context: extra}); e != nil {
			t.Fatal(e)
		}
	}
	if e = w.FlushBlock(); e != nil {
		t.Fatal(e)
	}
	w.Abort()
	raw := append([]byte(nil), dst.Bytes()...)
	emitted := 0
	var peak uint64
	result, e := RecoverBlocks(ctx, bytes.NewReader(raw), Limits{}, func() (Scratch, error) { return &recoveryMemoryScratch{}, nil }, func(r Record) error {
		emitted++
		if emitted%512 == 0 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak {
				peak = m.HeapAlloc
			}
		}
		if len(r.Context[2048]) < 63000 {
			t.Fatal("context lost")
		}
		return nil
	})
	if e != nil || result.Records != MaxRecords || emitted != MaxRecords {
		t.Fatalf("recovery %+v emitted%d err%v", result, emitted, e)
	}
	if peak > 128<<20 {
		t.Fatalf("expanded block retained: live heap %d", peak)
	}
	// Corrupt the LAST record semantically while restoring compressed/frame hashes.
	// The shared parser must validate the entire block before emitting its first.
	head := raw[HeaderSize : HeaderSize+FrameSize]
	fr, e := parseFrame(head)
	if e != nil {
		t.Fatal(e)
	}
	body, e := decodeBlock(raw[HeaderSize+FrameSize:], fr.u)
	if e != nil {
		t.Fatal(e)
	}
	body[len(body)-1] = 0xff
	z, e := newEncoder()
	if e != nil {
		t.Fatal(e)
	}
	compressed := z.EncodeAll(body, nil)
	z.Close()
	fr.c = uint64(len(compressed))
	fr.digest = sha256.Sum256(compressed)
	damaged := append(append(append([]byte{}, raw[:HeaderSize]...), frameBytes(fr)...), compressed...)
	emitted = 0
	result, e = RecoverBlocks(ctx, bytes.NewReader(damaged), Limits{}, func() (Scratch, error) { return &recoveryMemoryScratch{}, nil }, func(Record) error { emitted++; return nil })
	if e != nil || emitted != 0 || result.TailError == nil {
		t.Fatalf("corrupt last record emitted: %d %+v %v", emitted, result, e)
	}
}

// Finite synthetic scratch; this fixture holds only bounded summary rows.
type recoveryMemoryScratch struct {
	data []byte
	pos  int64
}

func (s *recoveryMemoryScratch) Write(b []byte) (int, error) {
	end := s.pos + int64(len(b))
	if end > 32<<20 {
		return 0, LimitExceeded
	}
	if int(end) > len(s.data) {
		s.data = append(s.data, make([]byte, int(end)-len(s.data))...)
	}
	copy(s.data[s.pos:], b)
	s.pos = end
	return len(b), nil
}
func (s *recoveryMemoryScratch) Read(b []byte) (int, error) {
	if s.pos >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := copy(b, s.data[s.pos:])
	s.pos += int64(n)
	return n, nil
}
func (s *recoveryMemoryScratch) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.pos = off
	case io.SeekCurrent:
		s.pos += off
	case io.SeekEnd:
		s.pos = int64(len(s.data)) + off
	}
	return s.pos, nil
}
func (s *recoveryMemoryScratch) Close() error { s.data = nil; return nil }

type recoveryReadError struct {
	r         io.Reader
	remaining int
	err       error
}

func (r *recoveryReadError) Read(b []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, r.err
	}
	if len(b) > r.remaining {
		b = b[:r.remaining]
	}
	n, e := r.r.Read(b)
	r.remaining -= n
	return n, e
}
func TestRecoveryOperationalErrorsPropagate(t *testing.T) {
	var dst bytes.Buffer
	factory := func() (Scratch, error) { return &recoveryMemoryScratch{}, nil }
	w, e := NewWriter(context.Background(), &dst, Header{}, WriterOptions{Legacy: true}, factory)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.Append(Record{Fields: Fields{}}); e != nil {
		t.Fatal(e)
	}
	if e = w.FlushBlock(); e != nil {
		t.Fatal(e)
	}
	w.Abort()
	raw := dst.Bytes()
	for _, failure := range []error{syscall.ENOSPC, syscall.EIO, context.Canceled, LimitExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			_, e := RecoverBlocks(context.Background(), bytes.NewReader(raw), Limits{}, func() (Scratch, error) { return nil, failure }, func(Record) error { return nil })
			if !errors.Is(e, failure) {
				t.Fatalf("operational failure converted to tail damage: %v", e)
			}
		})
	}
	_, e = RecoverBlocks(context.Background(), &recoveryReadError{r: bytes.NewReader(raw), remaining: len(raw), err: syscall.EIO}, Limits{}, factory, func(Record) error { return nil })
	if !errors.Is(e, syscall.EIO) {
		t.Fatal("EIO swallowed", e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, e = RecoverBlocks(ctx, bytes.NewReader(raw), Limits{}, factory, func(Record) error { return nil })
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
