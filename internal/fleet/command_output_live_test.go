package fleet

import (
	"bytes"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

func TestCommandOutputRetainsTailAndLegacyPrefix(t *testing.T) {
	m := &Manager{
		bus: newBus(), outputs: map[string]*outBuf{}, history: map[string]Command{}, sessions: map[string]string{},
	}
	id := "s-tail"
	m.remember(id, "worker")
	entry := exec.Entry{SessionID: id, Mode: exec.ModeOneShot, State: exec.StateQueued}
	m.commitCommand("worker", exec.Event{Kind: exec.EventQueued, SessionID: id, Entry: entry}, nil)
	old := bytes.Repeat([]byte("a"), maxOutputBytes)
	next := bytes.Repeat([]byte("z"), outputRecordBytes)
	for i, raw := range [][]byte{old, next} {
		entry.OutputBytes += uint64(len(raw))
		m.commitCommand("worker", exec.Event{
			Kind: exec.EventChunk, SessionID: id, Entry: entry,
			Chunk: &exec.ChunkPayload{Stream: []string{"stdout", "stderr"}[i], Data: raw},
		}, nil)
	}
	entry.State, entry.Finished = exec.StateFinished, time.Now()
	entry.Exit = &exec.ExitPayload{Reason: exec.ReasonRefused, ExitCode: 126}
	entry.Refusal = "fixture refusal"
	m.commitCommand("worker", exec.Event{Kind: exec.EventExited, SessionID: id, Entry: entry, Exit: entry.Exit}, nil)

	out := m.Output(id)
	if len(out) != 2 || out[0].Text != string(old) || out[1].Text != "[output truncated]" {
		t.Fatal("legacy capture did not retain the unchanged prefix and truncation note")
	}
	rows := m.LiveCommandOutput([]string{id}, nil)
	head := rows[id].(CommandOutputHead)
	if !head.Available || head.Start != outputRecordBytes || head.Next != entry.OutputBytes || !head.Closed ||
		head.Exit.Reason != exec.ReasonRefused || head.Refusal != entry.Refusal {
		t.Fatalf("incorrect retained interval or terminal result: %+v", head)
	}
	var records []CommandOutputRecord
	for key, item := range rows {
		if strings.HasPrefix(key, id+":") {
			records = append(records, item.(CommandOutputRecord))
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Start < records[j].Start })
	var raw []byte
	for _, r := range records {
		if r.Start != head.Start+uint64(len(raw)) {
			t.Fatalf("gap in replay at %d", r.Start)
		}
		raw = append(raw, r.Data...)
	}
	if want := append(old[outputRecordBytes:], next...); !bytes.Equal(raw, want) ||
		records[len(records)-1].Stream != "stderr" {
		t.Fatal("retained replay does not equal the original tail")
	}

	// Evict the command from legacy history while its live output is still
	// retained. A card can obtain the terminal result from the output head.
	for i := 0; i < maxSessions; i++ {
		m.remember(exec.NewSessionID(), "worker")
	}
	if _, _, ok := m.Command(id); ok {
		t.Fatal("fixture did not evict the command")
	}
	if got := m.LiveCommandOutput([]string{id}, []string{id})[id].(CommandOutputHead); !got.Closed || got.Exit == nil {
		t.Fatalf("terminal result was lost at history eviction: %+v", got)
	}
	m.clearOutputTail(id, m.liveOutput.tails[id])
	head = m.LiveCommandOutput([]string{id}, nil)[id].(CommandOutputHead)
	if head.Start != head.Next || head.Next != entry.OutputBytes || !head.Closed {
		t.Fatalf("cleared bytes must be explicitly unavailable: %+v", head)
	}
}
