package main

import (
	"context"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/justinh-rahb/moontop/internal/moonraker/moonrakertest"
)

var ctrlC = tea.KeyMsg{Type: tea.KeyCtrlC}

// fakeStream replaces ffmpeg with a stream that runs until cancelled.
func fakeStream(t *testing.T) (started <-chan struct{}) {
	t.Helper()
	ch := make(chan struct{}, 1)
	orig := playStream
	playStream = func(ctx context.Context, _ string, _, _ int, _ func(image.Image) error) error {
		ch <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { playStream = orig })
	return ch
}

func streaming(t *testing.T, m model) model {
	t.Helper()
	started := fakeStream(t)
	m.camStream = "rtsp://printer.local/cam"
	_ = m.startStream()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stream didn't start")
	}
	return m
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// P used to leave the camera decoding the old printer's stream for the
// rest of the session.
func TestSwitchPrinterStopsCamera(t *testing.T) {
	m := streaming(t, readyModel(t, fakePrinter(t)))
	m, cmd := updateCmd(t, m, keyRunes("P"))
	if !m.switchPrinter || !isQuit(cmd) {
		t.Fatal("P didn't leave for the connection screen")
	}
	if !m.waitBackground(time.Second) {
		t.Fatal("camera stream still running after P")
	}
}

func TestQuitStopsCameraAndWaits(t *testing.T) {
	m := streaming(t, readyModel(t, fakePrinter(t)))
	m, cmd := updateCmd(t, m, keyRunes("q"))
	if !isQuit(cmd) {
		t.Fatal("q didn't quit")
	}
	if !m.waitBackground(time.Second) {
		t.Fatal("camera stream still running after quit")
	}
}

// slowUpload makes the fake's upload endpoint hang until the client
// gives up, and reports when a request arrives and when it's abandoned.
func slowUpload(t *testing.T, srv *moonrakertest.Server) (arrived, abandoned <-chan struct{}) {
	a, b := make(chan struct{}, 4), make(chan struct{}, 4)
	testDone := make(chan struct{})
	t.Cleanup(func() { close(testDone) }) // runs before the server's own cleanup
	srv.HandleHTTP("/server/files/upload", func(w http.ResponseWriter, r *http.Request) {
		// Read the body as Moonraker does; only then does the server
		// notice the client hanging up.
		_, _ = io.Copy(io.Discard, r.Body)
		a <- struct{}{}
		select {
		case <-r.Context().Done():
			b <- struct{}{}
		case <-testDone:
		}
	})
	return a, b
}

// startUpload begins an upload of a temp file and runs it in the
// background, the way bubbletea runs a Cmd.
func startUpload(t *testing.T, m *model, arrived <-chan struct{}) <-chan tea.Msg {
	t.Helper()
	local := filepath.Join(t.TempDir(), "part.gcode")
	if err := os.WriteFile(local, []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := m.beginUpload(startUploadMsg{local: local, dest: "part.gcode", size: "4 B"})
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("upload never reached the printer")
	}
	return done
}

func uploadAborted(t *testing.T, done <-chan tea.Msg, abandoned <-chan struct{}) {
	t.Helper()
	select {
	case msg := <-done:
		if op, ok := msg.(fileOpMsg); !ok || op.err == nil {
			t.Fatalf("upload ended with %#v, want a cancelled upload", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("upload still running after leaving")
	}
	select {
	case <-abandoned:
	case <-time.After(time.Second):
		t.Fatal("the printer never saw the upload end")
	}
}

func TestQuitMidUploadAsksThenCancels(t *testing.T) {
	srv := fakePrinter(t)
	arrived, abandoned := slowUpload(t, srv)
	m := readyModel(t, srv)
	done := startUpload(t, &m, arrived)

	m, cmd := updateCmd(t, m, keyRunes("q"))
	if isQuit(cmd) {
		t.Fatal("quit mid-upload without asking")
	}
	if m.confirmation == nil || !strings.Contains(m.confirmation.prompt, "upload is still running") {
		t.Fatalf("no leave prompt: %+v", m.confirmation)
	}

	m, cmd = updateCmd(t, m, keyRunes("y"))
	m, cmd = updateCmd(t, m, cmd())
	if !isQuit(cmd) {
		t.Fatal("y on the leave prompt didn't quit")
	}
	uploadAborted(t, done, abandoned)
	if len(m.uploads) != 0 {
		t.Fatalf("uploads still registered: %v", m.uploads)
	}
}

func TestSecondCtrlCLeavesWithoutAsking(t *testing.T) {
	srv := fakePrinter(t)
	arrived, abandoned := slowUpload(t, srv)
	m := readyModel(t, srv)
	done := startUpload(t, &m, arrived)

	m, cmd := updateCmd(t, m, ctrlC)
	if isQuit(cmd) || m.confirmation == nil || !m.confirmation.leave {
		t.Fatal("first ctrl+c should ask")
	}
	_, cmd = updateCmd(t, m, ctrlC)
	if !isQuit(cmd) {
		t.Fatal("second ctrl+c didn't quit")
	}
	uploadAborted(t, done, abandoned)
}

func TestSwitchPrinterMidUploadAsks(t *testing.T) {
	srv := fakePrinter(t)
	arrived, abandoned := slowUpload(t, srv)
	m := readyModel(t, srv)
	done := startUpload(t, &m, arrived)

	m, _ = updateCmd(t, m, keyRunes("P"))
	if m.confirmation == nil || !strings.Contains(m.confirmation.prompt, "Switch printer") {
		t.Fatalf("no switch prompt: %+v", m.confirmation)
	}
	// n stays, and the upload carries on.
	m = update(t, m, keyRunes("n"))
	if m.switchPrinter || len(m.uploads) != 1 {
		t.Fatal("n didn't keep the upload")
	}
	m, cmd := updateCmd(t, m, keyRunes("P"))
	m, cmd = updateCmd(t, m, keyRunes("y"))
	m, cmd = updateCmd(t, m, cmd())
	if !m.switchPrinter || !isQuit(cmd) {
		t.Fatal("y didn't switch printer")
	}
	uploadAborted(t, done, abandoned)
}

// The leave prompt sends nothing, so it works while disconnected.
func TestLeavePromptWorksWhileDisconnected(t *testing.T) {
	srv := fakePrinter(t)
	arrived, _ := slowUpload(t, srv)
	m := readyModel(t, srv)
	_ = startUpload(t, &m, arrived)
	m.connState = stateReconnecting

	m = update(t, m, keyRunes("q"))
	m, cmd := updateCmd(t, m, keyRunes("y"))
	if cmd == nil {
		t.Fatal("leave prompt held back while disconnected")
	}
	if _, cmd = updateCmd(t, m, cmd()); !isQuit(cmd) {
		t.Fatal("didn't quit")
	}
}

// Declining "upload and print" leaves nothing registered, so a later
// quit doesn't ask about an upload that never started.
func TestDeclinedUploadAndPrintRegistersNothing(t *testing.T) {
	srv := fakePrinter(t)
	m := readyModel(t, srv)
	local := filepath.Join(t.TempDir(), "part.gcode")
	if err := os.WriteFile(local, []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = m.uploadLocal(local, true)
	if m.confirmation == nil {
		t.Fatal("upload and print didn't confirm")
	}
	m = update(t, m, keyRunes("n"))
	if len(m.uploads) != 0 {
		t.Fatalf("declined upload registered: %v", m.uploads)
	}
	if _, cmd := updateCmd(t, m, keyRunes("q")); !isQuit(cmd) {
		t.Fatal("quit asked about an upload that never started")
	}
}
