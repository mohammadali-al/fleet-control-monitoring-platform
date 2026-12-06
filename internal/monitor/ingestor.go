package monitor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// maxAckError bounds the error text sent back in a NAK.
const maxAckError = 200

// seqState is the highest batch Seq persisted for one agent session. Batches
// of a session arrive in Seq order (the agent sends one at a time and waits for
// the ack), so "Seq <= last" means "already persisted".
type seqState struct {
	session string
	last    uint64
}

// Ingestor is the server half of the data flow: it decodes mon-data
// envelopes, verifies their checksum, writes them to the Sink and tells the
// caller what to acknowledge. Re-sent batches are idempotent: an already
// persisted (agent, session, Seq) is acknowledged without a second write, and
// every sink additionally skips samples whose capture-timestamp key it already
// holds (the partial-failure case: one sink wrote, another did not).
type Ingestor struct {
	sink    Sink
	resolve HistoryResolver

	mu     sync.Mutex
	seen   map[string]seqState // agent id -> last persisted batch
	writes [64]sync.Mutex
}

// NewIngestor returns an Ingestor. resolve may be nil.
func NewIngestor(sink Sink, resolve HistoryResolver) *Ingestor {
	return &Ingestor{sink: idempotent(sink), resolve: resolve, seen: map[string]seqState{}}
}

// Handle ingests one envelope from the monitor agent agentID (the verified
// peer of the connection it arrived on). Envelopes of other types are
// ignored (nil), so Handle can sit in a multi-type channel handler. It returns
// the persist/verify error, if any; use Process to also get the ack.
func (i *Ingestor) Handle(ctx context.Context, agentID string, env channel.Envelope) error {
	_, err := i.Process(ctx, agentID, env)
	return err
}

// wireBatch is Batch with the results kept as the exact bytes received, so the
// checksum is computed over what the agent hashed.
type wireBatch struct {
	Seq     uint64          `json:"seq"`
	Session string          `json:"session"`
	Sum     string          `json:"sum"`
	Results json.RawMessage `json:"results"`
}

// Process ingests one mon-data envelope and returns the ack to send back. The
// ack is non-nil exactly when the batch could be identified (it decoded): OK
// only after the samples are durably written (or were already, for a
// re-send); otherwise a NAK carrying the reason, so the agent re-sends. A nil
// ack with an error means the payload was undecodable, so there is nothing to
// acknowledge; a nil ack and nil error means the envelope is not mon-data.
func (i *Ingestor) Process(ctx context.Context, agentID string, env channel.Envelope) (*channel.MonDataAckPayload, error) {
	if env.Type != channel.TypeMonData {
		return nil, nil
	}
	if agentID == "" {
		return nil, errors.New("monitor: mon-data from an unidentified agent")
	}
	var wb wireBatch
	if err := json.Unmarshal(env.Payload, &wb); err != nil {
		return nil, fmt.Errorf("monitor: bad mon-data payload: %w", err)
	}
	ack := &channel.MonDataAckPayload{Seq: wb.Seq, Session: wb.Session, Sum: wb.Sum}
	nak := func(err error) (*channel.MonDataAckPayload, error) {
		msg := err.Error()
		if len(msg) > maxAckError {
			msg = msg[:maxAckError]
		}
		ack.OK, ack.Error = false, msg
		return ack, err
	}

	var raw bytes.Buffer
	if err := json.Compact(&raw, wb.Results); err != nil {
		return nil, fmt.Errorf("monitor: bad mon-data results: %w", err)
	}
	got := sumBytes(raw.Bytes())
	if wb.Sum != "" && got != wb.Sum {
		return nak(fmt.Errorf("monitor: mon-data %d checksum mismatch (got %s, batch says %s)", wb.Seq, got[:12], short(wb.Sum)))
	}
	ack.Sum = got

	var results []probe.Result
	if err := json.Unmarshal(raw.Bytes(), &results); err != nil {
		return nak(fmt.Errorf("monitor: bad mon-data results: %w", err))
	}

	h := fnv.New32a()
	_, _ = h.Write([]byte(agentID))
	write := &i.writes[h.Sum32()%uint32(len(i.writes))]
	write.Lock()
	defer write.Unlock()
	if wb.Seq != 0 && i.alreadyPersisted(agentID, wb.Session, wb.Seq) {
		ack.OK, ack.Duplicate = true, true
		return ack, nil
	}

	samples := make([]Sample, 0, len(results))
	for _, r := range results {
		s := Sample{Agent: agentID, Result: r}
		if i.resolve != nil {
			if key, ok := i.resolve(r.TargetID); ok {
				s.HistoryKey = key
			}
		}
		samples = append(samples, s)
	}
	if len(samples) > 0 {
		ctx = context.WithValue(ctx, batchIdentityKey{}, batchIdentity{wb.Session, wb.Seq})
		if err := i.sink.Write(ctx, samples); err != nil {
			return nak(fmt.Errorf("monitor: write samples: %w", err))
		}
	}
	// Only now, after the write succeeded, is the batch durable: record it and ack.
	if wb.Seq != 0 {
		i.markPersisted(agentID, wb.Session, wb.Seq)
	}
	ack.OK = true
	return ack, nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (i *Ingestor) alreadyPersisted(agent, session string, seq uint64) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	st, ok := i.seen[agent]
	return ok && st.session == session && seq <= st.last
}

func (i *Ingestor) markPersisted(agent, session string, seq uint64) {
	i.mu.Lock()
	defer i.mu.Unlock()
	st := i.seen[agent]
	if st.session != session {
		st = seqState{session: session}
	}
	if seq > st.last {
		st.last = seq
	}
	i.seen[agent] = st
}

// ---- sample-level idempotency ----

// Sample keys are remembered for this long and at most this many per sink; a
// re-send is never older than the agent's 10-minute delivery cap plus a flush.
const (
	idemTTL      = 30 * time.Minute
	idemMaxKeys  = 500_000
	idemCompactN = 1 << 16
)

type sampleKey struct {
	agent    string
	target   string
	typ      probe.Type
	ts       int64
	delivery batchIdentity
	index    int
}

type batchIdentityKey struct{}

type batchIdentity struct {
	session string
	seq     uint64
}

type idemEntry struct {
	k  sampleKey
	at time.Time
}

// idemSink makes a Sink idempotent on (agent, target, type, capture timestamp):
// a sample already written is skipped, so re-sent batches add no duplicate
// points even when only part of a multi-sink write succeeded earlier. A
// sequenced batch also identifies points lacking a capture timestamp. Keys
// are recorded only after the underlying write succeeded.
type idemSink struct {
	inner Sink
	now   func() time.Time

	mu   sync.Mutex
	seen map[sampleKey]struct{}
	q    []idemEntry
	head int
}

func newIdemSink(inner Sink) *idemSink {
	return &idemSink{inner: inner, now: time.Now, seen: map[sampleKey]struct{}{}}
}

// idempotent wraps sink (each member of a MultiSink separately, so a failure
// of one does not make the others re-write on a re-send).
func idempotent(s Sink) Sink {
	switch v := s.(type) {
	case nil:
		return nil
	case *MultiSink:
		out := make([]Sink, len(v.sinks))
		for n, c := range v.sinks {
			out[n] = newIdemSink(c)
		}
		return &MultiSink{sinks: out}
	case *idemSink:
		return v
	default:
		return newIdemSink(s)
	}
}

func keyOf(s Sample, delivery batchIdentity, index int) (sampleKey, bool) {
	if s.Result.Time.IsZero() {
		return sampleKey{agent: s.Agent, delivery: delivery, index: index}, delivery.seq != 0
	}
	return sampleKey{agent: s.Agent, target: s.Result.TargetID, typ: s.Result.Type, ts: s.Result.Time.UnixNano()}, true
}

// PointIdentity uses the same capture identity as ingest deduplication.
// With no capture timestamp the accepting owner assigns a unique identity.
func PointIdentity(s Sample, at time.Time, epoch string, cursor uint64) string {
	k, ok := keyOf(s, batchIdentity{}, 0)
	if !ok {
		return epoch + "-" + strconv.FormatUint(cursor, 10)
	}
	b, _ := json.Marshal([]any{k.agent, k.target, k.typ, at.UnixNano()})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// Write implements Sink.
func (d *idemSink) Write(ctx context.Context, samples []Sample) error {
	delivery, _ := ctx.Value(batchIdentityKey{}).(batchIdentity)
	keys := make(map[sampleKey]struct{}, len(samples))
	fresh := make([]Sample, 0, len(samples))
	d.mu.Lock()
	d.evictLocked(d.now())
	for index, s := range samples {
		if k, ok := keyOf(s, delivery, index); ok {
			if _, dup := d.seen[k]; dup {
				continue
			}
			if _, dup := keys[k]; dup {
				continue
			}
			keys[k] = struct{}{}
		}
		fresh = append(fresh, s)
	}
	d.mu.Unlock()
	if len(fresh) == 0 {
		return nil
	}
	if err := d.inner.Write(ctx, fresh); err != nil {
		return err
	}
	now := d.now()
	d.mu.Lock()
	for k := range keys {
		d.seen[k] = struct{}{}
		d.q = append(d.q, idemEntry{k: k, at: now})
	}
	d.evictLocked(now)
	d.mu.Unlock()
	return nil
}

func (d *idemSink) evictLocked(now time.Time) {
	for d.head < len(d.q) && (len(d.q)-d.head > idemMaxKeys || now.Sub(d.q[d.head].at) > idemTTL) {
		delete(d.seen, d.q[d.head].k)
		d.head++
	}
	if d.head >= idemCompactN && d.head*2 >= len(d.q) {
		d.q = append([]idemEntry(nil), d.q[d.head:]...)
		d.head = 0
	}
}
