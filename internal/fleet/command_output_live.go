package fleet

import (
	"bytes"
	"container/list"
	"strconv"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

const (
	CommandOneShotDirty = "commands.oneshot"
	CommandPTYDirty     = "commands.pty"
	CommandOutputDirty  = "commands.output"

	outputRecordBytes  = 8 << 10
	outputRecordLimit  = 256
	outputBudgetBytes  = 32 << 20
	outputSessionLimit = 2048
	outputPreviewBytes = 512
)

func commandListKind(mode string) string {
	if mode == exec.ModePTY {
		return CommandPTYDirty
	}
	return CommandOneShotDirty
}

// CommandOutputHead describes the retained byte interval [Start, Next).
// Offsets include bytes from both streams and never restart within a session.
type CommandOutputHead struct {
	Start     uint64            `json:"start"`
	Next      uint64            `json:"next"`
	Available bool              `json:"available"`
	Closed    bool              `json:"closed"`
	Exit      *exec.ExitPayload `json:"exit,omitempty"`
	Refusal   string            `json:"refusal,omitempty"`
	Finished  *time.Time        `json:"finished_at,omitempty"`
}

type CommandOutputRecord struct {
	Start  uint64 `json:"start"`
	Stream string `json:"stream"`
	Data   []byte `json:"data"`
}

type commandOutputTail struct {
	head    CommandOutputHead
	records []CommandOutputRecord
	slot    int
	lastUse *list.Element
}

// commandOutputStore is guarded by Manager.omu. The legacy captured prefix
// and this replay tail have independent limits and can expire independently.
type commandOutputStore struct {
	tails map[string]*commandOutputTail
	lru   list.List
	bytes int
}

func (m *Manager) commitCommand(machine string, ev exec.Event, neighbors []string) {
	id := ev.SessionID
	m.omu.Lock()
	if ev.Kind == exec.EventChunk {
		if ev.Entry.Mode == exec.ModeOneShot && ev.Chunk != nil && len(ev.Chunk.Data) != 0 {
			if _, retained := m.sessions[id]; retained {
				m.appendOutput(id, ev.Chunk)
			}
			m.advanceCommandOutput(ev)
		}
		m.omu.Unlock()
		return
	}
	if _, retained := m.sessions[id]; retained {
		m.history[id] = commandFromEntry(machine, ev.Entry)
	}
	if ev.Entry.Mode == exec.ModeOneShot {
		m.advanceCommandOutput(ev)
	}
	m.omu.Unlock()

	m.bus.MarkDirty(commandListKind(ev.Entry.Mode), id)
	for _, neighbor := range neighbors {
		m.bus.MarkDirty(CommandOneShotDirty, neighbor)
		m.bus.MarkDirty(CommandPTYDirty, neighbor)
	}
}

func (m *Manager) advanceCommandOutput(ev exec.Event) {
	store := &m.liveOutput
	if store.tails == nil {
		store.tails = make(map[string]*commandOutputTail)
	}
	id := ev.SessionID
	tail := store.tails[id]
	if tail == nil {
		initial := ev.Entry.OutputBytes
		if ev.Chunk != nil {
			initial -= uint64(len(ev.Chunk.Data))
		}
		tail = &commandOutputTail{head: CommandOutputHead{Start: initial, Next: initial, Available: true}}
		tail.lastUse = store.lru.PushBack(id)
		store.tails[id] = tail
	} else {
		store.lru.MoveToBack(tail.lastUse)
	}

	if ev.Chunk != nil {
		data := ev.Chunk.Data
		if len(data) >= maxOutputBytes {
			for len(tail.records) != 0 {
				m.dropOutputRecord(id, tail)
			}
			data = data[len(data)-maxOutputBytes:]
			tail.head.Next = ev.Entry.OutputBytes - uint64(len(data))
		}
		for len(data) != 0 {
			tail.append(id, ev.Chunk.Stream, &data, m.bus)
		}
		store.bytes += len(ev.Chunk.Data)
		// Bytes skipped before recording were never charged to the store.
		store.bytes -= max(0, len(ev.Chunk.Data)-maxOutputBytes)
		for len(tail.records) > outputRecordLimit || tail.head.Next-tail.records[0].Start > maxOutputBytes {
			m.dropOutputRecord(id, tail)
		}
		tail.head.Start = tail.records[0].Start
	}
	tail.head.Refusal = ev.Entry.Refusal
	if ev.Exit != nil {
		tail.head.Closed = true
		tail.head.Exit = ev.Entry.Exit
		finished := ev.Entry.Finished
		tail.head.Finished = &finished
	}
	m.bus.MarkDirty(CommandOutputDirty, id)

	for len(store.tails) > outputSessionLimit {
		oldest := store.lru.Front()
		oldID := oldest.Value.(string)
		old := store.tails[oldID]
		m.clearOutputTail(oldID, old)
		delete(store.tails, oldID)
		store.lru.Remove(oldest)
	}
	if store.bytes > outputBudgetBytes {
		for item := store.lru.Front(); item != nil && store.bytes > outputBudgetBytes; item = item.Next() {
			oldID := item.Value.(string)
			m.clearOutputTail(oldID, store.tails[oldID])
		}
	}
}

// append fills the current record on the same stream before allocating a
// new slot. Keep records suitable for small, independently coalesced patches.
func (t *commandOutputTail) append(id, stream string, data *[]byte, bus *Bus) {
	last := len(t.records) - 1
	if last < 0 || t.records[last].Stream != stream || len(t.records[last].Data) == outputRecordBytes {
		t.records = append(t.records, CommandOutputRecord{Start: t.head.Next, Stream: stream})
		last++
	}
	rec := &t.records[last]
	n := min(len(*data), outputRecordBytes-len(rec.Data))
	rec.Data = append(rec.Data, (*data)[:n]...)
	*data = (*data)[n:]
	t.head.Next += uint64(n)
	bus.MarkDirty(CommandOutputDirty, outputRecordKey(id, (t.slot+last)%(2*outputRecordLimit)))
}

func outputRecordKey(id string, slot int) string {
	return id + ":" + strconv.Itoa(slot)
}

func (m *Manager) dropOutputRecord(id string, t *commandOutputTail) {
	m.liveOutput.bytes -= len(t.records[0].Data)
	t.records[0] = CommandOutputRecord{}
	t.records = t.records[1:]
	m.bus.MarkDirty(CommandOutputDirty, outputRecordKey(id, t.slot))
	t.slot = (t.slot + 1) % (2 * outputRecordLimit)
}

func (m *Manager) clearOutputTail(id string, t *commandOutputTail) {
	for len(t.records) != 0 {
		m.dropOutputRecord(id, t)
	}
	t.head.Start = t.head.Next
	m.bus.MarkDirty(CommandOutputDirty, id)
}

// LiveCommandOutput reads all requested sessions under the same owner lock.
// A nil keys slice requests the retained baseline for the entire scope.
func (m *Manager) LiveCommandOutput(sessions, keys []string) map[string]any {
	m.omu.Lock()
	defer m.omu.Unlock()
	rows := make(map[string]any)
	if keys == nil {
		for _, id := range sessions {
			rows[id] = m.outputHead(id)
			if tail := m.liveOutput.tails[id]; tail != nil {
				for i, rec := range tail.records {
					rows[outputRecordKey(id, (tail.slot+i)%(2*outputRecordLimit))] = cloneOutputRecord(rec)
				}
			}
		}
		return rows
	}
	for _, key := range keys {
		id, index, record := strings.Cut(key, ":")
		if !record {
			rows[id] = m.outputHead(id)
			continue
		}
		slot, _ := strconv.Atoi(index)
		if tail := m.liveOutput.tails[id]; tail != nil {
			i := (slot - tail.slot + 2*outputRecordLimit) % (2 * outputRecordLimit)
			if i < len(tail.records) {
				rows[key] = cloneOutputRecord(tail.records[i])
			}
		}
	}
	return rows
}

func (m *Manager) outputHead(id string) CommandOutputHead {
	if tail := m.liveOutput.tails[id]; tail != nil {
		return tail.head
	}
	row := m.history[id]
	return CommandOutputHead{
		Closed: row.State == exec.StateFinished, Exit: row.Exit, Refusal: row.Refusal, Finished: row.Finished,
	}
}

func cloneOutputRecord(rec CommandOutputRecord) CommandOutputRecord {
	rec.Data = bytes.Clone(rec.Data)
	return rec
}

// LiveCommandPreviews seeds newly discovered cards from the same raw records
// the output topic projects. The full retained cut comes from commands.output.
func (m *Manager) LiveCommandPreviews(ids []string) map[string][]CommandOutputRecord {
	m.omu.Lock()
	defer m.omu.Unlock()
	seeds := make(map[string][]CommandOutputRecord)
	for _, id := range ids {
		tail := m.liveOutput.tails[id]
		if tail == nil {
			continue
		}
		remaining := outputPreviewBytes
		for _, rec := range tail.records {
			rec.Data = rec.Data[:min(remaining, len(rec.Data))]
			seeds[id] = append(seeds[id], cloneOutputRecord(rec))
			remaining -= len(rec.Data)
			if remaining == 0 {
				break
			}
		}
	}
	return seeds
}
