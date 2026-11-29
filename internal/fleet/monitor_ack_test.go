package fleet_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// failOnceSink fails its first write, then persists.
type failOnceSink struct {
	mu     sync.Mutex
	failed bool
	n      int
}

func (s *failOnceSink) Write(_ context.Context, smp []monitor.Sample) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.failed {
		s.failed = true
		return errors.New("store unreachable")
	}
	s.n += len(smp)
	return nil
}

func (s *failOnceSink) persisted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func decodeAck(t *testing.T, env channel.Envelope) channel.MonDataAckPayload {
	t.Helper()
	var a channel.MonDataAckPayload
	if err := json.Unmarshal(env.Payload, &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// The server acknowledges a mon-data batch only after it is persisted; a
// failed write is NAKed, the re-send is acked OK, and a worker never causes one.
func TestMonitorDataAckedAfterPersistAndNakedOnFailure(t *testing.T) {
	sink := &failOnceSink{}
	_, links := newMonitorMgr(t, fleet.MonitorSource{Ingest: monitor.NewIngestor(sink, nil)}, false)
	ctx := context.Background()
	rs := []probe.Result{{TargetID: "mon1/tcp", Type: probe.TypeTCP, Time: time.Unix(1_700_000_000, 0), OK: true}}
	sum, err := monitor.Checksum(rs)
	if err != nil {
		t.Fatal(err)
	}
	b := monitor.Batch{Seq: 1, Session: "s", Sum: sum, Results: rs}

	links["mon1"].h(ctx, envOf(t, channel.TypeMonData, b))
	acks := links["mon1"].sentOfType(channel.TypeMonDataAck)
	if len(acks) != 1 {
		t.Fatalf("%d acks, want 1 (a NAK)", len(acks))
	}
	if nak := decodeAck(t, acks[0]); nak.OK || nak.Seq != 1 || nak.Sum != sum || nak.Error == "" {
		t.Errorf("persist failure ack = %+v, want a NAK echoing seq+sum", nak)
	}
	if sink.persisted() != 0 {
		t.Error("samples persisted by a failed write")
	}

	links["mon1"].h(ctx, envOf(t, channel.TypeMonData, b)) // the re-send
	acks = links["mon1"].sentOfType(channel.TypeMonDataAck)
	if len(acks) != 2 {
		t.Fatalf("%d acks, want 2", len(acks))
	}
	if ok := decodeAck(t, acks[1]); !ok.OK || ok.Seq != 1 || ok.Sum != sum {
		t.Errorf("ack after persist = %+v", ok)
	}
	if sink.persisted() != 1 {
		t.Errorf("persisted %d samples, want 1", sink.persisted())
	}

	links["w1"].h(ctx, envOf(t, channel.TypeMonData, b))
	if n := len(links["w1"].sentOfType(channel.TypeMonDataAck)); n != 0 {
		t.Errorf("worker got %d acks", n)
	}
}

// An ingest that cannot ack (the plain MonitorIngestor interface) keeps
// working and the server sends no ack.
func TestMonitorIngestWithoutAckSupportSendsNone(t *testing.T) {
	rec := &ingestRec{}
	_, links := newMonitorMgr(t, fleet.MonitorSource{Ingest: rec}, false)
	links["mon1"].h(context.Background(), envOf(t, channel.TypeMonData, monitor.Batch{Seq: 1}))
	if got := rec.got(); len(got) != 1 {
		t.Fatalf("ingested %v", got)
	}
	if n := len(links["mon1"].sentOfType(channel.TypeMonDataAck)); n != 0 {
		t.Errorf("%d acks from a non-acking ingest", n)
	}
}

func TestMonitorStateRecordedForMonitorsOnly(t *testing.T) {
	m, links := newMonitorMgr(t, fleet.MonitorSource{}, false)
	ctx := context.Background()
	st := channel.MonStatePayload{Stalled: true, Reason: "no ack for 10m", Pending: 42, At: time.Now()}
	links["mon1"].h(ctx, envOf(t, channel.TypeMonState, st))
	links["w1"].h(ctx, envOf(t, channel.TypeMonState, st))
	infos := map[string]fleet.MachineInfo{}
	for _, in := range m.Machines() {
		infos[in.ID] = in
	}
	h := infos["mon1"].MonitorHealth
	if h == nil || !h.Stalled || h.Pending != 42 || h.Reason != "no ack for 10m" {
		t.Errorf("mon1 health = %+v", h)
	}
	if infos["w1"].MonitorHealth != nil {
		t.Error("a worker's mon-state was recorded")
	}
	// Recovery clears the alarm.
	links["mon1"].h(ctx, envOf(t, channel.TypeMonState, channel.MonStatePayload{Stalled: false, At: time.Now()}))
	if in, _ := m.Machine("mon1"); in.MonitorHealth == nil || in.MonitorHealth.Stalled {
		t.Errorf("health after recovery = %+v", in.MonitorHealth)
	}
}
