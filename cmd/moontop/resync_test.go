package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/justinh-rahb/moontop/internal/moonraker"
)

// A flood that overruns the notification buffer drops diffs; the resync
// marker that follows makes the model query the printer, so it ends on
// the printer's final state instead of the last diff that got through.
func TestDroppedUpdatesResyncToFinalState(t *testing.T) {
	srv := fakePrinter(t)
	const flood = 400
	final := float64(flood)
	srv.Handle("printer.objects.query", func(raw json.RawMessage) (any, error) {
		return map[string]any{"eventtime": 2.0, "status": map[string]any{
			"extruder": map[string]any{"temperature": final, "target": 0.0},
		}}, nil
	})
	m := readyModel(t, srv)
	ch := m.client.Notifications()

	for i := 1; i <= flood; i++ {
		srv.Notify(moonraker.MethodStatusUpdate,
			map[string]any{"extruder": map[string]any{"temperature": float64(i)}}, float64(i))
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.client.Dropped()+int64(len(ch)) < flood && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.client.Dropped() == 0 {
		t.Fatal("flood didn't overrun the buffer")
	}

	// Drain like the listener would, then one more notification brings
	// the marker through.
	apply := func(n moonraker.Notification) {
		h := notificationHandlers[n.Method]
		if h == nil {
			return
		}
		cmd := h(&m, n.Params)
		if n.Method == moonraker.MethodResync {
			m = update(t, m, cmd())
		}
	}
	for len(ch) > 0 {
		apply(<-ch)
	}
	if got := m.sensors["extruder"].Current; got == final {
		t.Fatalf("extruder already at %v before the resync; flood too small", got)
	}
	srv.Notify(moonraker.MethodProcStatUpdate, map[string]any{})
	for seen := false; !seen; {
		select {
		case n := <-ch:
			seen = n.Method == moonraker.MethodResync
			apply(n)
		case <-time.After(2 * time.Second):
			t.Fatal("no resync marker after the drain")
		}
	}

	if got := m.sensors["extruder"].Current; got != final {
		t.Fatalf("extruder = %v after resync, want the printer's %v", got, final)
	}
	if len(srv.CallsTo("printer.objects.query")) == 0 {
		t.Fatal("resync didn't query the printer")
	}
	if !logContains(m, "resynced after") {
		t.Fatal("resync not noted in the console")
	}
}

// Before the first snapshot there's no subscription to re-query; a lost
// notify_klippy_ready could be why, so the marker reruns initialize.
func TestResyncBeforeReadyRunsInitialize(t *testing.T) {
	srv := fakePrinter(t)
	m := newTestModel(t, srv)
	cmd := m.onResync(nil)
	if cmd == nil {
		t.Fatal("no Cmd")
	}
	if _, ok := cmd().(initMsg); !ok {
		t.Fatal("resync before ready didn't run initialize")
	}
}
