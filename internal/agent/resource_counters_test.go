package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/watchdog"
)

func TestResourceIntervalAndCumulativePayload(t *testing.T) {
	if resourceReportInterval != 2*time.Second {
		t.Fatalf("resource interval = %v, want 2s", resourceReportInterval)
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := newWorker(Config{MachineID: "w1", DataDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	w.resSampler = &stubResourceSampler{samples: []watchdog.Sample{
		{Time: at, Machine: watchdog.MachineMetrics{CPUBusyJiffiesTotal: 12345, EgressBytesTotal: 987654, MemoryPercent: 40, LoadPerCPU: 0.5}},
		{Time: at.Add(2 * time.Second), Machine: watchdog.MachineMetrics{CPUBusyJiffiesTotal: 12545, EgressBytesTotal: 1987654, CPUPercent: 25, MemoryPercent: 41, LoadPerCPU: 0.75, EgressMbps: 4}},
	}}
	sender := &resourceSenderStub{}
	w.sender.set(sender)
	w.sampleAndReportResource(context.Background())
	w.sampleAndReportResource(context.Background())
	got := sender.payloads()
	if len(got) != 2 {
		t.Fatalf("got %d payloads, want 2", len(got))
	}
	if got[0].CPUBusyJiffiesTotal != 12345 || got[0].EgressBytesTotal != 987654 ||
		got[1].CPUBusyJiffiesTotal != 12545 || got[1].EgressBytesTotal != 1987654 {
		t.Fatalf("counters did not survive sample -> envelope -> decode: %+v", got)
	}
	if got[1].CPUBusyJiffiesTotal <= got[0].CPUBusyJiffiesTotal || got[1].EgressBytesTotal <= got[0].EgressBytesTotal {
		t.Fatalf("counters did not increase: %+v", got)
	}
	if got[1].CPUPercent != 25 || got[1].MemPercent != 41 || got[1].LoadPerCPU != 0.75 || got[1].EgressMbps != 4 || !got[1].At.Equal(at.Add(2*time.Second)) {
		t.Fatalf("compatibility gauges/timestamp changed: %+v", got[1])
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(sender.envs[0].Payload, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cpu_busy_jiffies_total", "egress_bytes_total"} {
		if _, ok := wire[key]; !ok {
			t.Errorf("missing wire counter %q", key)
		}
	}
}
