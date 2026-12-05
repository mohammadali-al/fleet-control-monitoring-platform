package panel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func synthRecordWithPayload(t *testing.T, session string, ts time.Time, i int, payload []byte, trimThreshold int) capture.Record {
	t.Helper()
	ip := &layers.IPv4{Version: 4, IHL: 5, TTL: 64, Protocol: layers.IPProtocolTCP,
		SrcIP: net.IPv4(10, 0, 0, 5), DstIP: net.IPv4(192, 0, 2, byte(1+i))}
	tcp := &layers.TCP{SrcPort: layers.TCPPort(40000 + i), DstPort: 443, Seq: uint32(1000 + i), Ack: uint32(i), Window: 65535, PSH: true, ACK: true, DataOffset: 5}
	if err := tcp.SetNetworkLayerForChecksum(ip); err != nil {
		t.Fatal(err)
	}
	buf := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true},
		ip, tcp, gopacket.Payload(payload)); err != nil {
		t.Fatal(err)
	}
	rec, err := capture.BuildRecord(session, ts, buf.Bytes(), "10.0.0.5", trimThreshold)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func archiveRecords(t *testing.T, e *obsEnv, machine, segFile string, recs []capture.Record) {
	t.Helper()
	var data []byte
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, b...), '\n')
	}
	part := filepath.Join(t.TempDir(), segFile+".part")
	if err := os.WriteFile(part, data, 0o640); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	entry := capture.SegmentEntry{
		File: segFile, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)),
		Records: len(recs), StartTime: recs[0].Timestamp, EndTime: recs[len(recs)-1].Timestamp,
		SchemaVersion: capture.SchemaVersion, Compression: capture.CompressionNone,
	}
	if _, err := e.obs.Archive.Commit(machine, entry, part); err != nil {
		t.Fatalf("Archive.Commit: %v", err)
	}
	e.obs.Archive = declareLegacyFixture(t, e.obs.Archive, machine, segFile, recs)
}

// T-0106: /records must not decode packet records. Ordinary Evidence-page use
// gets an explicit export-required notice; packet detail comes only from an
// explicit export.
func TestEvidenceRecordsRequireExport(t *testing.T) {
	e := newObsEnv(t, nil)
	t0 := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)

	recs := []capture.Record{
		synthRecordWithPayload(t, "s-head", t0, 0, []byte("GET /health HTTP/1.1\r\n\r\n"), 64),
		synthRecordWithPayload(t, "s-head", t0.Add(time.Millisecond), 1, bytes.Repeat([]byte("A"), 128), 64),
	}
	archiveRecords(t, e, "w1", "seg-0001.ndjson", recs)

	code, _, raw := e.raw("/api/evidence/sessions/w1/s-head/records")
	if code != 200 {
		t.Fatalf("records status = %d: %s", code, raw)
	}
	var body struct {
		ExportRequired bool     `json:"export_required"`
		Segments       int      `json:"segments"`
		Formats        []string `json:"formats"`
		Export         string   `json:"export"`
		Records        []any    `json:"records"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode records: %v (%s)", err, raw)
	}
	if !body.ExportRequired || body.Segments != 1 || len(body.Formats) != 3 || body.Export == "" {
		t.Fatalf("export-required notice = %+v", body)
	}
	if len(body.Records) != 0 {
		t.Errorf("records must not be returned (no decode): %v", body.Records)
	}
	if code, _ := e.req("GET", "/api/evidence/sessions/w1/s-nope/records", nil, nil); code != 404 {
		t.Errorf("unknown session = %d, want 404", code)
	}
}

// A shared BINARY segment yields exact per-session counts from container
// metadata with no packet decode.
func TestEvidenceSharedBinarySegmentExactSessionCounts(t *testing.T) {
	e := newObsEnv(t, nil)
	prev := evidence.OnPacketRecordDecode
	evidence.OnPacketRecordDecode = func(m, f string) { t.Errorf("packet decoded listing sessions: %s/%s", m, f) }
	defer func() { evidence.OnPacketRecordDecode = prev }()

	t0 := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	archiveBinarySegment(t, e.obs.Archive, "w1", "shared", []fx.PacketSpec{
		{Session: "s-alpha", Time: t0, Payload: []byte("a0")},
		{Session: "s-beta", Time: t0.Add(time.Second), Payload: []byte("b0")},
		{Session: "s-alpha", Time: t0.Add(2 * time.Second), Payload: []byte("a1")},
		{Session: "s-beta", Time: t0.Add(3 * time.Second), Payload: []byte("b1")},
		{Session: "s-alpha", Time: t0.Add(4 * time.Second), Payload: []byte("a2")},
	})

	var resp struct {
		Sessions []evSession `json:"sessions"`
	}
	if code, _ := e.req("GET", "/api/evidence/sessions", nil, &resp); code != 200 {
		t.Fatalf("sessions status = %d", code)
	}
	byID := map[string]evSession{}
	for _, s := range resp.Sessions {
		byID[s.Session] = s
	}
	alpha := byID["s-alpha"]
	if !alpha.Shared || !alpha.PacketsKnown || alpha.Packets != 3 {
		t.Errorf("s-alpha = %+v, want shared=true packets=3 known", alpha)
	}
	beta := byID["s-beta"]
	if !beta.Shared || !beta.PacketsKnown || beta.Packets != 2 {
		t.Errorf("s-beta = %+v, want shared=true packets=2 known", beta)
	}
}

// TestEvidenceEndpointsNeverDecode proves the metadata Evidence APIs
// (sessions, manifest, sync, the retired records preview) never open a
// packet-record decoder, over a binary archive.
func TestEvidenceEndpointsNeverDecode(t *testing.T) {
	e := newObsEnv(t, nil)
	prev := evidence.OnPacketRecordDecode
	evidence.OnPacketRecordDecode = func(m, f string) { t.Errorf("packet decoded on a metadata API: %s/%s", m, f) }
	defer func() { evidence.OnPacketRecordDecode = prev }()

	t0 := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	archiveBinarySegment(t, e.obs.Archive, "w1", "shared", []fx.PacketSpec{
		{Session: "s-a", Time: t0, Payload: []byte("a0")},
		{Session: "s-b", Time: t0.Add(time.Second), Payload: []byte("b0")},
		{Session: "s-a", Time: t0.Add(2 * time.Second), Payload: []byte("a1")},
	})
	for _, p := range []string{
		"/api/evidence/sessions",
		"/api/evidence/sessions?machine=w1&q=s-a",
		"/api/evidence/manifest/w1",
		"/api/evidence/sync",
		"/api/evidence/sessions/w1/s-a/records",
	} {
		if code, _, body := e.raw(p); code != 200 {
			t.Errorf("GET %s = %d (%s)", p, code, body)
		}
	}
}

// A shared LEGACY NDJSON segment cannot be split per session without decoding,
// so the exact per-session count is honestly unavailable (never guessed).
func TestEvidenceLegacySharedSegmentCountsUnknown(t *testing.T) {
	e := newObsEnv(t, nil)
	t0 := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	shared := []capture.Record{
		synthRecord(t, "s-alpha", t0, 0),
		synthRecord(t, "s-beta", t0.Add(time.Millisecond), 1),
		synthRecord(t, "s-alpha", t0.Add(2*time.Millisecond), 2),
	}
	archiveRecords(t, e, "w1", "seg-shared.ndjson", shared)

	var resp struct {
		Sessions []evSession `json:"sessions"`
	}
	if code, _ := e.req("GET", "/api/evidence/sessions", nil, &resp); code != 200 {
		t.Fatalf("sessions status = %d", code)
	}
	for _, s := range resp.Sessions {
		if !s.Shared {
			t.Errorf("%s should be shared", s.Session)
		}
		if s.PacketsKnown {
			t.Errorf("%s packets must be unavailable for a legacy shared segment, got known=%v packets=%d", s.Session, s.PacketsKnown, s.Packets)
		}
	}
}
