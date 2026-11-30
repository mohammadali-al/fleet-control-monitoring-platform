package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/pki"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

func TestDialingMonitorHandlesDataAck(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		name := "matching ack advances through batches"
		if malformed {
			name = "malformed ack retains batch"
		}
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			m := &DialingMonitor{log: slog.New(slog.NewTextHandler(&logs, nil))}
			sent := 0
			m.fl = monitor.NewFlusher(func(ctx context.Context, env channel.Envelope) error {
				sent++
				var batch monitor.Batch
				if err := json.Unmarshal(env.Payload, &batch); err != nil {
					t.Fatal(err)
				}
				ack, err := channel.NewEnvelope(channel.TypeMonDataAck, env.ID, channel.MonDataAckPayload{
					Seq: batch.Seq, Session: batch.Session, Sum: batch.Sum, OK: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if malformed {
					ack.Payload = []byte(`{"seq":"invalid"}`)
				}
				m.handle(ctx, ack)
				return nil
			}, monitor.FlusherOptions{MaxBatch: 1, AckTimeout: 20 * time.Millisecond})
			for range 2 {
				m.fl.Add(probe.Result{TargetID: "tcp", Type: probe.TypeTCP, Time: time.Now(), OK: true})
			}
			err := m.fl.Flush(context.Background())
			if malformed {
				if err == nil || m.Pending() != 2 || sent != 1 {
					t.Fatalf("malformed ack: err=%v pending=%d sent=%d", err, m.Pending(), sent)
				}
				if !bytes.Contains(logs.Bytes(), []byte("bad mon-data-ack")) {
					t.Fatalf("missing malformed ack warning: %s", logs.String())
				}
			} else if err != nil || m.Pending() != 0 || sent != 2 {
				t.Fatalf("matching acks: err=%v pending=%d sent=%d", err, m.Pending(), sent)
			}
		})
	}
}

func TestDialingMonitorResendsUnackedBatchOnReconnect(t *testing.T) {
	ca, err := pki.NewCA(pki.Options{})
	if err != nil {
		t.Fatal(err)
	}
	serverCert, serverKey, err := ca.IssuePeer("main", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	serverTLS, err := pki.ServerTLSConfig(serverCert, serverKey, ca.CertPEM())
	if err != nil {
		t.Fatal(err)
	}
	agentCert, agentKey, err := ca.IssuePeer("mon", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agentTLS, err := channel.AgentDialTLSConfig(agentCert, agentKey, ca.CertPEM(), "main")
	if err != nil {
		t.Fatal(err)
	}
	connections := make(chan *channel.Conn, 8)
	batches := make(chan channel.Envelope, 8)
	acceptor, err := channel.Accept(channel.AcceptorConfig{
		Addr: "127.0.0.1:0", TLS: serverTLS, ServerID: "main",
		Attach: func(_ string, conn *channel.Conn) (channel.Handler, func(), error) {
			connections <- conn
			return func(_ context.Context, env channel.Envelope) {
				if env.Type == channel.TypeMonData {
					batches <- env
				}
			}, nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = acceptor.Close() })
	m, err := NewDialingMonitor(MonitorConfig{
		MachineID: "mon", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, DialSettings{
		ServerAddr: acceptor.Addr().String(), TLS: agentTLS,
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.pip.unbind)
	// Keep both the retry tick and ack timeout beyond the assertion deadline:
	// only the actual connect callback can cause the prompt resend.
	m.fl = monitor.NewFlusher(m.send, monitor.FlusherOptions{Interval: 3 * time.Second, AckTimeout: time.Minute})
	m.fl.Add(probe.Result{TargetID: "tcp", Type: probe.TypeTCP, Time: time.Now(), OK: true})
	ctx, cancel := context.WithCancel(context.Background())
	serverDone, dialDone, flushDone := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() { serverDone <- acceptor.Serve(ctx) }()
	go func() { dialDone <- m.d.Run(ctx) }()
	go func() { defer close(flushDone); m.fl.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-flushDone
		if err := <-dialDone; err != nil {
			t.Errorf("dialer: %v", err)
		}
		if err := <-serverDone; err != nil {
			t.Errorf("acceptor: %v", err)
		}
	})
	nextConnection := func() *channel.Conn {
		t.Helper()
		select {
		case conn := <-connections:
			return conn
		case <-time.After(time.Second):
			t.Fatal("monitor did not connect")
			return nil
		}
	}
	nextBatch := func() channel.Envelope {
		t.Helper()
		select {
		case env := <-batches:
			return env
		case <-time.After(time.Second):
			t.Fatal("connect did not promptly send the unacked batch")
			return channel.Envelope{}
		}
	}
	firstConnection := nextConnection()
	first := nextBatch()
	if m.Pending() != 1 {
		t.Fatal("batch was released before an ack")
	}
	if err := firstConnection.Close(); err != nil {
		t.Fatal(err)
	}
	reconnected := nextConnection()
	resent := nextBatch()
	if first.ID != resent.ID || !bytes.Equal(first.Payload, resent.Payload) {
		t.Fatalf("reconnect changed the batch: first=%s resent=%s", first.Payload, resent.Payload)
	}
	var batch monitor.Batch
	if err := json.Unmarshal(resent.Payload, &batch); err != nil {
		t.Fatal(err)
	}
	ack, err := channel.NewEnvelope(channel.TypeMonDataAck, resent.ID, channel.MonDataAckPayload{
		Seq: batch.Seq, Session: batch.Session, Sum: batch.Sum, OK: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reconnected.Send(ctx, ack); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for m.Pending() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("ack of the resent batch did not clear the backlog")
		}
		time.Sleep(time.Millisecond)
	}
}
