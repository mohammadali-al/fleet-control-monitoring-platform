// This synthetic localhost fixture exercises export functions, not panel auth
// or routing. It never opens configured application data directories.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
)

const machine = "fixture-machine"
const command = `fixture --target 192.0.2.1 --label "comma, value"`

func fixture(dir string) (*evidence.Archive, error) {
	a, err := evidence.OpenArchive(dir, evidence.ArchiveOptions{DiskUsage: func(string) (float64, error) { return 1, nil }})
	if err != nil {
		return nil, err
	}
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 123456789, time.UTC)
	empty := sha256.Sum256(nil)
	for _, id := range []string{"known", "empty-command", "unknown", "zero"} {
		m := capture.SessionManifest{SchemaVersion: 1, SessionID: id, Command: command, User: "fixture-user", Host: "fixture-host", Mode: "oneshot", AgentStartTime: t0, AgentEndTime: t0.Add(time.Second)}
		if id == "empty-command" {
			m.Command = ""
		}
		var entries []capture.SegmentEntry
		var source string
		if id != "zero" {
			r := capture.Record{SessionID: id, Timestamp: t0, Protocol: capture.ProtoTCP, Src: "192.0.2.1:40000", Dst: "198.51.100.1:443", Flags: "SYN", PayloadStatus: "full", PayloadSHA256: hex.EncodeToString(empty[:]), SrcIPUsed: "192.0.2.1"}
			data, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			data = append(data, '\n')
			sum := sha256.Sum256(data)
			e := capture.SegmentEntry{SessionID: id, File: id + ".ndjson", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)), Records: 1, StartTime: t0, EndTime: t0, SchemaVersion: capture.SchemaVersion, Compression: capture.CompressionNone}
			source = filepath.Join(dir, e.File)
			if err := os.WriteFile(source, data, 0o640); err != nil {
				return nil, err
			}
			entries = append(entries, e)
		}
		m, err = capture.RebuildSessionManifest(dir, m, entries)
		if err != nil {
			return nil, err
		}
		if id != "unknown" {
			if err := a.StoreSessionManifest(machine, m); err != nil {
				return nil, err
			}
		}
		if len(entries) > 0 {
			if _, err := a.Commit(machine, entries[0], source); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func run() error {
	duration := flag.Duration("duration", 90*time.Second, "maximum fixture lifetime")
	flag.Parse()
	dir, err := os.MkdirTemp("", "T-0102-fixture-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	a, err := fixture(dir)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/evidence/export", func(w http.ResponseWriter, r *http.Request) {
		sel := evidence.Selector{Machine: r.URL.Query().Get("machine"), Session: r.URL.Query().Get("session")}
		var out func(io.Writer, *evidence.Archive, evidence.Selector) (int, error)
		switch r.URL.Query().Get("format") {
		case "json":
			w.Header().Set("Content-Type", "application/json")
			out = evidence.ExportJSON
		case "csv":
			w.Header().Set("Content-Type", "text/csv")
			out = evidence.ExportCSV
		case "pcapng":
			w.Header().Set("Content-Type", "application/vnd.tcpdump.pcap")
			out = evidence.ExportPCAPNG
		default:
			http.Error(w, "unknown format", http.StatusBadRequest)
			return
		}
		if _, err := out(w, a, sel); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	fmt.Printf("http://%s\n", l.Addr())
	select {
	case err := <-done:
		if err != http.ErrServerClosed {
			return err
		}
	case <-ctx.Done():
	}
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdown); err != nil {
		_ = srv.Close()
		return err
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
