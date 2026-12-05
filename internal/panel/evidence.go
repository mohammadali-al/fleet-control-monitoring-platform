package panel

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

// Evidence page API (internal/evidence, T-0009): the session browser, pull +
// sync status, the segment manifest and exports. Packet detail is obtained only
// through an explicit export (T-0106): no API path decodes packet records.
//
//	GET  /api/evidence/sessions?machine=&kind=&q=            sessions in the archive
//	GET  /api/evidence/sessions/{machine}/{session}/records  export-required notice (no decoding)
//	GET  /api/evidence/sync                                  per worker agent sync status + archive disk
//	POST /api/evidence/pull {machine}                        start a pull (machine empty = every online worker)
//	GET  /api/evidence/manifest/{machine}                    archived segments of a machine
//	GET  /api/evidence/export?format=&machine=&session=&from=&to=   download pcapng, csv or json
func (s *server) routesEvidence(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/evidence/sessions", s.observed(s.evSessions))
	mux.HandleFunc("GET /api/evidence/sessions/{machine}/{session}/records", s.observed(s.evRecords))
	mux.HandleFunc("GET /api/evidence/sync", s.observed(s.evSync))
	mux.HandleFunc("POST /api/evidence/pull", s.observed(s.evPull))
	mux.HandleFunc("GET /api/evidence/manifest/{machine}", s.observed(s.evManifest))
	mux.HandleFunc("GET /api/evidence/export", s.observed(s.evExport))
}

type evSession struct {
	Session  string    `json:"session"`
	Machine  string    `json:"machine"`
	Kind     string    `json:"kind"` // oneshot | pty | "" (not in the command history)
	Command  string    `json:"command,omitempty"`
	User     string    `json:"user,omitempty"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	Segments int       `json:"segments"`
	// Packets is the number of captured records attributed to this session from
	// binary metadata and manifest counts (never by decoding packet records).
	// When PacketsKnown is false the exact count is unavailable — a legacy
	// segment shared across sessions hides the per-session split until an
	// explicit offline conversion builds its metadata — and Packets is only the
	// known lower bound, not an exact total. The UI shows it as unknown/partial.
	Packets      int  `json:"packets"`
	PacketsKnown bool `json:"packets_known"`
	Shared       bool `json:"shared"`
	// Dropped is the summed drop count of the session's segments; DroppedKnown
	// is false when a contributing segment carries no drop summary.
	Dropped      uint64 `json:"dropped"`
	DroppedKnown bool   `json:"dropped_known"`
	// Online is whether the worker agent is connected now.
	Online bool `json:"online"`
}

// segmentSessionPackets returns the per-session record counts a segment
// contributes, from binary metadata and manifest counts only — never by
// decoding packet records. known is false when the segment carries no usable
// per-session summary (a legacy object, or a legacy segment shared across
// sessions): the caller must then treat the session's count as unavailable
// rather than inventing a zero or an exact total.
func segmentSessionPackets(arch *evidence.Archive, machine string, seg evidence.ArchivedSegment, ids []string) (counts map[string]int, known bool) {
	switch seg.Format {
	case "fev":
		stats, err := arch.SessionSegmentStats(machine, seg)
		if err != nil {
			return nil, false
		}
		counts = map[string]int{}
		for _, id := range ids {
			st, ok := stats[id]
			if !ok {
				return nil, false
			}
			counts[id] = st.Records
		}
		return counts, true
	case "legacy":
		// Byte-preserved legacy object in the binary store: no metadata until an
		// explicit offline conversion builds it.
		return nil, false
	default:
		// Classic NDJSON segment: the manifest's whole-segment record count is
		// authoritative only when the segment belongs to a single session.
		if len(ids) == 1 {
			return map[string]int{ids[0]: seg.Records}, true
		}
		return nil, false
	}
}

func (s *server) evSessions(w http.ResponseWriter, r *http.Request, ob observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	q := r.URL.Query()
	want := strings.ToLower(strings.TrimSpace(q.Get("q")))
	machines, err := o.Archive.Machines()
	if err != nil {
		writeErr(w, err)
		return
	}
	cmds := map[string]fleet.Command{}
	for _, c := range s.be.Commands() {
		cmds[c.Session] = c
	}
	online := map[string]bool{}
	for _, m := range s.be.Machines() {
		online[m.ID] = m.State == fleet.StateOnline
	}
	agg := map[string]*evSession{}
	for _, machine := range machines {
		if f := q.Get("machine"); f != "" && f != machine {
			continue
		}
		segs, err := o.Archive.Segments(machine)
		if err != nil {
			s.log.Warn("evidence: list segments", "component", "panel", "machine", machine, "err", err)
			continue
		}
		for _, seg := range segs {
			ids := seg.Sessions
			if len(ids) == 0 {
				ids = []string{seg.Session}
			}
			counts, known := segmentSessionPackets(o.Archive, machine, seg, ids)
			shared := len(ids) > 1
			for _, id := range ids {
				key := machine + "/" + id
				e := agg[key]
				if e == nil {
					e = &evSession{Session: id, Machine: machine, Started: seg.StartTime, Ended: seg.EndTime,
						Online: online[machine], PacketsKnown: true, DroppedKnown: true}
					if c, ok := cmds[id]; ok {
						e.Kind, e.Command, e.User = c.Mode, c.Command, c.User
					}
					agg[key] = e
				}
				if seg.StartTime.Before(e.Started) {
					e.Started = seg.StartTime
				}
				if seg.EndTime.After(e.Ended) {
					e.Ended = seg.EndTime
				}
				e.Segments++
				if known {
					e.Packets += counts[id]
					e.Dropped += seg.Dropped
				} else {
					// Do not coerce a missing per-session summary to zero; mark
					// the total unavailable and leave Packets as the known floor.
					e.PacketsKnown = false
					e.DroppedKnown = false
				}
				if shared {
					e.Shared = true
				}
			}
		}
	}
	out := make([]evSession, 0, len(agg))
	for _, e := range agg {
		if k := q.Get("kind"); k != "" && e.Kind != k {
			continue
		}
		if want != "" && !strings.Contains(strings.ToLower(e.Session+" "+e.Machine+" "+e.Command), want) {
			continue
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].Session < out[j].Session
	})
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// evRecords no longer previews packet records: reading packet bytes is reserved
// for an explicit operator export (T-0106, binary-evidence-storage contract), so
// ordinary Evidence-page navigation never decodes evidence. It verifies the
// session exists (from the segment index, no decode) and returns an explicit
// export-required notice naming the export the operator can run.
func (s *server) evRecords(w http.ResponseWriter, r *http.Request, _ observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	machine, session := r.PathValue("machine"), r.PathValue("session")
	segs, err := o.Archive.Segments(machine)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errBody("unknown machine in the archive"))
		return
	}
	// A segment is filed only after its SHA-256 matched, so every archived
	// segment of the session is already verified. Count membership from the
	// index, including segments whose membership is not yet attributed.
	count, membershipKnown := 0, true
	for _, sg := range segs {
		ids := sg.Sessions
		if len(ids) == 0 {
			ids = []string{sg.Session}
		}
		matched := false
		for _, id := range ids {
			if id == session {
				matched = true
				break
			}
		}
		if matched {
			count++
			if !sg.MembershipKnown {
				membershipKnown = false
			}
		}
	}
	if count == 0 {
		writeJSON(w, http.StatusNotFound, errBody("no such session in the archive"))
		return
	}
	export := "/api/evidence/export?format=pcapng&machine=" + url.QueryEscape(machine) + "&session=" + url.QueryEscape(session)
	writeJSON(w, http.StatusOK, map[string]any{
		"machine": machine, "session": session, "segments": count,
		"export_required":  true,
		"membership_known": membershipKnown,
		"formats":          []string{"pcapng", "csv", "json"},
		"export":           export,
		"detail":           "Packet records stay binary at rest. Export this session to pcapng, CSV or JSON to read packet detail.",
	})
}

type evSyncRow struct {
	Machine  string           `json:"machine"`
	State    string           `json:"state"` // the machine's connection state
	Archived int              `json:"archived_segments"`
	Bytes    int64            `json:"archived_bytes"`
	Sync     fleet.SyncStatus `json:"sync"`
}

func (s *server) evSync(w http.ResponseWriter, _ *http.Request, ob observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	statuses := ob.SyncStatuses()
	rows := []evSyncRow{}
	for _, m := range s.be.Machines() {
		if m.Role != registry.RoleWorker || m.Removed {
			continue
		}
		row := evSyncRow{Machine: m.ID, State: m.State, Sync: fleet.SyncStatus{Machine: m.ID, State: "idle"}}
		if st, ok := statuses[m.ID]; ok {
			row.Sync = st
		}
		if segs, err := o.Archive.Segments(m.ID); err == nil {
			row.Archived = len(segs)
			for _, sg := range segs {
				row.Bytes += sg.Bytes
			}
		}
		rows = append(rows, row)
	}
	st, use := o.Archive.Guard()
	writeJSON(w, http.StatusOK, map[string]any{
		"workers": rows,
		"disk":    map[string]any{"state": st.String(), "used_percent": use, "warn_at": evidence.DefaultWarnPercent, "pause_at": evidence.DefaultPausePercent},
	})
}

type pullBody struct {
	Machine string `json:"machine"`
}

type pullResult struct {
	Machine string `json:"machine"`
	Started bool   `json:"started"`
	Error   string `json:"error,omitempty"`
}

func (s *server) evPull(w http.ResponseWriter, r *http.Request, ob observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	var b pullBody
	if !decode(w, r, &b) {
		return
	}
	targets := []string{b.Machine}
	if b.Machine == "" {
		targets = nil
		for _, m := range s.be.Machines() {
			if m.Role == registry.RoleWorker && !m.Removed && m.State == fleet.StateOnline {
				targets = append(targets, m.ID)
			}
		}
	}
	s.log.Info("evidence pull", "component", "panel", "operator", operatorFrom(r), "machines", targets)
	results := make([]pullResult, 0, len(targets))
	started := 0
	var firstErr error
	for _, id := range targets {
		if err := ob.PullEvidence(id); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			results = append(results, pullResult{Machine: id, Error: err.Error()})
			continue
		}
		started++
		results = append(results, pullResult{Machine: id, Started: true})
	}
	status := http.StatusAccepted
	if started == 0 && firstErr != nil {
		status = statusFor(firstErr)
	}
	writeJSON(w, status, map[string]any{"results": results})
}

func (s *server) evManifest(w http.ResponseWriter, r *http.Request, _ observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	machine := r.PathValue("machine")
	segs, err := o.Archive.Segments(machine)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errBody("unknown machine in the archive"))
		return
	}
	type seg struct {
		File    string    `json:"file"`
		Session string    `json:"session"`
		Start   time.Time `json:"start"`
		End     time.Time `json:"end"`
		Bytes   int64     `json:"bytes"`
		Records int       `json:"records"`
		// RecordsKnown is false for a byte-preserved legacy object with no
		// metadata; the UI shows an unknown record count rather than zero.
		RecordsKnown bool   `json:"records_known"`
		Dropped      uint64 `json:"dropped"`
		SHA256       string `json:"sha256"`
	}
	out := make([]seg, 0, len(segs))
	for _, sg := range segs {
		recordsKnown := sg.Format != "legacy"
		out = append(out, seg{File: sg.File, Session: sg.Session, Start: sg.StartTime, End: sg.EndTime,
			Bytes: sg.Bytes, Records: sg.Records, RecordsKnown: recordsKnown, Dropped: sg.Dropped, SHA256: sg.SHA256})
	}
	writeJSON(w, http.StatusOK, map[string]any{"machine": machine, "segments": out})
}

// evExport streams an export as a download. The format and selector come from
// the query; from and to are RFC 3339 (the page converts its local pickers).
func (s *server) evExport(w http.ResponseWriter, r *http.Request, _ observer, o *fleet.Observe) {
	if o.Archive == nil {
		notConfigured(w, "the evidence archive")
		return
	}
	q := r.URL.Query()
	sel := evidence.Selector{Machine: q.Get("machine"), Session: q.Get("session")}
	for name, dst := range map[string]*time.Time{"from": &sel.From, "to": &sel.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, errBody(name+" must be an RFC 3339 time"))
				return
			}
			*dst = t
		}
	}
	format := q.Get("format")
	var (
		ctype, ext string
		export     func(io.Writer, *evidence.Archive, evidence.Selector) (int, error)
	)
	switch format {
	case "pcapng":
		ctype, ext, export = "application/vnd.tcpdump.pcap", "pcapng", evidence.ExportPCAPNG
	case "csv":
		ctype, ext, export = "text/csv; charset=utf-8", "csv", evidence.ExportCSV
	case "json":
		ctype, ext, export = "application/json", "json", evidence.ExportJSON
	default:
		writeJSON(w, http.StatusBadRequest, errBody(`format must be "pcapng", "csv" or "json"`))
		return
	}
	name := "evidence"
	for _, part := range []string{sel.Machine, sel.Session} {
		if part != "" {
			name += "-" + safeFilePart(part)
		}
	}
	s.log.Info("evidence export", "component", "panel", "operator", operatorFrom(r), "format", format,
		"machine", sel.Machine, "session", sel.Session)
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, name, ext))
	n, err := export(w, o.Archive, sel)
	if err != nil {
		// The status line is already sent; the truncated body is the signal.
		s.log.Warn("evidence export failed", "component", "panel", "format", format, "records", n, "err", err)
	}
}

func safeFilePart(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}
