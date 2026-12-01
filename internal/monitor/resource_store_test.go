package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type resourceRoundTripper func(*http.Request) (*http.Response, error)

func (f resourceRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWriteResourceSeries(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 123000000, time.UTC)
	want := map[string]float64{
		"fleet_worker_cpu_busy_jiffies_total": 12345,
		"fleet_worker_egress_bytes_total":     987654,
		"fleet_worker_mem_percent":            40,
		"fleet_worker_load_per_cpu":           0.75,
		"fleet_worker_cpu_percent":            25,
	}
	calls := 0
	client := &http.Client{Transport: resourceRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != "http://vm.invalid/api/v1/import" || r.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatalf("unexpected import request: %+v", r)
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("resource import has no bounded deadline")
		}
		defer r.Body.Close()
		dec := json.NewDecoder(r.Body)
		got := map[string]float64{}
		for {
			var line vmImportLine
			if err := dec.Decode(&line); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			name := line.Metric["__name__"]
			if !reflect.DeepEqual(line.Metric, map[string]string{"__name__": name, "agent": "w1"}) {
				t.Errorf("unexpected labels (only agent allowed): %v", line.Metric)
			}
			if len(line.Values) != 1 || !reflect.DeepEqual(line.Timestamps, []int64{at.UnixMilli()}) {
				t.Fatalf("unexpected sample point: %+v", line)
			}
			if _, exists := got[name]; exists {
				t.Errorf("duplicate resource series %q", name)
			}
			got[name] = line.Values[0]
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("resource series = %v, want %v", got, want)
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	store, err := NewVMStore(VMStoreConfig{Addr: "http://vm.invalid", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	var sink ResourceSink = store
	metrics := ResourceMetrics{CPUBusyJiffiesTotal: 12345, EgressBytesTotal: 987654, MemPercent: 40, LoadPerCPU: 0.75, CPUPercent: 25}
	if err := sink.WriteResource(context.Background(), "w1", at, metrics); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return at }
	if err := sink.WriteResource(context.Background(), "w1", time.Time{}, metrics); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("import calls = %d, want 2", calls)
	}
}

func TestWriteResourceImportFailure(t *testing.T) {
	store, err := NewVMStore(VMStoreConfig{Addr: "http://vm.invalid", HTTPClient: &http.Client{
		Transport: resourceRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteResource(context.Background(), "w1", time.Now(), ResourceMetrics{}); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("import error = %v, want HTTP 503", err)
	}
}
