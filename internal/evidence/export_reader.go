package evidence

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat/legacy"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

// OnPacketRecordDecode is test instrumentation (T-0106). When non-nil it is
// called once for every packet record that is deserialized from a stored
// segment — the single operation that only an explicit operator export is
// allowed to perform. Reading container headers/footers/index pages, running a
// metadata Query or UnionFlows, and hashing opaque file bytes do NOT call it:
// opening a packet-record decoder is what does. Metadata, report, polling and
// preview tests install a hook that fails, proving those paths never decode
// packet records. Production leaves it nil.
var OnPacketRecordDecode func(machine, file string)

func notePacketDecode(machine, file string) {
	if h := OnPacketRecordDecode; h != nil {
		h(machine, file)
	}
}

// readSegmentRecords streams one archived segment's packet records to fn,
// dispatching on the validated storage magic (never the file name): a finalized
// .fev container is decoded through the format's bounded packet reader, and a
// legacy object is read as newline-delimited JSON. Both paths honour the
// selector's session and time filters and are the only places that open a
// packet-record decoder. Corrupt or unsupported input fails explicitly.
func (a *Archive) readSegmentRecords(machine string, seg ArchivedSegment, sel Selector, scratchDir string, fn func(string, capture.Record) error) error {
	file, err := a.OpenSegment(machine, seg)
	if err != nil {
		return fmt.Errorf("evidence: open %s/%s: %w", machine, seg.File, err)
	}
	defer file.Close()
	head := make([]byte, f.MagicSize)
	n, err := io.ReadFull(file, head)
	switch {
	case errors.Is(err, io.EOF):
		head = head[:0] // empty object: no records, no decode
	case errors.Is(err, io.ErrUnexpectedEOF):
		head = head[:n]
	case err != nil:
		return fmt.Errorf("evidence: read %s/%s: %w", machine, seg.File, err)
	}
	reader := io.MultiReader(bytes.NewReader(head), file)
	if f.IsContainer(head) {
		return a.exportContainer(machine, seg, reader, sel, scratchDir, fn)
	}
	if c := seg.Compression; c != "" && c != capture.CompressionNone {
		return fmt.Errorf("evidence: segment %s/%s uses unsupported compression %q", machine, seg.File, c)
	}
	return readNDJSON(machine, seg.File, reader, sel, fn)
}

// exportContainer decodes a finalized .fev container. Next decompresses and
// deserializes packet records in capture order; Finish then verifies the
// finalized container, packet directory, index and footer — a successful Finish
// is the only complete-read verdict. Scratch holds only the bounded container
// index during that verification and is removed by the caller; no decoded
// packet JSON is ever staged.
func (a *Archive) exportContainer(machine string, seg ArchivedSegment, r io.Reader, sel Selector, scratchDir string, fn func(string, capture.Record) error) error {
	ctx := context.Background()
	pr, err := f.NewPacketReader(ctx, r, f.Limits{}, st.Scratch(scratchDir))
	if err != nil {
		return fmt.Errorf("evidence: open container %s/%s: %w", machine, seg.File, err)
	}
	defer pr.Close()
	for {
		rec, err := pr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("evidence: decode %s/%s: %w", machine, seg.File, err)
		}
		notePacketDecode(machine, seg.File)
		cr, err := binaryToCapture(rec)
		if err != nil {
			return fmt.Errorf("evidence: convert %s/%s: %w", machine, seg.File, err)
		}
		if sel.Session != "" && cr.SessionID != sel.Session {
			continue
		}
		if !sel.matchTime(cr.Timestamp) {
			continue
		}
		if err := fn(machine, cr); err != nil {
			return err
		}
	}
	if _, err := pr.Finish(); err != nil {
		return fmt.Errorf("evidence: verify container %s/%s: %w", machine, seg.File, err)
	}
	return nil
}

// readNDJSON streams a legacy newline-delimited JSON segment. Each decoded line
// is one packet record (counted by the spy) and is filtered by the selector.
func readNDJSON(machine, file string, r io.Reader, sel Selector, fn func(string, capture.Record) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec capture.Record
			if jerr := json.Unmarshal(line, &rec); jerr != nil {
				return fmt.Errorf("evidence: bad record in %s/%s: %w", machine, file, jerr)
			}
			notePacketDecode(machine, file)
			if (sel.Session == "" || rec.SessionID == sel.Session) && sel.matchTime(rec.Timestamp) {
				if ferr := fn(machine, rec); ferr != nil {
					return ferr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("evidence: read %s/%s: %w", machine, file, err)
		}
	}
}

// binaryToCapture converts a decoded container record into the capture.Record
// the CSV/JSON/PCAPNG writers already use. The legacy DTO bridge preserves every
// identifier, unknown record-level field, trim status and payload prefix; it
// rejects (rather than silently drops) binary-only extensions the flat export
// cannot represent, so an unrepresentable record fails the export explicitly.
func binaryToCapture(r f.Record) (capture.Record, error) {
	dto, err := legacy.ToLegacyDTO(r)
	if err != nil {
		return capture.Record{}, err
	}
	b, err := json.Marshal(dto)
	if err != nil {
		return capture.Record{}, err
	}
	var rec capture.Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return capture.Record{}, err
	}
	return rec, nil
}

// exportScratch makes a private temp directory for container index verification
// and a cleanup that removes it, so a completed or cancelled export leaves no
// decoded cache, temp archive or mirror behind.
func exportScratch() (string, func(), error) {
	dir, err := os.MkdirTemp("", "fleet-export-")
	if err != nil {
		return "", nil, fmt.Errorf("evidence: export scratch: %w", err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// SessionSegmentStat is one session's summary inside one finalized container,
// read from the metadata/index region only (never by decoding packet records).
type SessionSegmentStat struct {
	Records        int
	FullBytes      int64
	FullBytesKnown bool
	Start, End     time.Time
}

// SessionSegmentStats returns, per finalized session, the record/full-byte
// counts and time bounds recorded in a finalized .fev container's metadata —
// read from the bounded metadata/index region only, never by opening a
// packet-record decoder. It is defined for binary segments (Format == "fev");
// callers use the manifest's whole-segment counts for single-session or legacy
// objects and treat a legacy multi-session split as unavailable.
func (a *Archive) SessionSegmentStats(machine string, seg ArchivedSegment) (map[string]SessionSegmentStat, error) {
	h, err := a.OpenSegment(machine, seg)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	dir, cleanup, err := exportScratch()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	ctx := context.Background()
	m, err := f.OpenMetadata(ctx, h, seg.Bytes, f.Limits{}, st.Scratch(dir))
	if err != nil {
		return nil, err
	}
	it, err := m.Iterate(ctx, 2)
	if err != nil {
		return nil, err
	}
	out := map[string]SessionSegmentStat{}
	for {
		row, err := it.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		id, _ := f.Get[string](row, 1)
		state, _ := f.Get[uint64](row, 2)
		if state.Value != 3 || !id.Present || id.Null || id.Value == "" {
			continue // state 1/2 (absent/null id) is the unattributed bucket
		}
		records, _ := f.Get[uint64](row, 3)
		full, _ := f.Get[uint64](row, 5)
		s := SessionSegmentStat{Records: int(records.Value), FullBytesKnown: full.Present && !full.Null}
		if s.FullBytesKnown {
			s.FullBytes = int64(full.Value)
		}
		if minT, _ := f.Get[f.Timestamp](row, 8); minT.Present && !minT.Null {
			if t, e := minT.Value.Time(); e == nil {
				s.Start = t.UTC()
			}
		}
		if maxT, _ := f.Get[f.Timestamp](row, 9); maxT.Present && !maxT.Null {
			if t, e := maxT.Value.Time(); e == nil {
				s.End = t.UTC()
			}
		}
		out[id.Value] = s
	}
	return out, nil
}
