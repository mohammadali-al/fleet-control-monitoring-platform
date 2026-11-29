package monitor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// T-0090: reliable delivery (ack after persist, checksum, idempotent re-sends,
// the 10-minute stop).

var t0 = time.Unix(1_700_000_000, 0).UTC()

func batchEnv(t *testing.T, b Batch) channel.Envelope {
	t.Helper()
	env, err := channel.NewEnvelope(channel.TypeMonData, "mon-x", b)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func goodBatch(t *testing.T, seq uint64, session string, from, n int) Batch {
	t.Helper()
	var rs []probe.Result
	for i := range n {
		rs = append(rs, result("mj-1/tcp", from+i))
	}
	sum, err := Checksum(rs)
	if err != nil {
		t.Fatal(err)
	}
	return Batch{Seq: seq, Session: session, Sum: sum, Results: rs}
}

// failingSink fails a configurable number of writes, then works.
type failingSink struct {
	MemorySink
	mu       sync.Mutex
	failures int
	writes   int
}

func (s *failingSink) Write(ctx context.Context, smp []Sample) error {
	s.mu.Lock()
	s.writes++
	if s.failures > 0 {
		s.failures--
		s.mu.Unlock()
		return errors.New("store unreachable")
	}
	s.mu.Unlock()
	return s.MemorySink.Write(ctx, smp)
}

func TestAckOnlyAfterDurablePersistAndEchoesChecksum(t *testing.T) {
	sink := &failingSink{failures: 1}
	ing := NewIngestor(sink, nil)
	b := goodBatch(t, 1, "s1", 0, 3)
	env := batchEnv(t, b)

	// The persist fails: a NAK, nothing stored, batch not marked persisted.
	ack, err := ing.Process(context.Background(), "mon-a", env)
	if err == nil || ack == nil || ack.OK || ack.Error == "" {
		t.Fatalf("persist failure must NAK: ack=%+v err=%v", ack, err)
	}
	if ack.Seq != 1 || ack.Session != "s1" || ack.Sum != b.Sum {
		t.Errorf("NAK does not echo the batch: %+v", ack)
	}
	if len(sink.Samples()) != 0 {
		t.Fatal("samples stored although the write failed")
	}

	// The re-send persists and is acked OK, echoing Seq + checksum.
	ack, err = ing.Process(context.Background(), "mon-a", env)
	if err != nil || ack == nil || !ack.OK || ack.Duplicate {
		t.Fatalf("re-send must be acked OK: ack=%+v err=%v", ack, err)
	}
	if ack.Seq != 1 || ack.Sum != b.Sum {
		t.Errorf("ack does not echo seq+checksum: %+v", ack)
	}
	if len(sink.Samples()) != 3 {
		t.Errorf("stored %d samples, want 3", len(sink.Samples()))
	}
}

func TestChecksumMismatchIsNakedAndNotPersisted(t *testing.T) {
	sink := &MemorySink{}
	ing := NewIngestor(sink, nil)
	b := goodBatch(t, 1, "s1", 0, 3)
	b.Results[1].Latency += time.Millisecond // corrupted after the checksum was taken
	ack, err := ing.Process(context.Background(), "mon-a", batchEnv(t, b))
	if err == nil || ack == nil || ack.OK {
		t.Fatalf("mismatch must NAK: ack=%+v err=%v", ack, err)
	}
	if len(sink.Samples()) != 0 {
		t.Fatal("a batch failing its checksum was persisted")
	}
	// A NAKed Seq is not remembered: the corrected re-send is stored.
	good := goodBatch(t, 1, "s1", 0, 3)
	if ack, err := ing.Process(context.Background(), "mon-a", batchEnv(t, good)); err != nil || !ack.OK || ack.Duplicate {
		t.Fatalf("clean re-send: ack=%+v err=%v", ack, err)
	}
	if len(sink.Samples()) != 3 {
		t.Errorf("stored %d, want 3", len(sink.Samples()))
	}
}

func TestChecksumSurvivesTheWire(t *testing.T) {
	// A batch built by the flusher must verify on the server for awkward
	// content too (html characters, fractions, optional fields, answers).
	rs := []probe.Result{
		{TargetID: "t<&>", Type: probe.TypeHTTP, Time: t0.Add(123456789 * time.Nanosecond), OK: false, Error: "a   <b> & \"q\"", Status: 502, Loss: 0.3333333333333333},
		{TargetID: "d", Type: probe.TypeDNS, Time: t0.In(time.FixedZone("x", 3600)), OK: true, Answer: []string{"1.2.3.4"}},
	}
	sum, err := Checksum(rs)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := NewIngestor(&MemorySink{}, nil).Process(context.Background(), "a", batchEnv(t, Batch{Seq: 1, Session: "s", Sum: sum, Results: rs}))
	if err != nil || !ack.OK {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
}

func TestResentBatchIsIdempotentSeqSkipAndNewSessionResets(t *testing.T) {
	sink := &MemorySink{}
	ing := NewIngestor(sink, nil)
	env := batchEnv(t, goodBatch(t, 1, "s1", 0, 3))
	for i := range 3 {
		ack, err := ing.Process(context.Background(), "mon-a", env)
		if err != nil || !ack.OK || ack.Duplicate != (i > 0) {
			t.Fatalf("send %d: ack=%+v err=%v", i, ack, err)
		}
	}
	if len(sink.Samples()) != 3 {
		t.Fatalf("%d samples after 3 sends of one batch, want 3", len(sink.Samples()))
	}
	// The agent process restarted: Seq starts at 1 again under a new session
	// and must NOT be mistaken for a duplicate.
	if ack, err := ing.Process(context.Background(), "mon-a", batchEnv(t, goodBatch(t, 1, "s2", 10, 2))); err != nil || ack.Duplicate {
		t.Fatalf("new session seq 1: ack=%+v err=%v", ack, err)
	}
	// Another agent's seq 1 is independent too.
	if ack, err := ing.Process(context.Background(), "mon-b", batchEnv(t, goodBatch(t, 1, "s1", 20, 2))); err != nil || ack.Duplicate {
		t.Fatalf("other agent seq 1: ack=%+v err=%v", ack, err)
	}
	if len(sink.Samples()) != 7 {
		t.Errorf("%d samples, want 7", len(sink.Samples()))
	}
}

func TestPartialMultiSinkFailureResendAddsNoDuplicates(t *testing.T) {
	mem := &MemorySink{}
	flaky := &failingSink{failures: 1}
	ing := NewIngestor(NewMultiSink(mem, flaky), nil)
	env := batchEnv(t, goodBatch(t, 1, "s1", 0, 4))

	if ack, _ := ing.Process(context.Background(), "mon-a", env); ack == nil || ack.OK {
		t.Fatalf("one sink failed: want NAK, got %+v", ack)
	}
	if len(mem.Samples()) != 4 || len(flaky.Samples()) != 0 {
		t.Fatalf("after the partial write mem=%d flaky=%d", len(mem.Samples()), len(flaky.Samples()))
	}
	if ack, err := ing.Process(context.Background(), "mon-a", env); err != nil || !ack.OK {
		t.Fatalf("re-send: ack=%+v err=%v", ack, err)
	}
	if len(mem.Samples()) != 4 {
		t.Errorf("the healthy sink holds %d samples after the re-send, want 4 (no duplicates)", len(mem.Samples()))
	}
	if len(flaky.Samples()) != 4 {
		t.Errorf("the recovered sink holds %d samples, want 4", len(flaky.Samples()))
	}
}

// ackLink delivers to an Ingestor but lets the test decide whether the ack
// gets back to the flusher.
type ackLink struct {
	mu      sync.Mutex
	up      bool
	dropAck bool
	f       *Flusher
	ing     *Ingestor
	sent    int
}

func (l *ackLink) send(ctx context.Context, env channel.Envelope) error {
	l.mu.Lock()
	up, drop := l.up, l.dropAck
	if up {
		l.sent++
	}
	l.mu.Unlock()
	if !up {
		return channel.ErrNotConnected
	}
	ack, _ := l.ing.Process(ctx, "mon-a", env)
	if ack != nil && !drop {
		l.f.HandleAck(*ack)
	}
	return nil
}

func (l *ackLink) set(up, dropAck bool) {
	l.mu.Lock()
	l.up, l.dropAck = up, dropAck
	l.mu.Unlock()
}

func TestBatchRetainedUntilMatchingAckThenBackfilledWithoutDuplicates(t *testing.T) {
	sink := &MemorySink{}
	l := &ackLink{ing: NewIngestor(sink, nil)}
	f := NewFlusher(l.send, FlusherOptions{AckTimeout: 50 * time.Millisecond, MaxBatch: 3, Now: func() time.Time { return t0 }})
	l.f = f
	for i := range 6 {
		f.Add(result("mj-1/tcp", i))
	}

	// The server persists but the ack is lost (e.g. the connection dropped
	// right after the write): the send "succeeded" yet nothing may be dropped.
	l.set(true, true)
	if err := f.Flush(context.Background()); err == nil {
		t.Fatal("flush without an ack reported success")
	}
	if f.Pending() != 6 {
		t.Fatalf("pending = %d, want 6 (retained until acked)", f.Pending())
	}
	if len(sink.Samples()) != 3 {
		t.Fatalf("server stored %d, want the first batch (3)", len(sink.Samples()))
	}

	// A wrong-checksum or wrong-seq ack does not release the batch.
	f.mu.Lock()
	in := &inflight{seq: f.pend[0].seq, sum: f.pend[0].sum, session: f.session, ch: make(chan ackResult, 1)}
	f.inflight = in
	f.mu.Unlock()
	f.HandleAck(channel.MonDataAckPayload{Seq: in.seq, Session: f.session, Sum: "deadbeef", OK: true})
	if r := <-in.ch; r.ok {
		t.Error("an ack with a different checksum was accepted")
	}
	f.HandleAck(channel.MonDataAckPayload{Seq: in.seq + 5, Session: f.session, Sum: in.sum, OK: true})
	select {
	case <-in.ch:
		t.Error("an ack for another seq was accepted")
	default:
	}
	f.mu.Lock()
	f.inflight = nil
	f.mu.Unlock()

	// Reconnect with acks flowing: oldest first, the already-stored batch is
	// acked as a duplicate, the rest is backfilled, and nothing is stored twice.
	l.set(true, false)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Pending() != 0 {
		t.Errorf("pending = %d after the acks", f.Pending())
	}
	got := sink.Samples()
	if len(got) != 6 {
		t.Fatalf("%d samples, want 6 (backfilled, no duplicates)", len(got))
	}
	for i, s := range got {
		if s.Result.Latency != time.Duration(i)*time.Millisecond {
			t.Errorf("sample %d out of order: %v", i, s.Result.Latency)
		}
	}
}

func TestNakKeepsBatchAndRetries(t *testing.T) {
	sink := &failingSink{failures: 2}
	l := &ackLink{ing: NewIngestor(sink, nil), up: true}
	f := NewFlusher(l.send, FlusherOptions{Now: func() time.Time { return t0 }})
	l.f = f
	for i := range 3 {
		f.Add(result("mj-1/tcp", i))
	}
	for range 2 {
		if err := f.Flush(context.Background()); err == nil {
			t.Fatal("a NAK must fail the flush")
		}
		if f.Pending() != 3 {
			t.Fatalf("pending = %d after a NAK, want 3", f.Pending())
		}
	}
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Pending() != 0 || len(sink.Samples()) != 3 {
		t.Errorf("pending %d stored %d", f.Pending(), len(sink.Samples()))
	}
}

func TestReconnectedInterruptsAckWait(t *testing.T) {
	l := &ackLink{up: true, dropAck: true, ing: NewIngestor(&MemorySink{}, nil)}
	f := NewFlusher(l.send, FlusherOptions{AckTimeout: time.Minute, Now: func() time.Time { return t0 }})
	l.f = f
	f.Add(result("t", 1))
	done := make(chan error, 1)
	go func() { done <- f.Flush(context.Background()) }()
	time.Sleep(100 * time.Millisecond)
	f.Reconnected()
	select {
	case err := <-done:
		if err == nil {
			t.Error("flush returned nil without an ack")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Reconnected did not interrupt the ack wait")
	}
	if f.Pending() != 1 {
		t.Errorf("pending = %d, want 1 (still un-acked)", f.Pending())
	}
}

func TestTenMinuteCapStopsProbingAndRaisesStall(t *testing.T) {
	var mu sync.Mutex
	clock := t0
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }

	var states []State
	sink := &MemorySink{}
	l := &ackLink{ing: NewIngestor(sink, nil)} // server unreachable
	f := NewFlusher(l.send, FlusherOptions{Now: now, OnState: func(st State) { states = append(states, st) }})
	l.f = f
	if f.maxAge != 10*time.Minute || DefaultMaxUnackedAge != 10*time.Minute {
		t.Fatalf("delivery cap = %v, want 10m", f.maxAge)
	}

	f.Add(result("t", 0)) // captured at t0
	_ = f.Flush(context.Background())
	advance(9*time.Minute + 59*time.Second)
	_ = f.Flush(context.Background())
	if len(states) != 0 || f.Stalled().Stalled {
		t.Fatalf("stalled before the cap: %+v", states)
	}

	advance(2 * time.Second) // oldest un-acked is now > 10 minutes old
	_ = f.Flush(context.Background())
	if len(states) != 1 || !states[0].Stalled || states[0].Reason == "" || states[0].Pending != 1 {
		t.Fatalf("states = %+v, want one stalled state with a reason", states)
	}
	if !states[0].Oldest.Equal(t0) {
		t.Errorf("oldest = %v, want %v", states[0].Oldest, t0)
	}
	if f.Dropped() != 0 || f.Pending() != 1 {
		t.Errorf("stall must not drop: pending=%d dropped=%d", f.Pending(), f.Dropped())
	}
	// Flushing again does not re-announce.
	_ = f.Flush(context.Background())
	if len(states) != 1 {
		t.Errorf("stall re-announced: %+v", states)
	}

	// The server comes back: the stale backlog is delivered in full and the
	// stall clears (probing may resume).
	l.set(true, false)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[1].Stalled {
		t.Fatalf("states after recovery = %+v", states)
	}
	if len(sink.Samples()) != 1 {
		t.Errorf("stored %d, want the 1 delayed sample", len(sink.Samples()))
	}
}

func TestUnderTheCapCatchesUpSilently(t *testing.T) {
	var states []State
	sink := &MemorySink{}
	clock := t0
	l := &ackLink{ing: NewIngestor(sink, nil)}
	f := NewFlusher(l.send, FlusherOptions{Now: func() time.Time { return clock }, OnState: func(st State) { states = append(states, st) }})
	l.f = f
	for i := range 5 {
		f.Add(result("t", i))
	}
	clock = t0.Add(4 * time.Minute) // a 4-minute outage
	_ = f.Flush(context.Background())
	l.set(true, false)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 || len(sink.Samples()) != 5 {
		t.Errorf("states=%+v stored=%d: a short outage must catch up silently", states, len(sink.Samples()))
	}
}

func TestIngestNonMonDataAndUndecodableGetNoAck(t *testing.T) {
	ing := NewIngestor(&MemorySink{}, nil)
	if ack, err := ing.Process(context.Background(), "a", channel.Envelope{Type: channel.TypeMonConfig}); ack != nil || err != nil {
		t.Errorf("other type: %+v %v", ack, err)
	}
	if ack, err := ing.Process(context.Background(), "a", channel.Envelope{Type: channel.TypeMonData, Payload: []byte("{bad")}); ack != nil || err == nil {
		t.Errorf("garbage: %+v %v", ack, err)
	}
}
