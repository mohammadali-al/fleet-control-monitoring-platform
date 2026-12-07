package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

type commandLiveView struct {
	liveHead
	items map[string]json.RawMessage
}

func subscribeCommands(t *testing.T, e *testEnv, ctx context.Context, ws *websocket.Conn, id, stream, scope string) *commandLiveView {
	t.Helper()
	liveSend(t, ctx, ws, liveControl{Type: "live_subscribe", ID: id, Stream: stream, Scope: scope})
	var ready liveReady
	liveReadType(t, ctx, ws, "live_ready", &ready)
	path := "/api/live/" + stream + "?scope=" + url.QueryEscape(scope)
	var snap liveSnapshot
	fetchLive(t, e.srv, path, "alice", "", 200, &snap)
	if ready.ID != id || snap.Epoch != ready.Epoch || snap.Revision < ready.Revision {
		t.Fatalf("ready %+v and snapshot %+v do not share a cut", ready, snap)
	}
	view := &commandLiveView{liveHead{id, snap.Epoch, snap.Revision}, make(map[string]json.RawMessage)}
	for _, item := range snap.Items {
		view.items[item.Key] = item.Value
	}
	liveSend(t, ctx, ws, liveControl{Type: "live_ack", ID: id, Epoch: ready.Epoch, Revision: &ready.Revision})
	return view
}

func (v *commandLiveView) apply(t *testing.T, ctx context.Context, ws *websocket.Conn) {
	t.Helper()
	var patch livePatch
	liveReadType(t, ctx, ws, "live_patch", &patch)
	if patch.ID != v.ID || patch.Epoch != v.Epoch {
		t.Fatalf("unexpected patch %+v", patch)
	}
	if patch.Revision > v.Revision {
		if patch.Base != v.Revision {
			t.Fatalf("revision gap %d -> %d", v.Revision, patch.Base)
		}
		v.Revision = patch.Revision
		for _, k := range patch.Removals {
			delete(v.items, k)
		}
		for _, row := range patch.Upserts {
			v.items[row.Key] = row.Value
		}
	}
	liveSend(t, ctx, ws, liveControl{Type: "live_ack", ID: v.ID, Epoch: v.Epoch, Revision: &patch.Revision})
}

func (v *commandLiveView) command(id string) fleet.Command {
	var row fleet.Command
	_ = json.Unmarshal(v.items[id], &row)
	return row
}

func (v *commandLiveView) head(id string) fleet.CommandOutputHead {
	var head fleet.CommandOutputHead
	_ = json.Unmarshal(v.items[id], &head)
	return head
}

func submitLiveCommands(t *testing.T, e *testEnv, command string, machines ...string) submitResponse {
	t.Helper()
	var reply submitResponse
	status := e.call(t, http.MethodPost, "/api/commands", map[string]any{
		"machines": machines, "command": command,
	}, &reply, "Remote-User", "alice")
	if status != http.StatusAccepted || len(reply.Results) != len(machines) || reply.Shot == "" {
		t.Fatalf("submit: %d, %+v", status, reply)
	}
	return reply
}

func liveEventsForCommands(t *testing.T, e *testEnv) (*websocket.Conn, context.Context) {
	t.Helper()
	ws, ctx := liveDial(t, e.srv, "?live=1", "alice")
	var hello struct {
		Live struct{ Streams map[string]string }
	}
	liveReadType(t, ctx, ws, "hello", &hello)
	for _, name := range []string{"commands.list", "commands.output"} {
		if hello.Live.Streams[name] != "latest" {
			t.Fatalf("missing topic %s in %+v", name, hello)
		}
	}
	return ws, ctx
}

func TestCommandLiveQueueAndShell(t *testing.T) {
	e := newEnv(t)
	e.loop.SetOnline("w2", true)
	e.waitState(t, "w2", fleet.StateOnline)
	ws, ctx := liveEventsForCommands(t, e)
	list := subscribeCommands(t, e, ctx, ws, "list", "commands.list", "oneshot")
	blockers := submitLiveCommands(t, e, "sleep 15", "w1", "w2")
	a := submitLiveCommands(t, e, "printf a", "w1", "w2")
	b := submitLiveCommands(t, e, "printf b", "w1", "w2")
	for list.command(b.Results[0].Session).Position != 2 || list.command(b.Results[1].Session).Position != 2 {
		list.apply(t, ctx, ws)
	}
	for i, res := range a.Results {
		row := list.command(res.Session)
		if row.Shot != a.Shot || row.User != "alice" || row.Position != 1 || row.Mode != exec.ModeOneShot {
			t.Fatalf("unexpected command row: %+v", row)
		}
		if st := e.call(t, "POST", "/api/commands/"+res.Session+"/cancel", map[string]any{}, nil); st != 200 {
			t.Fatalf("cancel queue %d: %d", i, st)
		}
	}
	for list.command(b.Results[0].Session).Position != 1 || list.command(b.Results[1].Session).Position != 1 {
		list.apply(t, ctx, ws)
	}
	for _, res := range a.Results {
		if row := list.command(res.Session); row.Exit == nil || row.Exit.Reason != exec.ReasonCancelled || row.Finished == nil {
			t.Fatalf("missing cancellation result: %+v", row)
		}
	}
	// Stop list patches before subscribing to the shell projection.
	liveSend(t, ctx, ws, liveControl{Type: "live_unsubscribe", ID: "list"})
	pty := subscribeCommands(t, e, ctx, ws, "shells", "commands.list", "pty.active")
	headers := http.Header{"Remote-User": {"alice"}}
	shell, shellCtx := dialWithHeaders(t, e.wsURL("/ws/shell?machine=w1"), headers)
	var open shellOut
	if err := readJSON(shellCtx, shell, &open); err != nil || open.Type != "session" {
		t.Fatalf("open shell: %+v %v", open, err)
	}
	waitShellRunning(t, shellCtx, shell)
	for pty.command(open.Session).State != exec.StateRunning {
		pty.apply(t, ctx, ws)
	}
	if err := shell.Write(shellCtx, websocket.MessageBinary, []byte("printf 'replay-%s\\n' 428\r")); err != nil {
		t.Fatal(err)
	}
	readShellUntil(t, shellCtx, shell, "replay-428")
	_ = shell.Close(websocket.StatusNormalClosure, "detach")
	shell, shellCtx = dialWithHeaders(t, e.wsURL("/ws/shell?machine=w1&session="+open.Session), headers)
	readShellUntil(t, shellCtx, shell, "replay-428")
	if st := e.call(t, "POST", "/api/commands/"+open.Session+"/cancel", map[string]any{}, nil); st != 200 {
		t.Fatalf("cancel PTY: %d", st)
	}
	for pty.items[open.Session] != nil {
		pty.apply(t, ctx, ws)
	}
	for _, row := range blockers.Results {
		e.call(t, "POST", "/api/commands/"+row.Session+"/cancel", map[string]any{}, nil)
	}
}

func TestCommandLiveOutputReconnect(t *testing.T) {
	e := newEnv(t)
	e.loop.SetOnline("w2", true)
	e.waitState(t, "w2", fleet.StateOnline)
	shot := submitLiveCommands(t, e, "printf 'A\\342'; sleep .4; printf E >&2; sleep .4; printf '\\202\\254Z'", "w1", "w2")
	ids := []string{shot.Results[0].Session, shot.Results[1].Session}
	scope := strings.Join(ids, ",")
	ws, ctx := liveEventsForCommands(t, e)
	view := subscribeCommands(t, e, ctx, ws, "out", "commands.output", scope)
	for view.head(ids[0]).Next < 2 || view.head(ids[1]).Next < 2 {
		view.apply(t, ctx, ws)
	}
	_ = ws.CloseNow()
	deadline := time.Now().Add(5 * time.Second)
	for {
		closed := true
		for _, id := range ids {
			row, _, ok := e.m.Command(id)
			closed = closed && ok && row.State == exec.StateFinished
		}
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture commands did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ws, ctx = liveEventsForCommands(t, e)
	revision := view.Revision
	liveSend(t, ctx, ws, liveControl{Type: "live_subscribe", ID: "out", Stream: "commands.output", Scope: scope,
		Epoch: view.Epoch, Revision: &revision})
	var ready liveReady
	liveReadType(t, ctx, ws, "live_ready", &ready)
	if ready.ReplayFrom == nil || *ready.ReplayFrom != revision || ready.Revision <= revision {
		t.Fatalf("expected socket replay from %d, got %+v", revision, ready)
	}
	for view.Revision < ready.Revision {
		view.apply(t, ctx, ws)
	}
	for _, id := range ids {
		head := view.head(id)
		if !head.Available || head.Start != 0 || head.Next != 6 || !head.Closed || head.Exit == nil || head.Exit.ExitCode != 0 {
			t.Fatalf("wrong head: %+v", head)
		}
		var records []fleet.CommandOutputRecord
		for key, raw := range view.items {
			if strings.HasPrefix(key, id+":") {
				var record fleet.CommandOutputRecord
				if err := json.Unmarshal(raw, &record); err != nil {
					t.Fatal(err)
				}
				records = append(records, record)
			}
		}
		sort.Slice(records, func(i, j int) bool { return records[i].Start < records[j].Start })
		wantStreams := []string{"stdout", "stderr", "stdout"}
		if len(records) != len(wantStreams) {
			t.Fatalf("wrong records: %+v", records)
		}
		var raw []byte
		for i, record := range records {
			if record.Start != uint64(len(raw)) || record.Stream != wantStreams[i] {
				t.Fatalf("invalid record %d: %+v", i, record)
			}
			raw = append(raw, record.Data...)
		}
		if !bytes.Equal(raw, []byte{'A', 0xe2, 'E', 0x82, 0xac, 'Z'}) {
			t.Fatalf("replayed bytes = %x", raw)
		}
	}
	path := "/api/live/commands.output?scope=" + url.QueryEscape(scope)
	var snap liveSnapshot
	h := fetchLive(t, e.srv, path, "alice", "", 200, &snap)
	if snap.Revision != view.Revision || len(snap.Items) != len(view.items) {
		t.Fatalf("snapshot and replay disagree: %+v", snap)
	}
	fetchLive(t, e.srv, path, "alice", h.Get("ETag"), 304, nil)
	fetchLive(t, e.srv, "/api/live/commands.output?scope=a,a", "alice", "", 400, nil)
}
