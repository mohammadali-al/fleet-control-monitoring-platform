package fleet_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
)

type resourceWrite struct {
	agent   string
	at      time.Time
	metrics monitor.ResourceMetrics
}

type memoryResourceSink struct {
	writes []resourceWrite
	err    error
}

func (s *memoryResourceSink) WriteResource(_ context.Context, agent string, at time.Time, metrics monitor.ResourceMetrics) error {
	s.writes = append(s.writes, resourceWrite{agent: agent, at: at, metrics: metrics})
	return s.err
}

// historyResourceSink verifies binding a store supporting both write paths.
type historyResourceSink struct{ *memoryResourceSink }

func (*historyResourceSink) Write(context.Context, []monitor.Sample) error { return nil }
func (*historyResourceSink) QueryRange(context.Context, monitor.HistoryQuery) ([]monitor.HistorySeries, error) {
	return nil, nil
}

func TestResourceSinkDispatch(t *testing.T) {
	for _, mode := range []string{"configured", "store", "nil", "failure"} {
		t.Run(mode, func(t *testing.T) {
			m, links := newWatchdogMgr(t, fleet.WatchdogSource{}, false)
			sink := &memoryResourceSink{}
			if mode == "failure" {
				sink.err = errors.New("store unavailable")
			}
			o := &fleet.Observe{}
			if mode == "store" {
				o.Store = &historyResourceSink{sink}
			} else if mode != "nil" {
				o.Resources = sink
			}
			m.SetObserve(o)
			at := time.Date(2026, 12, 1, 0, 0, 0, 123000000, time.UTC)
			want := monitor.ResourceMetrics{CPUBusyJiffiesTotal: 12345, EgressBytesTotal: 987654, MemPercent: 40, LoadPerCPU: 0.75, CPUPercent: 25}
			links["w1"].h(context.Background(), envOf(t, channel.TypeResourceState, channel.ResourceStatePayload{
				CPUBusyJiffiesTotal: want.CPUBusyJiffiesTotal, EgressBytesTotal: want.EgressBytesTotal,
				CPUPercent: want.CPUPercent, MemPercent: want.MemPercent, LoadPerCPU: want.LoadPerCPU, EgressMbps: 4, At: at,
			}))
			info, _ := m.Machine("w1")
			if info.Resource == nil || info.Resource.CPUPercent != 25 || info.Resource.MemPercent != 40 || info.Resource.EgressMbps != 4 || !info.Resource.At.Equal(at) {
				t.Fatalf("live value not updated: %+v", info.Resource)
			}
			if mode == "nil" {
				if len(sink.writes) != 0 {
					t.Fatal("nil sink unexpectedly wrote a resource sample")
				}
				return
			}
			if len(sink.writes) != 1 || sink.writes[0].agent != "w1" || !sink.writes[0].at.Equal(at) || sink.writes[0].metrics != want {
				t.Fatalf("resource writes = %+v, want w1/%v/%+v", sink.writes, at, want)
			}
			// Invalid samples must not reach the resource sink or overwrite live state.
			links["w1"].h(context.Background(), envOf(t, channel.TypeResourceState, channel.ResourceStatePayload{CPUPercent: -1}))
			if len(sink.writes) != 1 {
				t.Fatal("invalid sample persisted")
			}
		})
	}
}

func TestObserveResourceStoreShared(t *testing.T) {
	for _, addr := range []string{"", "http://vm.invalid"} {
		t.Run(addr, func(t *testing.T) {
			o, err := fleet.OpenObserveWithOptions(t.TempDir(), fleet.ObserveOptions{
				MonitorStore: config.MonitorStoreConfig{Addr: addr},
			})
			if err != nil {
				t.Fatal(err)
			}
			if addr == "" {
				if o.Store != nil || o.Resources != nil {
					t.Fatal("VM not configured but a store is bound")
				}
			} else if vm, ok := o.Store.(*monitor.VMStore); !ok || o.Resources != vm {
				t.Fatal("resource writes do not share the configured VM client")
			}
		})
	}
}
