package moonraker_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/justinh-rahb/moontop/internal/moonraker"
	"github.com/justinh-rahb/moontop/internal/moonraker/moonrakertest"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// rpc runs fn in the background and returns its error on a channel.
func rpc(fn func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

func mustFail(t *testing.T, what string, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		if err == nil {
			t.Fatalf("%s: succeeded, want an error", what)
		}
		return err
	case <-time.After(wait):
		t.Fatalf("%s: still waiting — would hang forever", what)
	}
	return nil
}

// A printer that goes silent without closing the socket (power or
// Wi-Fi lost) is noticed by the keepalive: the in-flight RPC fails
// and the disconnect fires, so the dashboard reconnects.
func TestSilentConnectionIsDetected(t *testing.T) {
	defer moonraker.SetKeepalive(20*time.Millisecond, 150*time.Millisecond)()
	srv := moonrakertest.New(t)
	c := dial(t, srv)
	srv.WaitForConnections(1, wait)

	srv.Freeze()
	call := rpc(func() error { return c.GcodeScript("G4 P0") })

	select {
	case err := <-c.Disconnected():
		if !strings.Contains(err.Error(), "no reply from Moonraker") {
			t.Errorf("disconnect reason = %v", err)
		}
	case <-time.After(wait):
		t.Fatal("silent connection never reported as disconnected")
	}
	mustFail(t, "RPC on a silent connection", call)
}

// A healthy but quiet connection stays up: Moonraker answers pings.
func TestQuietConnectionStaysUp(t *testing.T) {
	defer moonraker.SetKeepalive(20*time.Millisecond, 150*time.Millisecond)()
	srv := moonrakertest.New(t)
	c := dial(t, srv)
	srv.WaitForConnections(1, wait)

	select {
	case err := <-c.Disconnected():
		t.Fatalf("quiet but healthy connection dropped: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := c.GcodeScript("G4 P0"); err != nil {
		t.Fatalf("RPC after a quiet spell: %v", err)
	}
}

// An RPC waiting on a reply returns promptly when the connection drops.
func TestDropReleasesInFlightRPC(t *testing.T) {
	srv := moonrakertest.New(t)
	release := make(chan struct{})
	defer close(release)
	srv.Handle("printer.gcode.script", func(json.RawMessage) (any, error) {
		<-release
		return "ok", nil
	})
	c := dial(t, srv)
	srv.WaitForConnections(1, wait)

	call := rpc(func() error { return c.GcodeScript("M109 S210") })
	srv.WaitForCall("printer.gcode.script", 1, wait)
	srv.DropConnections()
	mustFail(t, "RPC across a dropped connection", call)
}

// Quitting while a reconnect is mid-handshake must not leave the new
// connection open with nobody to close it.
func TestCloseDuringReconnectLeavesNoConnection(t *testing.T) {
	srv := moonrakertest.New(t)
	c, err := moonraker.New(srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	srv.WaitForConnections(1, wait)
	srv.DropConnections()
	<-c.Disconnected()

	srv.SetUpgradeDelay(200 * time.Millisecond)
	reconnect := rpc(func() error { return c.Reconnect(context.Background()) })
	time.Sleep(50 * time.Millisecond) // the handshake is under way
	_ = c.Close()

	mustFail(t, "Reconnect after Close", reconnect)
	waitFor(t, "the half-made connection to close", func() bool { return srv.Connections() == 0 })
	if err := c.GcodeScript("G28"); err == nil {
		t.Fatal("send after Close succeeded")
	}
}

// Close ends the read loop even when the peer never answers the close
// frame (a half-open connection).
func TestCloseEndsReadLoopOnSilentPeer(t *testing.T) {
	srv := moonrakertest.New(t)
	before := moonraker.LiveReadLoops()
	c, err := moonraker.New(srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	srv.WaitForConnections(1, wait)
	waitFor(t, "the read loop to start", func() bool { return moonraker.LiveReadLoops() == before+1 })
	srv.Freeze()
	_ = c.Close()
	waitFor(t, "the read loop to exit", func() bool { return moonraker.LiveReadLoops() == before })
}
