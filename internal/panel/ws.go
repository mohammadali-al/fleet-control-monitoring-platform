package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

// WebSocket endpoints.
//
//	/ws/events   machine state changes, one-shot command lifecycle and output
//	             (JSON text frames, see eventMsg), for every page.
//	/ws/shell    one interactive shell on a worker agent: the browser's xterm.js
//	             on one side, the agent's PTY on the other.
//	/ws/monitor  live probe results as the monitor agents deliver them (Monitor data page).
//	/ws/watchdog watchdog events as the worker agents forward them (Watchdog page).
//	/ws/pastebin the shared pastebin pad, pushed on every change (Pastebin page).
//
// The browser speaks to the main server only; the agent link stays behind the
// control channel. Origin is checked by the websocket library (same host).
func (s *server) routesWS(mux *http.ServeMux) {
	mux.HandleFunc("GET /ws/events", s.wsEvents)
	mux.HandleFunc("GET /ws/shell", s.wsShell)
	mux.HandleFunc("GET /ws/monitor", s.wsMonitor)
	mux.HandleFunc("GET /ws/watchdog", s.wsWatchdog)
	mux.HandleFunc("GET /ws/pastebin", s.wsPastebin)
}

const (
	wsWriteTimeout = 10 * time.Second
	wsReadLimit    = 64 << 10
)

// eventMsg is one frame on /ws/events.
//
//	{"type":"machine","machine":{...}}
//	{"type":"machine_removed","on":"<id>"}
//	{"type":"command","event":"queued|running|refused|exited", ...}
//	{"type":"chunk","session":..,"machine":..,"stream":"stdout|stderr","data":<base64>}
type eventMsg struct {
	Type    string             `json:"type"`
	Machine *fleet.MachineInfo `json:"machine,omitempty"`

	Event    string            `json:"event,omitempty"`
	Session  string            `json:"session,omitempty"`
	On       string            `json:"on,omitempty"` // machine id of a command or removal
	Command  string            `json:"command,omitempty"`
	Mode     string            `json:"mode,omitempty"`
	User     string            `json:"user,omitempty"`
	Shot     string            `json:"shot,omitempty"`
	State    string            `json:"state,omitempty"`
	Detail   string            `json:"detail,omitempty"`
	Exit     *exec.ExitPayload `json:"exit,omitempty"`
	Queued   *time.Time        `json:"queued_at,omitempty"`
	Started  *time.Time        `json:"started_at,omitempty"`
	Finished *time.Time        `json:"finished_at,omitempty"`

	Stream string `json:"stream,omitempty"`
	Data   []byte `json:"data,omitempty"`

	Maneuver *fleet.ManeuverRun `json:"maneuver,omitempty"`
}

func toEventMsg(ev fleet.Event) (eventMsg, bool) {
	switch ev.Kind {
	case fleet.EventMachine:
		return eventMsg{Type: "machine", Machine: ev.Info}, ev.Info != nil
	case fleet.EventMachineRemoved:
		return eventMsg{Type: "machine_removed", On: ev.Machine}, true
	case fleet.EventManeuver:
		return eventMsg{Type: "maneuver", Maneuver: ev.Maneuver}, ev.Maneuver != nil
	case fleet.EventExec:
		x := ev.Exec
		if x == nil {
			return eventMsg{}, false
		}
		if x.Kind == exec.EventChunk {
			// Shell output goes only to that shell's own socket.
			if x.Chunk == nil || x.Entry.Mode == exec.ModePTY {
				return eventMsg{}, false
			}
			return eventMsg{Type: "chunk", Session: x.SessionID, On: ev.Machine, Stream: x.Chunk.Stream, Data: x.Chunk.Data}, true
		}
		m := eventMsg{
			Type: "command", Event: x.Kind, Session: x.SessionID, On: ev.Machine,
			Command: x.Entry.Command, Mode: x.Entry.Mode, User: x.Entry.User, Shot: x.Entry.Shot,
			State: x.Entry.State, Exit: x.Exit,
		}
		if !x.Entry.Queued.IsZero() {
			t := x.Entry.Queued
			m.Queued = &t
		}
		if !x.Entry.Started.IsZero() {
			t := x.Entry.Started
			m.Started = &t
		}
		if !x.Entry.Finished.IsZero() {
			t := x.Entry.Finished
			m.Finished = &t
		}
		if x.State != nil {
			m.Detail = x.State.Detail
		}
		return m, true
	}
	return eventMsg{}, false
}

func (s *server) wsEvents(w http.ResponseWriter, r *http.Request) {
	if s.be == nil {
		writeJSON(w, http.StatusServiceUnavailable, errBody("the panel has no backend configured"))
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already written the reply
	}
	defer c.CloseNow()
	if r.URL.Query().Get("live") == "1" {
		s.wsLiveEvents(c, r)
		return
	}
	c.SetReadLimit(wsReadLimit)
	ctx := c.CloseRead(r.Context())

	sub := s.be.Bus().Subscribe(nil)
	defer sub.Close()
	if err := writeJSONFrame(ctx, c, map[string]string{"type": "hello"}); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				_ = c.Close(websocket.StatusTryAgainLater, "lagging: reconnect and reload")
				return
			}
			msg, send := toEventMsg(ev)
			if !send {
				continue
			}
			if err := writeJSONFrame(ctx, c, msg); err != nil {
				return
			}
		}
	}
}

// observeSocket accepts a WebSocket for one of the Observe pages. ok is false
// when the reply (503 or the handshake error) has already been written.
func (s *server) observeSocket(w http.ResponseWriter, r *http.Request) (c *websocket.Conn, ctx context.Context, o *fleet.Observe, ob observer, ok bool) {
	if s.be == nil {
		writeJSON(w, http.StatusServiceUnavailable, errBody("the panel has no backend configured"))
		return
	}
	ob, isObs := s.be.(observer)
	if isObs {
		o = ob.Observe()
	}
	if o == nil {
		writeJSON(w, http.StatusServiceUnavailable, errBody("this server has no monitor or watchdog backend configured"))
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already written the reply
	}
	c.SetReadLimit(wsReadLimit)
	return c, c.CloseRead(r.Context()), o, ob, true
}

// wsMonitor streams the probe results the monitor agents deliver:
//
//	{"type":"hello"}
//	{"type":"samples","points":[{"agent":..,"target":..,"history_key":..,"type":"http","t":..,"ms":..,"ok":true}, ...]}
//
// The page loads a snapshot from /api/monitor/live and then appends these.
func (s *server) wsMonitor(w http.ResponseWriter, r *http.Request) {
	c, ctx, o, _, ok := s.observeSocket(w, r)
	if !ok {
		return
	}
	defer c.CloseNow()
	if o.Series == nil {
		_ = c.Close(websocket.StatusInternalError, "no monitor sink")
		return
	}
	feed, cancel := o.Series.Subscribe()
	defer cancel()
	if err := writeJSONFrame(ctx, c, map[string]string{"type": "hello"}); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case pts := <-feed:
			if err := writeJSONFrame(ctx, c, map[string]any{"type": "samples", "points": pts}); err != nil {
				return
			}
		}
	}
}

// wsWatchdog streams watchdog events as they arrive from the worker agents:
//
//	{"type":"hello"}
//	{"type":"event","event":{"machine":..,"time":..,"kind":..,...}}
func (s *server) wsWatchdog(w http.ResponseWriter, r *http.Request) {
	c, ctx, _, ob, ok := s.observeSocket(w, r)
	if !ok {
		return
	}
	defer c.CloseNow()
	feed, cancel := ob.SubscribeWatchdog()
	defer cancel()
	if err := writeJSONFrame(ctx, c, map[string]string{"type": "hello"}); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-feed:
			if err := writeJSONFrame(ctx, c, map[string]any{"type": "event", "event": ev}); err != nil {
				return
			}
		}
	}
}

func writeJSONFrame(ctx context.Context, c *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, b)
}

// ---- interactive shell ----

// Frames on /ws/shell.
//
//	browser -> server  binary: keystrokes (sent to the PTY)
//	                   text:   {"type":"resize","cols":N,"rows":N}
//	                           {"type":"confirm","line":"..."}  (operator confirmed a refused line)
//	server -> browser  binary: terminal output (replayed scrollback on attach, then live)
//	                   text:   {"type":"session","session":"s-..","machine":".."}
//	                           {"type":"state","state":"queued|running"}
//	                           {"type":"refused","line":"..","reason":".."}
//	                           {"type":"exit","code":N,"reason":".."}
//	                           {"type":"error","error":".."}
type shellCtl struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
	Line string `json:"line,omitempty"`
}

type shellOut struct {
	Type    string `json:"type"`
	Session string `json:"session,omitempty"`
	Machine string `json:"machine,omitempty"`
	State   string `json:"state,omitempty"`
	Line    string `json:"line,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Code    *int   `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
}

const shellReplayChunkBytes = 16 << 10

func (s *server) wsShell(w http.ResponseWriter, r *http.Request) {
	if s.be == nil {
		writeJSON(w, http.StatusServiceUnavailable, errBody("the panel has no backend configured"))
		return
	}
	q := r.URL.Query()
	session := q.Get("session")
	machine := q.Get("machine")
	cols, rows := dim(q.Get("cols")), dim(q.Get("rows"))
	user := operatorFrom(r)
	reattach := session != ""

	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(wsReadLimit)
	ctx, stop := context.WithCancel(r.Context())
	defer stop()

	if !reattach {
		session = exec.NewSessionID()
		if _, err := s.be.OpenShell(fleet.ShellRequest{Machine: machine, User: user, Session: session, Cols: cols, Rows: rows}); err != nil {
			_ = writeJSONFrame(ctx, c, shellOut{Type: "error", Error: err.Error()})
			_ = c.Close(websocket.StatusNormalClosure, "not opened")
			return
		}
		s.log.Info("shell opened", "component", "panel", "operator", user, "machine", machine, "session", session)
	}

	att, err := s.be.AttachShell(fleet.AttachRequest{Session: session, User: user, Machine: machine})
	if err != nil {
		_ = writeJSONFrame(ctx, c, shellOut{Type: "error", Error: err.Error()})
		_ = c.Close(websocket.StatusNormalClosure, "not attached")
		return
	}
	defer func() {
		att.Detach()
		s.log.Info("shell detached", "component", "panel", "operator", user, "machine", att.Machine, "session", att.Session)
	}()
	if reattach {
		s.log.Info("shell reattached", "component", "panel", "operator", user, "machine", att.Machine, "session", att.Session)
	}

	if err := writeJSONFrame(ctx, c, shellOut{Type: "session", Session: att.Session, Machine: att.Machine}); err != nil {
		return
	}
	if att.State != "" {
		if err := writeJSONFrame(ctx, c, shellOut{Type: "state", State: att.State}); err != nil {
			return
		}
	}

	lt := &lineTracker{}
	done := make(chan struct{})
	go func() { // server -> browser
		defer func() {
			stop()
			close(done)
		}()
		s.pumpShell(ctx, c, att, lt)
	}()

	// browser -> server
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		switch typ {
		case websocket.MessageBinary:
			lt.feed(data)
			err = s.be.ShellInput(opCtx, att.Session, data)
		case websocket.MessageText:
			var ctl shellCtl
			if json.Unmarshal(data, &ctl) != nil {
				break
			}
			switch ctl.Type {
			case "resize":
				if ctl.Cols > 0 && ctl.Rows > 0 {
					err = s.be.ShellResize(opCtx, att.Session, ctl.Cols, ctl.Rows)
				}
			case "confirm":
				s.log.Warn("dangerous shell line confirmed", "component", "panel", "operator", user, "machine", att.Machine, "session", att.Session, "line", ctl.Line)
				err = s.be.ShellConfirm(opCtx, att.Session, ctl.Line)
			}
		}
		cancel()
		if err != nil {
			_ = writeJSONFrame(ctx, c, shellOut{Type: "error", Error: err.Error()})
		}
	}
	stop() // end the pump; detaches without cancelling the agent PTY
	_ = c.Close(websocket.StatusNormalClosure, "")
	<-done
}

func dim(v string) uint16 {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 1000 {
		return 0
	}
	return uint16(n)
}

// pumpShell replays the session's scrollback buffer and then relays live
// events to the browser until the session ends, another viewer takes over, or
// the socket closes.
func (s *server) pumpShell(ctx context.Context, c *websocket.Conn, att *fleet.ShellAttachment, lt *lineTracker) {
	for off := 0; off < len(att.Scrollback); off += shellReplayChunkBytes {
		end := off + shellReplayChunkBytes
		if end > len(att.Scrollback) {
			end = len(att.Scrollback)
		}
		wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
		err := c.Write(wctx, websocket.MessageBinary, att.Scrollback[off:end])
		cancel()
		if err != nil {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-att.Evicted:
			_ = writeJSONFrame(ctx, c, shellOut{Type: "error", Error: "session attached elsewhere"})
			_ = c.Close(websocket.StatusNormalClosure, "attached elsewhere")
			return
		case ev, ok := <-att.Events:
			if !ok {
				_ = c.Close(websocket.StatusTryAgainLater, "lagging")
				return
			}
			var err error
			switch ev.Kind {
			case exec.EventQueued:
				err = writeJSONFrame(ctx, c, shellOut{Type: "state", State: "queued"})
			case exec.EventRunning:
				err = writeJSONFrame(ctx, c, shellOut{Type: "state", State: "running"})
			case exec.EventChunk:
				if ev.Chunk != nil {
					wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
					err = c.Write(wctx, websocket.MessageBinary, ev.Chunk.Data)
					cancel()
				}
			case exec.EventRefused:
				reason := ""
				if ev.State != nil {
					reason = ev.State.Detail
				}
				err = writeJSONFrame(ctx, c, shellOut{Type: "refused", Line: lt.last(), Reason: reason})
			case exec.EventExited:
				out := shellOut{Type: "exit"}
				if ev.Exit != nil {
					code := ev.Exit.ExitCode
					out.Code, out.Reason, out.Error = &code, ev.Exit.Reason, ev.Exit.Error
				}
				_ = writeJSONFrame(ctx, c, out)
				_ = c.Close(websocket.StatusNormalClosure, "shell ended")
				return
			}
			if err != nil {
				return
			}
		}
	}
}

// lineTracker follows the line the operator is typing so that, when the agent
// refuses it, the confirmation dialog can show it. It is a best-effort guess
// (history and cursor keys defeat it): the token minted for the guessed line
// only works if the guess is exactly what the agent saw, so a wrong guess
// fails safe, on the agent.
type lineTracker struct {
	mu   sync.Mutex
	buf  []rune
	prev string // the most recently completed line
}

func (t *lineTracker) feed(data []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range string(data) {
		switch {
		case r == '\r' || r == '\n':
			if len(t.buf) > 0 {
				t.prev = string(t.buf)
			}
			t.buf = t.buf[:0]
		case r == 0x7f || r == 0x08:
			if len(t.buf) > 0 {
				t.buf = t.buf[:len(t.buf)-1]
			}
		case r == 0x15 || r == 0x03: // Ctrl-U, Ctrl-C
			t.buf = t.buf[:0]
		case r >= 0x20 && r != 0x7f:
			t.buf = append(t.buf, r)
		}
	}
}

func (t *lineTracker) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.prev
}
