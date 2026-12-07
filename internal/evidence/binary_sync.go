package evidence

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

type inventoryMsg struct {
	Machine    string      `json:"machine"`
	Connection string      `json:"connection"`
	Objects    []st.Object `json:"objects"`
	Next       string      `json:"next,omitempty"`
	Error      string      `json:"error,omitempty"`
}
type objectRange struct {
	Object     st.Object `json:"object"`
	Connection string    `json:"connection"`
	Offset     uint64    `json:"offset"`
	Length     uint32    `json:"length"`
}
type objectAck struct {
	Object     st.Object `json:"object"`
	Connection string    `json:"connection"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}
type binaryAgent struct {
	mu               sync.Mutex
	sourceMu         sync.Mutex
	transport        channel.Transport
	source           *st.StableSource
	offered          map[string]st.Object
	acked            map[string]bool
	timer            *time.Timer
	expiryGeneration uint64
	workMu           sync.Mutex
	working          bool
	closed           bool
	done             chan struct{}
	jobs             []func()
}

func (a *Agent) ObserveTransport(t channel.Transport) {
	a.bin.mu.Lock()
	defer a.bin.mu.Unlock()
	if a.bin.transport != t {
		if a.bin.sourceMu.TryLock() {
			a.bin.closeSource()
			a.bin.sourceMu.Unlock()
		}
		a.bin.transport = t
		a.bin.acked = map[string]bool{}
		a.bin.offered = map[string]st.Object{}
	}
}
func (b *binaryAgent) closeSource() {
	b.expiryGeneration++
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.source != nil {
		b.source.File.Close()
		b.source = nil
	}
}
func (a *Agent) ResetConnection() {
	a.ObserveTransport(channel.Transport{})
	a.mu.Lock()
	a.synced = map[string]bool{}
	a.legacyAck = map[string]string{}
	a.legacyOffered = map[string]string{}
	a.mu.Unlock()
}
func (a *Agent) binaryStore() (*st.Store, error) {
	return st.Open(a.cfg.Dir, a.cfg.Machine, f.WorkerManifest)
}
func (a *Agent) binaryInventory(ctx context.Context, id string, pending bool, cursor string) (bool, error) {
	store, e := a.binaryStore()
	if e != nil {
		return false, e
	}
	if pending || cursor == "" {
		all, e := store.Inventory(ctx)
		if e != nil {
			return false, e
		}
		a.bin.mu.Lock()
		known := map[string]bool{}
		hasPending := false
		for _, o := range all {
			known[o.Key()] = true
			if !a.bin.acked[o.Key()] {
				hasPending = true
			}
		}
		for key := range a.bin.acked {
			if !known[key] {
				delete(a.bin.acked, key)
			}
		}
		for key := range a.bin.offered {
			if !known[key] {
				delete(a.bin.offered, key)
			}
		}
		a.bin.mu.Unlock()
		if pending && !hasPending {
			return false, nil
		}
	}
	objects, next, e := store.InventoryPage(ctx, cursor, st.MaxObjects)
	if e != nil {
		return false, e
	}
	if len(objects) == 0 {
		return false, nil
	}
	a.bin.mu.Lock()
	t := a.bin.transport
	if !t.Binary {
		a.bin.mu.Unlock()
		return true, errors.New("evidence: binary evidence retained; compatible receiver required")
	}
	var offer []st.Object
	offeredNow := map[string]st.Object{}

	for _, o := range objects {
		if !pending || !a.bin.acked[o.Key()] {
			offer = append(offer, o)
		}
		offeredNow[o.Key()] = o
		if a.bin.acked[o.Key()] {

		}
	}
	for k, v := range offeredNow {
		a.bin.offered[k] = v
	}
	a.bin.mu.Unlock()
	if len(offer) == 0 && next == "" {
		return false, nil
	} // include complete dependency inventory on every retry
	msg := inventoryMsg{Machine: a.cfg.Machine, Connection: hex.EncodeToString(t.Token[:]), Objects: objects, Next: next}
	env, e := channel.NewEnvelope(channel.TypeEvInventory, id, msg)
	if e != nil {
		return false, e
	}
	if len(env.Payload) > MaxManifestBytes {
		return false, st.ErrLimit
	}
	return true, a.cfg.Sender.Send(ctx, env)
}
func (a *Agent) handleBinary(ctx context.Context, env channel.Envelope) bool {
	a.ObserveTransport(env.Transport)
	switch env.Type {
	case channel.TypeEvObjectAck:
		var ack objectAck
		if len(env.Payload) > 16384 || json.Unmarshal(env.Payload, &ack) != nil {
			return true
		}
		a.bin.mu.Lock()
		defer a.bin.mu.Unlock()
		t := a.bin.transport
		if !t.Binary || ack.Connection != hex.EncodeToString(t.Token[:]) {
			return true
		}
		if o, ok := a.bin.offered[ack.Object.Key()]; ok && o == ack.Object && ack.OK {
			a.bin.acked[o.Key()] = true
		}
		if a.bin.sourceMu.TryLock() {
			if a.bin.source != nil && a.bin.source.Object.Key() == ack.Object.Key() {
				a.bin.closeSource()
			}
			a.bin.sourceMu.Unlock()
		}
		return true
	case channel.TypeEvObjectRange:
		if len(env.Payload) <= 16384 {
			a.queueWork(func() { a.serveBinary(ctx, env) })
		}
		return true
	}
	return false
}
func (a *Agent) serveBinary(ctx context.Context, env channel.Envelope) {
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	stop := context.AfterFunc(a.life, cancel)
	defer stop()
	var req objectRange
	if len(env.Payload) > 16384 || json.Unmarshal(env.Payload, &req) != nil {
		return
	}
	request, e := hex.DecodeString(env.ID)
	if e != nil || len(request) != 32 {
		return
	}
	b := &channel.BinaryChunk{Kind: req.Object.Kind, Connection: env.Transport.Token, Offset: req.Offset}
	copy(b.Request[:], request)
	id, e := f.ParseDigest(req.Object.ID)
	if e != nil {
		return
	}
	b.LogicalID = id
	sum, e := f.ParseDigest(req.Object.SHA256)
	if e != nil {
		return
	}
	b.Digest = sum
	a.bin.sourceMu.Lock()
	defer a.bin.sourceMu.Unlock()
	a.bin.mu.Lock()
	t := a.bin.transport
	offered, ok := a.bin.offered[req.Object.Key()]
	a.bin.mu.Unlock()
	fail := func(code uint32) {
		a.bin.closeSource()
		b.Error = code
		b.EOF = true
		_ = a.cfg.Sender.Send(ctx, channel.Envelope{Type: channel.TypeEvBinary, ID: env.ID, Binary: b})
	}
	if !t.Binary || env.Transport != t || req.Connection != hex.EncodeToString(t.Token[:]) || !ok || offered != req.Object {
		fail(1)
		return
	}
	if req.Length == 0 || req.Length > channel.BinaryChunkLimit || req.Offset > req.Object.Bytes || uint64(req.Length) > req.Object.Bytes-req.Offset {
		fail(3)
		return
	}
	if a.bin.source == nil || a.bin.source.Object.Key() != req.Object.Key() {
		a.bin.closeSource()
		store, e := a.binaryStore()
		if e != nil {
			fail(4)
			return
		}
		src, e := store.OpenSource(ctx, req.Object)
		if e != nil {
			fail(2)
			return
		}
		a.bin.source = src
	}
	src := a.bin.source
	if e = src.Unchanged(); e != nil {
		fail(2)
		return
	}
	b.Data = make([]byte, req.Length)
	n, e := src.File.ReadAt(b.Data, int64(req.Offset))
	if e != nil && e != io.EOF || n != len(b.Data) {
		b.Data = nil
		fail(2)
		return
	}
	if e = src.Unchanged(); e != nil {
		b.Data = nil
		fail(2)
		return
	}
	b.EOF = req.Offset+uint64(n) == req.Object.Bytes
	if a.bin.timer != nil {
		a.bin.timer.Stop()
	}
	a.bin.expiryGeneration++
	generation := a.bin.expiryGeneration
	a.bin.timer = time.AfterFunc(DefaultTimeout, func() { a.expireSource(src, generation) })
	a.bin.mu.Lock()
	current := a.bin.transport
	a.bin.mu.Unlock()
	if current != t {
		a.bin.closeSource()
		return
	}
	if e = a.cfg.Sender.Send(ctx, channel.Envelope{Type: channel.TypeEvBinary, ID: env.ID, Binary: b}); e != nil {
		a.bin.closeSource()
		return
	}
	a.bytesServed.Add(int64(n))
}
func (s *Syncer) binaryStore() (*st.Store, error) {
	dir, e := s.cfg.Archive.machineDir(s.cfg.Machine)
	if e != nil {
		return nil, e
	}
	return st.Open(dir, s.cfg.Machine, f.ArchiveManifest)
}
func decodeInventory(env channel.Envelope, machine string) (inventoryMsg, error) {
	var m inventoryMsg
	if !env.Transport.Binary || len(env.Payload) > MaxManifestBytes {
		return m, errors.New("evidence: unnegotiated/oversize inventory")
	}
	if e := json.Unmarshal(env.Payload, &m); e != nil {
		return m, e
	}
	if m.Error != "" {
		return m, errors.New(m.Error)
	}
	if m.Machine != machine || m.Connection != hex.EncodeToString(env.Transport.Token[:]) {
		return m, errors.New("evidence: inventory identity mismatch")
	}
	if len(m.Objects) > st.MaxObjects {
		return m, st.ErrLimit
	}
	seen := map[string]bool{}
	for _, o := range m.Objects {
		if e := o.Validate(); e != nil {
			return m, e
		}
		key := fmt.Sprintf("%d:%s", o.Kind, o.ID)
		if seen[key] {
			return m, st.ErrConflict
		}
		seen[key] = true
	}
	return m, nil
}
func (s *Syncer) syncBinary(ctx context.Context, env channel.Envelope) (Result, error) {
	msg, e := decodeInventory(env, s.cfg.Machine)
	if e != nil {
		return Result{}, e
	}
	if !s.syncMu.TryLock() {
		return Result{}, errors.New("evidence: another sync is active; retry retained offer")
	}
	defer s.syncMu.Unlock()
	var res Result
	store, e := s.binaryStore()
	if e != nil {
		return res, e
	}
	st.SortObjects(msg.Objects)
	var source *st.Document
	var manifest *st.Object
	var manifestPart string
	// Source manifest is staged first for raw entry fields, published last.
	for _, o := range msg.Objects {
		if o.Kind != 3 {
			continue
		}
		p, e := store.ObjectPath(ctx, o)
		if e != nil || st.Verify(ctx, p, o, s.cfg.Machine) != nil {
			p, e = store.Partial(o)
		}
		if e != nil {
			return res, e
		}
		if st.Verify(ctx, p, o, s.cfg.Machine) != nil {
			p, e = s.fetchBinary(ctx, store, o, env.Transport, &res)
		}
		if e != nil {
			return res, e
		}
		d, e := st.ReadFile(ctx, p, false)
		if e != nil {
			return res, e
		}
		if e = d.Bind(s.cfg.Machine); e != nil {
			return res, e
		}
		source = d
		v := o
		manifest = &v
		manifestPart = p
	}
	needs, e := store.Needs(ctx, msg.Objects)
	if e != nil {
		return res, e
	}
	for _, o := range msg.Objects {
		if o.Kind == 3 {
			continue
		}
		if e = s.cfg.Archive.CheckIntake(); e != nil {
			return res, e
		}
		var offeredRow f.Fields
		if o.Kind == 1 {
			if source == nil {
				return res, errors.New("evidence: missing source manifest")
			}
			_ = source.Rows(2, func(r f.Fields) error {
				v, e := st.EntryObject(r)
				if e == nil && v.Key() == o.Key() {
					offeredRow = r
				}
				return nil
			})
			if offeredRow == nil {
				return res, errors.New("evidence: missing source entry")
			}
		}
		need := needs[o.Key()]
		if !need {
			if o.Kind == 1 {
				if e = store.ValidateEntry(ctx, o, offeredRow); e != nil {
					return res, e
				}
			}
			res.Skipped++
			s.ackObject(ctx, o, env.Transport, true, "")
			continue
		}
		p, e := s.fetchBinary(ctx, store, o, env.Transport, &res)
		if e != nil {
			return res, e
		}
		if o.Kind == 1 {
			var row f.Fields
			if source != nil {
				_ = source.Rows(2, func(r f.Fields) error {
					v, e := st.EntryObject(r)
					if e == nil && v.Key() == o.Key() {
						row = r
					}
					return nil
				})
			}
			if row == nil {
				return res, errors.New("evidence: object lacks hash-bound source entry")
			}
			e = store.CommitObject(ctx, o, p, row)
		} else {
			e = store.CommitSession(ctx, o, p)
		}
		if e != nil {
			s.ackObject(ctx, o, env.Transport, false, e.Error())
			return res, e
		}
		session := o.Session
		if o.Kind == 1 {
			session = ""
		}
		s.cfg.Archive.changed(s.cfg.Machine, session)
		_ = os.Remove(p)
		res.Fetched = append(res.Fetched, o.File)
		s.ackObject(ctx, o, env.Transport, true, "")
	}
	if manifest != nil && msg.Next == "" {
		if e = store.ImportManifest(ctx, *manifest, manifestPart); e != nil {
			return res, e
		}
		s.cfg.Archive.changed(s.cfg.Machine, "")
		s.ackObject(ctx, *manifest, env.Transport, true, "")
	}
	return res, nil
}
func (s *Syncer) ackObject(ctx context.Context, o st.Object, t channel.Transport, ok bool, why string) {
	_ = send(ctx, s.cfg.Sender, channel.TypeEvObjectAck, "", objectAck{o, hex.EncodeToString(t.Token[:]), ok, why})
}
func (s *Syncer) fetchBinary(ctx context.Context, store *st.Store, o st.Object, t channel.Transport, res *Result) (string, error) {
	p, e := store.Partial(o)
	if e != nil {
		return "", e
	}
	for attempt := 0; attempt < 2; attempt++ {
		if e = s.cfg.Archive.CheckIntake(); e != nil {
			return "", e
		}
		h, e := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0640)
		if e != nil {
			return "", e
		}
		info, e := h.Stat()
		if e != nil {
			h.Close()
			return "", e
		}
		pos := uint64(info.Size())
		if pos > o.Bytes {
			if e = h.Truncate(0); e != nil {
				h.Close()
				return "", e
			}
			pos = 0
		}
		resumed := pos > 0
		for pos < o.Bytes {
			length := uint32(min(uint64(channel.BinaryChunkLimit), o.Bytes-pos))
			var token [32]byte
			if _, e = rand.Read(token[:]); e != nil {
				h.Close()
				return "", e
			}
			id := hex.EncodeToString(token[:])
			mb := s.register(id)
			req := objectRange{o, hex.EncodeToString(t.Token[:]), pos, length}
			e = send(ctx, s.cfg.Sender, channel.TypeEvObjectRange, id, req)
			var env channel.Envelope
			if e == nil {
				env, e = s.next(ctx, mb)
			}
			s.unregister(id)
			if e != nil {
				h.Sync()
				h.Close()
				return "", e
			}
			b := env.Binary
			logical, _ := f.ParseDigest(o.ID)
			sum, _ := f.ParseDigest(o.SHA256)
			if b == nil || env.Transport != t || b.Connection != t.Token || b.Request != token || b.Kind != o.Kind || b.LogicalID != logical || b.Digest != sum || b.Offset != pos || b.Error != 0 || len(b.Data) != int(length) || b.EOF != (pos+uint64(length) == o.Bytes) {
				h.Close()
				return "", errors.New("evidence: stale, unsolicited or contradictory binary range")
			}
			if e = s.cfg.Archive.CheckIntake(); e != nil {
				h.Close()
				return "", e
			}
			if _, e = h.WriteAt(b.Data, int64(pos)); e != nil {
				h.Close()
				return "", e
			}
			pos += uint64(len(b.Data))
			res.Bytes += int64(len(b.Data))
		}
		e = h.Sync()
		h.Close()
		if e != nil {
			return "", e
		}
		if e = st.Verify(ctx, p, o, s.cfg.Machine); e == nil {
			if resumed {
				res.Resumed = append(res.Resumed, o.File)
			}
			return p, nil
		}
		_ = os.Remove(p)
		s.ackObject(ctx, o, t, false, e.Error())
		if attempt == 1 {
			res.Rejected = append(res.Rejected, o.File)
			return "", e
		}
	}
	return "", f.Corrupt
}

// saveLegacyAck acknowledges only a digest actually in the offered session set.
func (a *Agent) saveLegacyAck(env channel.Envelope) {
	var v struct {
		Session, Digest string
		OK              bool
	}
	if json.Unmarshal(env.Payload, &v) != nil || !v.OK {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.legacyOffered[v.Session] == v.Digest {
		a.legacyAck[v.Session] = v.Digest
	}
}
func legacyDigest(m interface{}) (string, error) {
	b, e := json.Marshal(m)
	if e != nil {
		return "", e
	}
	d := f.MachineID(string(b))
	return st.Hex(d), nil
}
func (a *Agent) pendingLegacySessions() (bool, error) {
	sessions, e := a.sessionManifests()
	if e != nil {
		return false, e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	pending := false
	for _, m := range sessions {
		sum, e := legacyDigest(m)
		if e != nil {
			return false, e
		}
		a.legacyOffered[m.SessionID] = sum
		if a.legacyAck[m.SessionID] != sum {
			pending = true
		}
	}
	return pending, nil
}

func (s *Syncer) syncBinaryPages(ctx context.Context, env channel.Envelope) (Result, error) {
	var total Result
	for {
		res, e := s.syncBinary(ctx, env)
		total.Fetched = append(total.Fetched, res.Fetched...)
		total.Resumed = append(total.Resumed, res.Resumed...)
		total.Rejected = append(total.Rejected, res.Rejected...)
		total.Bytes += res.Bytes
		total.Skipped += res.Skipped
		if e != nil {
			return total, e
		}
		msg, e := decodeInventory(env, s.cfg.Machine)
		if e != nil {
			return total, e
		}
		if msg.Next == "" {
			legacy, e := s.pullLegacy(ctx)
			total.Fetched = append(total.Fetched, legacy.Fetched...)
			total.Resumed = append(total.Resumed, legacy.Resumed...)
			total.Rejected = append(total.Rejected, legacy.Rejected...)
			total.Skipped += legacy.Skipped
			total.Bytes += legacy.Bytes
			return total, e
		}
		var request [32]byte
		if _, e = rand.Read(request[:]); e != nil {
			return total, e
		}
		id := hex.EncodeToString(request[:])
		mb := s.register(id)
		e = send(ctx, s.cfg.Sender, channel.TypeEvManifestReq, id, struct {
			Cursor string `json:"cursor"`
		}{msg.Next})
		if e == nil {
			env, e = s.next(ctx, mb)
		}
		s.unregister(id)
		if e != nil {
			return total, e
		}
	}
}
func (s *Syncer) pullLegacy(ctx context.Context) (Result, error) {
	var token [32]byte
	if _, e := rand.Read(token[:]); e != nil {
		return Result{}, e
	}
	id := hex.EncodeToString(token[:])
	mb := s.register(id)
	defer s.unregister(id)
	if e := send(ctx, s.cfg.Sender, channel.TypeEvManifestReq, id, struct {
		Legacy bool `json:"legacy"`
	}{true}); e != nil {
		return Result{}, e
	}
	env, e := s.next(ctx, mb)
	if e != nil {
		return Result{}, e
	}
	if env.Type != channel.TypeEvManifest {
		return Result{}, f.Corrupt
	}
	m, e := decodeManifest(env.Payload)
	if e != nil {
		return Result{}, e
	}
	if m.Machine != s.cfg.Machine {
		return Result{}, f.Corrupt
	}
	return s.syncFrom(ctx, m.Segments, m.Sessions)
}

// queueWork bounds queued control requests to four <=16KiB payloads. Its worker
// exits when drained; there is no detached permanent goroutine or disk work on
// the WebSocket reader. Bulk data remains in byte-budgeted sync mailboxes.
func (a *Agent) queueWork(job func()) {
	a.bin.workMu.Lock()
	if a.bin.closed {
		a.bin.workMu.Unlock()
		return
	}
	if a.bin.working {
		if len(a.bin.jobs) < 4 {
			a.bin.jobs = append(a.bin.jobs, job)
		}
		a.bin.workMu.Unlock()
		return
	}
	a.bin.working = true
	a.bin.done = make(chan struct{})
	a.bin.workMu.Unlock()
	go func() {
		for {
			job()
			a.bin.workMu.Lock()
			if len(a.bin.jobs) == 0 {
				a.bin.working = false
				close(a.bin.done)
				a.bin.workMu.Unlock()
				return
			}
			job = a.bin.jobs[0]
			a.bin.jobs = a.bin.jobs[1:]
			a.bin.workMu.Unlock()
		}
	}()
}

// Close cancels in-flight source work and releases its sole descriptor/timer.
// Shutdown calls it after the channel lifetime ends.
func (a *Agent) Close() {
	a.stop()
	a.bin.workMu.Lock()
	a.bin.closed = true
	a.bin.jobs = nil
	done := a.bin.done
	working := a.bin.working
	a.bin.workMu.Unlock()
	if working {
		<-done
	}
	a.bin.sourceMu.Lock()
	a.bin.closeSource()
	a.bin.sourceMu.Unlock()
}
func (a *Agent) expireSource(src *st.StableSource, generation uint64) {
	a.bin.sourceMu.Lock()
	defer a.bin.sourceMu.Unlock()
	if a.bin.source == src && a.bin.expiryGeneration == generation {
		a.bin.closeSource()
	}
}
