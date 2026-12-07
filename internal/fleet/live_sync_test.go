package fleet

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
)

func TestLateSyncCallbackCannotOverwriteNewerPull(t *testing.T) {
	m := &Manager{
		observeState: newObserveState(),
		bus:          newBus(),
		log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// Simulate an accepted push transfer (token 1), then supersede it with a newer
	// pull transfer (token 2). A late completion callback for token 1 must not
	// overwrite token 2's active pulling state.
	lateDone := m.startPushSync("w1")

	m.omx.Lock()
	pullToken := m.beginSyncLocked("w1", "pull", time.Now())
	m.omx.Unlock()

	lateDone(evidence.Result{Fetched: []string{"old.ndjson"}}, nil)

	st := m.SyncStatuses()["w1"]
	if st.State != "pulling" || st.Trigger != "pull" {
		t.Fatalf("late push callback overwrote newer pull: %+v", st)
	}

	// Now finish the newer pull transfer -> transitions cleanly to done/pull.
	m.finishSync("w1", pullToken, "pull", time.Now(), evidence.Result{Fetched: []string{"new.ndjson"}}, nil)
	st = m.SyncStatuses()["w1"]
	if st.State != "done" || st.Trigger != "pull" || st.Fetched != 1 {
		t.Fatalf("newer pull completion = %+v", st)
	}
}
