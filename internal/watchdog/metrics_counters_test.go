package watchdog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSystemSamplerCumulativeCounters(t *testing.T) {
	proc := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(proc, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("meminfo", "MemTotal: 1000 kB\nMemAvailable: 500 kB\n")
	write("loadavg", "1.0 1.0 1.0 1/1 1\n")
	write("stat", "cpu 100 20 30 400 50 6 7 8 9 10\n")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s := &SystemSampler{ProcRoot: proc, DiskPath: proc, Now: func() time.Time { return now }}
	first, err := s.Sample(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Machine.CPUBusyJiffiesTotal != 171 || first.Machine.CPUPercent != 0 {
		t.Fatalf("first CPU reading = %+v, want 171 busy jiffies and 0%%", first.Machine)
	}
	if first.Machine.EgressBytesTotal != s.prevTx {
		t.Fatal("first egress counter is not the cumulative TX source")
	}
	write("stat", "cpu 150 20 30 450 50 6 7 8 9 10\n")
	now = now.Add(2 * time.Second)
	second, err := s.Sample(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Machine.CPUBusyJiffiesTotal != 221 || second.Machine.CPUPercent != 50 {
		t.Fatalf("second CPU reading = %+v, want 221 busy jiffies and 50%%", second.Machine)
	}
	if second.Machine.EgressBytesTotal != s.prevTx {
		t.Fatal("second egress counter is not the cumulative TX source")
	}
}
