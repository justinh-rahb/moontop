package main

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// ---------------------------------------------------------------------------
// Leaving a printer
//
// q / F10 / ctrl+c quit and P switches printer; both go through leave.
// Whatever runs in the background for this printer stops first: the
// camera stream (ffmpeg) and any uploads. A running upload asks before
// it's cancelled; answering y, or pressing ctrl+c again, leaves.
// ---------------------------------------------------------------------------

// leaveMsg is the leave prompt's y.
type leaveMsg struct{ switchPrinter bool }

func (m model) leave(switchPrinter bool) (tea.Model, tea.Cmd) {
	asked := m.confirmation != nil && m.confirmation.leave
	if len(m.uploads) > 0 && !asked {
		what := "Quit"
		if switchPrinter {
			what = "Switch printer"
		}
		n := "An upload is"
		if len(m.uploads) > 1 {
			n = "Uploads are"
		}
		m.confirmation = &pendingConfirmation{
			prompt: n + " still running. " + what + " and cancel it?",
			onYes:  func() tea.Msg { return leaveMsg{switchPrinter} },
			local:  true,
			leave:  true,
		}
		return m, nil
	}
	return m.leaveNow(switchPrinter)
}

func (m model) leaveNow(switchPrinter bool) (tea.Model, tea.Cmd) {
	m.confirmation = nil
	m.teardown()
	if switchPrinter {
		// runDashboard closes the client and goes back to the
		// connection screen. Nothing is sent to the printer; a print
		// carries on without us.
		m.switchPrinter = true
	} else {
		m.client.Close()
	}
	return m, tea.Quit
}

// teardown stops this printer's background work. Safe to call twice.
func (m *model) teardown() {
	m.stopStream()
	for id, cancel := range m.uploads {
		cancel()
		delete(m.uploads, id)
	}
}

// waitBackground waits up to d for background goroutines (ffmpeg) to
// finish after teardown, so none outlive the dashboard. It reports
// whether they all did.
func (m model) waitBackground(d time.Duration) bool {
	if m.bg == nil {
		return true
	}
	done := make(chan struct{})
	go func() { m.bg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
