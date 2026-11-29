package fleet_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func TestManagerUpdateDispatchResultAndChunks(t *testing.T) {
	binDir := t.TempDir()
	linuxPayload := []byte("fleet-agent-linux-amd64-v2.0.0-binary-content")
	darwinPayload := []byte("fleet-agent-darwin-arm64-v2.0.0-binary-content")
	if err := os.WriteFile(filepath.Join(binDir, "fleet-agent-linux-amd64"), linuxPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "fleet-agent-darwin-arm64"), darwinPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	linuxHashBytes := sha256.Sum256(linuxPayload)
	linuxHash := hex.EncodeToString(linuxHashBytes[:])

	reg := registry.New()
	for _, mc := range []registry.Machine{
		{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.1"}, Provisioned: true, AgentVersion: "1.0.0"},
		{ID: "w2", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.2"}, Provisioned: true, AgentVersion: "2.0.0"},
		{ID: "mon1", Role: registry.RoleMonitor, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.3"}, Provisioned: true, AgentVersion: "1.0.0", Specs: &registry.Specs{OS: "darwin", Arch: "arm64"}},
		{ID: "off1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.4"}, Provisioned: true, AgentVersion: "1.0.0"},
	} {
		if err := reg.Add(mc); err != nil {
			t.Fatal(err)
		}
	}

	gate, err := exec.NewGate([]byte("sec"), nil)
	if err != nil {
		t.Fatal(err)
	}

	var links = map[string]*recLink{}
	factory := func(mc registry.Machine, h channel.Handler) (fleet.Link, error) {
		fl := &recLink{h: h}
		links[mc.ID] = fl
		if mc.ID == "off1" {
			return offlineLink{fl}, nil
		}
		return fl, nil
	}

	m, err := fleet.New(fleet.Config{
		Registry:       reg,
		Gate:           gate,
		NewLink:        factory,
		PollInterval:   10 * time.Millisecond,
		AgentBinaryDir: binDir,
		ServerVersion:  "2.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	t.Cleanup(func() { cancel(); m.Close() })

	eventually(t, "online agents", func() bool {
		a, _ := m.Machine("w1")
		b, _ := m.Machine("w2")
		c, _ := m.Machine("mon1")
		return a.State == fleet.StateOnline && b.State == fleet.StateOnline && c.State == fleet.StateOnline
	})

	// Report linux/amd64 platform from w1 via TypeAgentVersion.
	links["w1"].h(ctx, envOf(t, channel.TypeAgentVersion, channel.AgentVersionPayload{
		Version: "1.0.0",
		OS:      "linux",
		Arch:    "amd64",
	}))
	eventually(t, "w1 version recorded", func() bool {
		info, _ := m.Machine("w1")
		return info.AgentVersion == "1.0.0"
	})

	// UpdateAgent on already-current w2 is a no-op.
	noopOut, err := m.UpdateAgent(ctx, "w2")
	if err != nil || noopOut.Status != "noop" {
		t.Fatalf("UpdateAgent(w2) = (%+v, %v), want noop", noopOut, err)
	}
	if sent := links["w2"].sentOfType(channel.TypeAgentUpdate); len(sent) != 0 {
		t.Fatalf("w2 received %d TypeAgentUpdate, want 0", len(sent))
	}

	// UpdateAgent on offline / unknown errors.
	if _, err := m.UpdateAgent(ctx, "off1"); !errors.Is(err, fleet.ErrOffline) {
		t.Errorf("UpdateAgent(off1) = %v, want ErrOffline", err)
	}
	if _, err := m.UpdateAgent(ctx, "missing"); !errors.Is(err, fleet.ErrUnknown) {
		t.Errorf("UpdateAgent(missing) = %v, want ErrUnknown", err)
	}

	// UpdateOnlineWorkers updates only outdated online workers (w1, not w2, not mon1, not off1).
	outcomes := m.UpdateOnlineWorkers(ctx)
	if len(outcomes) != 1 || outcomes[0].Machine != "w1" || outcomes[0].Status != "dispatched" {
		t.Fatalf("UpdateOnlineWorkers = %+v, want [w1 dispatched]", outcomes)
	}
	sent := links["w1"].sentOfType(channel.TypeAgentUpdate)
	if len(sent) != 1 {
		t.Fatalf("w1 received %d TypeAgentUpdate, want 1", len(sent))
	}
	var updPayload channel.AgentUpdatePayload
	if err := json.Unmarshal(sent[0].Payload, &updPayload); err != nil {
		t.Fatal(err)
	}
	if updPayload.TargetVersion != "2.0.0" || updPayload.SHA256 != linuxHash || updPayload.OS != "linux" || updPayload.Arch != "amd64" || updPayload.Method != "channel" {
		t.Fatalf("w1 update payload = %+v, want linux/amd64 sha=%s method=channel", updPayload, linuxHash)
	}

	// Chunk request over channel returns the linux/amd64 binary bytes + sha256.
	links["w1"].h(ctx, channel.Envelope{
		Type:    channel.TypeAgentUpdateChunkReq,
		ID:      sent[0].ID,
		Payload: mustJSON(t, channel.AgentUpdateChunkReqPayload{OS: "linux", Arch: "amd64", Offset: 0, Length: 1024}),
	})
	chunks := links["w1"].sentOfType(channel.TypeAgentUpdateChunk)
	if len(chunks) != 1 {
		t.Fatalf("w1 received %d TypeAgentUpdateChunk, want 1", len(chunks))
	}
	var chunk channel.AgentUpdateChunkPayload
	if err := json.Unmarshal(chunks[0].Payload, &chunk); err != nil {
		t.Fatal(err)
	}
	if string(chunk.Data) != string(linuxPayload) || !chunk.EOF || chunk.SHA256 != linuxHash {
		t.Fatalf("chunk = %+v (data=%q), want %q eof=true", chunk, chunk.Data, linuxPayload)
	}

	// AgentUpdateResult progress updates MachineInfo.Update and publishes EventMachine.
	sub := m.Bus().Subscribe(func(ev fleet.Event) bool {
		return ev.Kind == fleet.EventMachine && ev.Machine == "w1"
	})
	defer sub.Close()

	for _, st := range []string{channel.AgentUpdateDownloading, channel.AgentUpdateApplying, channel.AgentUpdateOK} {
		res := channel.AgentUpdateResultPayload{
			TargetVersion:  "2.0.0",
			CurrentVersion: "1.0.0",
			Status:         st,
			At:             time.Now().UTC(),
		}
		if st == channel.AgentUpdateOK {
			res.CurrentVersion = "2.0.0"
		}
		links["w1"].h(ctx, channel.Envelope{
			Type:    channel.TypeAgentUpdateResult,
			ID:      sent[0].ID,
			Payload: mustJSON(t, res),
		})
	}
	eventually(t, "w1 update ok in MachineInfo", func() bool {
		info, _ := m.Machine("w1")
		return info.Update != nil && info.Update.Status == channel.AgentUpdateOK && info.AgentVersion == "2.0.0"
	})

	// UpdateOutdated(ctx, false) picks up mon1 (darwin/arm64) now that w1 and w2 are 2.0.0.
	outAll := m.UpdateOutdated(ctx, false)
	if len(outAll) != 1 || outAll[0].Machine != "mon1" || outAll[0].Status != "dispatched" {
		t.Fatalf("UpdateOutdated = %+v, want [mon1 dispatched]", outAll)
	}
	monSent := links["mon1"].sentOfType(channel.TypeAgentUpdate)
	if len(monSent) != 1 {
		t.Fatalf("mon1 received %d TypeAgentUpdate, want 1", len(monSent))
	}
	var monUpd channel.AgentUpdatePayload
	_ = json.Unmarshal(monSent[0].Payload, &monUpd)
	if monUpd.OS != "darwin" || monUpd.Arch != "arm64" {
		t.Errorf("mon1 update platform = %s/%s, want darwin/arm64", monUpd.OS, monUpd.Arch)
	}

	// Missing platform binary yields ErrAgentBinaryUnavailable.
	if err := reg.Update("mon1", func(mc *registry.Machine) {
		mc.Specs = &registry.Specs{OS: "darwin", Arch: "amd64"}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateAgent(ctx, "mon1"); !errors.Is(err, config.ErrAgentBinaryUnavailable) {
		t.Errorf("missing platform err = %v, want ErrAgentBinaryUnavailable", err)
	}
	_ = strings.TrimSpace
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type offlineLink struct{ *recLink }

func (offlineLink) Online() bool { return false }

// newStallManager builds a manager with a short update stall timeout and one
// online outdated worker "w1" that has reported linux/amd64.
func newStallManager(t *testing.T, stall time.Duration) (*fleet.Manager, context.Context, map[string]*recLink) {
	t.Helper()
	m, ctx, links, _ := newStallManagerReg(t, stall)
	return m, ctx, links
}

// newStallManagerReg is newStallManager that also returns the registry.
func newStallManagerReg(t *testing.T, stall time.Duration) (*fleet.Manager, context.Context, map[string]*recLink, *registry.Registry) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "fleet-agent-linux-amd64"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := registry.New()
	if err := reg.Add(registry.Machine{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.1"}, Provisioned: true, AgentVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	gate, err := exec.NewGate([]byte("sec"), nil)
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]*recLink{}
	m, err := fleet.New(fleet.Config{
		Registry: reg,
		Gate:     gate,
		NewLink: func(mc registry.Machine, h channel.Handler) (fleet.Link, error) {
			fl := &recLink{h: h}
			links[mc.ID] = fl
			return fl, nil
		},
		PollInterval:            10 * time.Millisecond,
		AgentBinaryDir:          binDir,
		ServerVersion:           "2.0.0",
		AgentUpdateStallTimeout: stall,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	t.Cleanup(func() { cancel(); m.Close() })
	eventually(t, "w1 online", func() bool {
		a, _ := m.Machine("w1")
		return a.State == fleet.StateOnline
	})
	links["w1"].h(ctx, envOf(t, channel.TypeAgentVersion, channel.AgentVersionPayload{Version: "1.0.0", OS: "linux", Arch: "amd64"}))
	eventually(t, "w1 version recorded", func() bool {
		info, _ := m.Machine("w1")
		return info.AgentVersion == "1.0.0"
	})
	return m, ctx, links, reg
}

func sendUpdateResult(t *testing.T, ctx context.Context, l *recLink, reqID, status string) {
	t.Helper()
	l.h(ctx, channel.Envelope{
		Type: channel.TypeAgentUpdateResult,
		ID:   reqID,
		Payload: mustJSON(t, channel.AgentUpdateResultPayload{
			TargetVersion: "2.0.0", CurrentVersion: "2.0.0", Status: status, At: time.Now().UTC(),
		}),
	})
}

func TestUpdateStallSweptToFailed(t *testing.T) {
	m, ctx, _ := newStallManager(t, 150*time.Millisecond)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil || out.Status != "dispatched" {
		t.Fatalf("UpdateAgent = (%+v, %v), want dispatched", out, err)
	}
	// No agent report ever arrives: poll() must flip it to failed (timed out).
	eventually(t, "stalled update swept to failed", func() bool {
		info, _ := m.Machine("w1")
		return info.Update != nil && info.Update.Status == "failed" &&
			strings.Contains(info.Update.Error, "timed out") &&
			info.Update.RequestID == out.RequestID && info.Update.TargetVersion == "2.0.0"
	})
}

func TestUpdateProgressKeepsItFromTimingOut(t *testing.T) {
	const stall = 300 * time.Millisecond
	m, ctx, links := newStallManager(t, stall)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	// Keep reporting progress for well over the stall timeout in total, with
	// each gap well under it: must never be swept.
	start := time.Now()
	statuses := []string{channel.AgentUpdateDownloading, channel.AgentUpdateApplying}
	for i := 0; time.Since(start) < 2*stall+100*time.Millisecond; i++ {
		sendUpdateResult(t, ctx, links["w1"], out.RequestID, statuses[i%2])
		time.Sleep(80 * time.Millisecond)
		info, _ := m.Machine("w1")
		if info.Update == nil || info.Update.Status == "failed" {
			t.Fatalf("progressing update was swept: %+v", info.Update)
		}
	}
	sendUpdateResult(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateOK)
	eventually(t, "update ok", func() bool {
		info, _ := m.Machine("w1")
		return info.Update != nil && info.Update.Status == channel.AgentUpdateOK
	})
}

func TestUpdateTerminalStatesNotSwept(t *testing.T) {
	const stall = 100 * time.Millisecond
	for _, term := range []string{channel.AgentUpdateOK, channel.AgentUpdateFailed} {
		t.Run(term, func(t *testing.T) {
			m, ctx, links := newStallManager(t, stall)
			out, err := m.UpdateAgent(ctx, "w1")
			if err != nil {
				t.Fatal(err)
			}
			sendUpdateResult(t, ctx, links["w1"], out.RequestID, term)
			// Wait several stall windows; a terminal state must stay as reported
			// (a failed report carries no error, so a sweep would add one).
			time.Sleep(4 * stall)
			info, _ := m.Machine("w1")
			if info.Update == nil || info.Update.Status != term || info.Update.Error != "" {
				t.Fatalf("terminal %s state altered: %+v", term, info.Update)
			}
		})
	}
}
