package evidence

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func TestBinaryMTLSOpaquePoisonMixedAndLateSessions(t *testing.T) {
	r := newRig(t)
	o, row := fx.Segment(t, r.evDir, testAgent, "S", 1, []byte("synthetic binary opaque payload"))
	o, row = fx.PoisonPacket(t, r.evDir, o, row)
	fx.Manifest(t, r.evDir, testAgent, []f.Fields{row})
	fx.Session(t, r.evDir, testAgent, "S", 1, false, []st.Object{o})
	fx.Session(t, r.evDir, testAgent, "zero", 1, true, nil)
	legacy := synthSegment(t, r.evDir, testAgent, "seg-legacy.ndjson", "legacy", t0, 1, 16)
	ag := r.startAgent("127.0.0.1:0", agentOpts{idle: func() bool { return true }})
	res := r.mustPull()
	if len(res.Fetched) != 4 {
		t.Fatalf("binary/metadata/legacy pull: %+v", res)
	}
	store, e := r.archive.BinaryStore(testAgent)
	if e != nil {
		t.Fatal(e)
	}
	p, e := store.ObjectPath(context.Background(), o)
	if e != nil {
		t.Fatal(e)
	}
	if fileSHA(t, p) != o.SHA256 {
		t.Fatal("opaque bytes changed")
	}
	h, e := os.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	reader, e := f.NewPacketReader(context.Background(), h, f.Limits{}, st.Scratch(t.TempDir()))
	if e == nil {
		_, e = reader.Finish()
		reader.Close()
	}
	h.Close()
	if e == nil {
		t.Fatal("poison fixture unexpectedly decodable")
	}
	t.Logf("negotiated real mTLS WebSocket message bytes: FEVC=%d (raw payload=%d), JSON controls/legacy=%d; native base64 chunks=0; packet-decoder poison preserved", ag.sender.binaryBytes.Load(), ag.sender.binaryPayload.Load(), ag.sender.controlBytes.Load())
	if ag.sender.count(channel.TypeEvBinary) == 0 {
		t.Fatal("binary path not negotiated")
	}
	if ag.sender.count(channel.TypeEvChunk) != 1 {
		t.Fatalf("native chunks base64/legacy flow wrong: %d", ag.sender.count(channel.TypeEvChunk))
	}
	again := r.mustPull()
	if again.Bytes != 0 {
		t.Fatalf("unchanged pull retransfer: %+v", again)
	}
	fx.Session(t, r.evDir, testAgent, "S", 2, true, []st.Object{o})
	if ok, e := ag.PushIfIdle(context.Background()); e != nil || !ok {
		t.Fatalf("late final offer %v/%v", ok, e)
	}
	out := waitFor(t, r.pushes, "late finalized metadata")
	if out.err != nil {
		t.Fatal(out.err)
	}
	sd, e := st.ReadFile(context.Background(), filepath.Join(store.Root, f.SessionFilename("S")), true)
	if e != nil {
		t.Fatal(e)
	}
	final, e := st.SessionObject(sd)
	if e != nil || !final.Final || final.Generation != 2 {
		t.Fatal(final, e)
	}
	if _, e = os.Stat(filepath.Join(r.archive.Root(), testAgent, "legacy", legacy.File)); e != nil {
		t.Fatal(e)
	}
	ag.ResetConnection()
}
func TestBinaryWireCountsAndStalledSendDoesNotBlockControl(t *testing.T) {
	dir := t.TempDir()
	o, row := fx.Segment(t, dir, "m", "s", 1, []byte("raw bytes"))
	fx.Manifest(t, dir, "m", []f.Fields{row})
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	done := make(chan struct{})
	var frames, wire atomic.Int64
	sender := senderFunc(func(ctx context.Context, env channel.Envelope) error {
		if env.Binary != nil {
			b, e := env.Binary.MarshalBinary()
			if e != nil {
				return e
			}
			frames.Add(1)
			wire.Add(int64(len(b)))
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	ag, e := NewAgent(AgentConfig{Machine: "m", Dir: dir, Sender: sender})
	if e != nil {
		t.Fatal(e)
	}
	tr := channel.Transport{Binary: true, Token: [32]byte{1}}
	ag.ObserveTransport(tr)
	ag.bin.mu.Lock()
	ag.bin.offered[o.Key()] = o
	ag.bin.mu.Unlock()
	token := [32]byte{2}
	env, _ := channel.NewEnvelope(channel.TypeEvObjectRange, hex.EncodeToString(token[:]), objectRange{o, hex.EncodeToString(tr.Token[:]), 0, uint32(o.Bytes)})
	env.Transport = tr
	ag.Handle(context.Background(), env)
	waitFor(t, entered, "blocked binary write")
	go func() {
		ag.ObserveTransport(tr)
		if ag.Handle(context.Background(), channel.Envelope{Type: channel.TypeRun, Transport: tr}) {
			t.Error("command swallowed")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("control blocked behind source mutex/send")
	}
	close(release)
	ag.bin.workMu.Lock()
	ag.bin.workMu.Unlock()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		ag.bin.workMu.Lock()
		busy := ag.bin.working
		ag.bin.workMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	ag.ResetConnection()
	if frames.Load() != 1 || wire.Load() != int64(o.Bytes)+channel.BinaryHeaderSize {
		t.Fatal(frames.Load(), wire.Load())
	}
	t.Logf("FEVC v1: actual marshaled frame bytes=%d payload=%d header=%d, base64 chunk messages=0", wire.Load(), o.Bytes, channel.BinaryHeaderSize)
}
func TestConcurrentPullAdmissionAndQueueOverflow(t *testing.T) {
	arch, _ := OpenArchive(t.TempDir(), ArchiveOptions{})
	blocked := make(chan struct{})
	entered := make(chan struct{}, 1)
	s, _ := NewSyncer(SyncerConfig{Machine: "m", Archive: arch, Sender: senderFunc(func(ctx context.Context, e channel.Envelope) error {
		entered <- struct{}{}
		select {
		case <-blocked:
			return errors.New("synthetic stop")
		case <-ctx.Done():
			return ctx.Err()
		}
	})})
	done := make(chan struct{})
	go func() { s.Pull(context.Background()); close(done) }()
	waitFor(t, entered, "first pull")
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.Pull(context.Background()); e == nil {
				t.Error("concurrent pull admitted")
			}
		}()
	}
	wg.Wait()
	s.mu.Lock()
	n := len(s.mb)
	s.mu.Unlock()
	if n != 1 {
		t.Fatal("unbounded active requests", n)
	}
	close(blocked)
	waitFor(t, done, "stopped pull")
	mb := s.register("overflow")
	for i := 0; i < 5; i++ {
		s.Handle(context.Background(), channel.Envelope{Type: channel.TypeEvBinary, ID: "overflow", Binary: &channel.BinaryChunk{Data: make([]byte, channel.BinaryChunkLimit)}})
	}
	if _, e := s.next(context.Background(), mb); !errors.Is(e, ErrQueueOverflow) {
		t.Fatalf("overflow must be sticky despite queued data: %v", e)
	}
	s.unregister("overflow")
}

func TestBinaryMetadataPaginationSettlesAndLostAckRetries(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 1030; i++ {
		fx.Session(t, r.evDir, testAgent, fmt.Sprintf("zero-%04d", i), 1, true, nil)
	}
	ag := r.startAgent("127.0.0.1:0", agentOpts{idle: func() bool { return true }})
	r.syncer.cfg.Timeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := r.syncer.Pull(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fetched) != 1030 {
		t.Fatal("receiver truncated/stopped at1024", len(res.Fetched))
	}
	deadline := time.Now().Add(testWait)
	for {
		ag.bin.mu.Lock()
		n := len(ag.bin.acked)
		ag.bin.mu.Unlock()
		if n >= 1030 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("acks did not settle", n)
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 2; i++ {
		if sent, e := ag.PushIfIdle(context.Background()); e != nil || sent {
			t.Fatal("unchanged multi-page inventory never settles", sent, e)
		}
	}
	// Lose the final-page acknowledgment; identical retry uses durable receiver
	// state, then settles again without segment traffic or JSON evidence files.
	ag.bin.mu.Lock()
	for key, o := range ag.bin.offered {
		if o.Session == "zero-1029" {
			delete(ag.bin.acked, key)
		}
	}
	ag.bin.mu.Unlock()
	if sent, e := ag.PushIfIdle(context.Background()); e != nil || !sent {
		t.Fatal(sent, e)
	}
	var out pushOutcome
	select {
	case out = <-r.pushes:
	case <-time.After(time.Minute):
		t.Fatal("lost final-page ack retry timed out")
	}
	if out.err != nil {
		t.Fatal(out.err)
	}
	if out.res.Bytes != 0 {
		t.Fatal("already committed metadata retransferred", out.res)
	}
	t.Log("1030 receiver session commits, bounded two-page offers, two quiet idle sweeps and lost-final-ack retry passed")
}

func TestBinaryResumeAfterReconnectAndChecksumRetry(t *testing.T) {
	r := newRig(t)
	payload := make([]byte, 600<<10)
	rand.Read(payload)
	o, row := fx.Segment(t, r.evDir, testAgent, "S", 1, payload)
	fx.Manifest(t, r.evDir, testAgent, []f.Fields{row})
	fx.Session(t, r.evDir, testAgent, "S", 1, true, []st.Object{o})
	ag := r.startAgent("127.0.0.1:0", agentOpts{})
	inner := ag.sender.inner
	var segments atomic.Int32
	ag.sender.inner = senderFunc(func(ctx context.Context, env channel.Envelope) error {
		if env.Binary != nil && env.Binary.Kind == 1 && segments.Add(1) == 2 {
			ag.listener.Close()
			return errors.New("synthetic interrupted binary connection")
		}
		return inner.Send(ctx, env)
	})
	if _, e := r.pull(); e == nil {
		t.Fatal("interrupted transfer succeeded")
	}
	store, _ := r.archive.BinaryStore(testAgent)
	part, _ := store.Partial(o)
	info, e := os.Stat(part)
	if e != nil || info.Size() != channel.BinaryChunkLimit {
		t.Fatal("binary partial missing", info, e)
	}
	ag.stop()
	again := r.startAgent(r.addr, agentOpts{})
	res := r.mustPull()
	if !sameSet(res.Resumed, o.File) {
		t.Fatal("did not resume across connection restart", res)
	}
	p, _ := store.ObjectPath(context.Background(), o)
	if fileSHA(t, p) != o.SHA256 {
		t.Fatal("resumed bytes differ")
	}
	again.ResetConnection()
	// A corrupt saved prefix is discarded and the same offered physical object
	// retried from zero; neither request may publish an unchecked partial.
	other := newRig(t)
	o2, row2 := fx.Segment(t, other.evDir, testAgent, "S", 2, payload)
	fx.Manifest(t, other.evDir, testAgent, []f.Fields{row2})
	otherStore, _ := other.archive.BinaryStore(testAgent)
	bad, _ := otherStore.Partial(o2)
	os.WriteFile(bad, make([]byte, channel.BinaryChunkLimit), 0640)
	other.startAgent("127.0.0.1:0", agentOpts{})
	res = other.mustPull()
	p, _ = otherStore.ObjectPath(context.Background(), o2)
	if fileSHA(t, p) != o2.SHA256 || len(res.Rejected) != 0 {
		t.Fatal("bad prefix did not heal", res)
	}
}

func TestBinaryDiskPauseRetainsVerifiedResumeIdentity(t *testing.T) {
	r := newRig(t)
	payload := make([]byte, 600<<10)
	rand.Read(payload)
	o, row := fx.Segment(t, r.evDir, testAgent, "S", 1, payload)
	fx.Manifest(t, r.evDir, testAgent, []f.Fields{row})
	r.startAgent("127.0.0.1:0", agentOpts{})
	var paused atomic.Bool
	r.toAgent.set(senderFunc(func(ctx context.Context, env channel.Envelope) error {
		if env.Type == channel.TypeEvObjectRange {
			var req objectRange
			json.Unmarshal(env.Payload, &req)
			if req.Object.Kind == 1 && req.Offset > 0 && paused.CompareAndSwap(false, true) {
				r.disk.Store(90.0)
			}
		}
		return r.dialer.Send(ctx, env)
	}))
	if _, e := r.pull(); !errors.Is(e, ErrIntakePaused) {
		t.Fatal("disk pause ignored", e)
	}
	store, _ := r.archive.BinaryStore(testAgent)
	part, _ := store.Partial(o)
	info, e := os.Stat(part)
	if e != nil || info.Size() != channel.BinaryChunkLimit {
		t.Fatal("pause discarded partial", info, e)
	}
	r.disk.Store(10.0)
	res := r.mustPull()
	if !sameSet(res.Resumed, o.File) {
		t.Fatal("disk pause failed resume", res)
	}
}

func TestLegacyZeroSessionReoffersAfterConnectionReset(t *testing.T) {
	dir := t.TempDir()
	persistSession(t, dir, sessionRecord(t, dir, "zero", "fixture", nil))
	ag, e := NewAgent(AgentConfig{Machine: testAgent, Dir: dir, Idle: func() bool { return true }, Sender: senderFunc(func(context.Context, channel.Envelope) error { return nil })})
	if e != nil {
		t.Fatal(e)
	}
	defer ag.Close()
	pending, e := ag.pendingLegacySessions()
	if e != nil || !pending {
		t.Fatal(pending, e)
	}
	ag.mu.Lock()
	ag.legacyAck["zero"] = ag.legacyOffered["zero"]
	ag.mu.Unlock()
	pending, e = ag.pendingLegacySessions()
	if e != nil || pending {
		t.Fatal("ack did not settle", pending, e)
	}
	ag.ResetConnection()
	sent, e := ag.PushIfIdle(context.Background())
	if e != nil || !sent {
		t.Fatal("legacy zero session suppressed after reconnect", sent, e)
	}
}
func TestStaleSourceExpiryCannotCloseRefreshedOrNewDescriptor(t *testing.T) {
	ag, e := NewAgent(AgentConfig{Machine: "m", Dir: t.TempDir(), Sender: senderFunc(func(context.Context, channel.Envelope) error { return nil })})
	if e != nil {
		t.Fatal(e)
	}
	defer ag.Close()
	h, e := os.CreateTemp(t.TempDir(), "synthetic-source-")
	if e != nil {
		t.Fatal(e)
	}
	source := &st.StableSource{File: h}
	ag.bin.sourceMu.Lock()
	ag.bin.source = source
	ag.bin.expiryGeneration = 2
	done := make(chan struct{})
	go func() { ag.expireSource(source, 1); close(done) }()
	ag.bin.sourceMu.Unlock()
	waitFor(t, done, "stale expiry")
	if _, e = h.Stat(); e != nil {
		t.Fatal("old expiry closed refreshed source", e)
	}
	fresh, e := os.CreateTemp(t.TempDir(), "synthetic-fresh-")
	if e != nil {
		t.Fatal(e)
	}
	ag.bin.sourceMu.Lock()
	ag.bin.closeSource()
	ag.bin.source = &st.StableSource{File: fresh}
	generation := ag.bin.expiryGeneration
	ag.bin.sourceMu.Unlock()
	ag.expireSource(source, generation)
	if _, e = fresh.Stat(); e != nil {
		t.Fatal("old callback closed replacement source", e)
	}
}
func TestBinaryRepullRejectsRehashedContradictorySourceClaims(t *testing.T) {
	r := newRig(t)
	o, row := fx.Segment(t, r.evDir, testAgent, "S", 1, []byte("fixture"))
	fx.Manifest(t, r.evDir, testAgent, []f.Fields{row})
	r.startAgent("127.0.0.1:0", agentOpts{})
	r.mustPull()
	for _, key := range []uint32{5, 16, 10, 14, 15} {
		bad := row.Clone()
		switch key {
		case 5:
			bad.Set(key, uint64(0))
		case 16:
			bad.Set(key, make([]byte, 32))
		case 10:
			bad.Set(key, uint64(1))
		case 14, 15:
			bad.Set(key, []uint64{1, 1})
		}
		fx.Manifest(t, r.evDir, testAgent, []f.Fields{bad})
		if _, e := r.pull(); e == nil {
			t.Fatal("re-pull skipped contradictory source claim", key)
		}
		store, _ := r.archive.BinaryStore(testAgent)
		p, _ := store.ObjectPath(context.Background(), o)
		if fileSHA(t, p) != o.SHA256 {
			t.Fatal("contradictory offer damaged prior object")
		}
	}
}
