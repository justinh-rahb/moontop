package main

import (
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/justinh-rahb/moontop/internal/moonraker"
	"github.com/justinh-rahb/moontop/internal/moonraker/moonrakertest"
)

// Values from a real print (Snapmaker U1, OrcaSlicer, TPU).
const npFile = "U1 Docking Pin Dampeners snapmaker bb_TPU_11m47s.gcode"

func nowPrintingPrinter(t *testing.T) *moonrakertest.Server {
	srv := fakePrinter(t)
	srv.Handle("server.files.metadata", moonrakertest.Result(map[string]any{
		"filename": npFile, "slicer": "OrcaSlicer", "estimated_time": 707,
		"layer_height": 0.2, "first_layer_height": 0.25, "object_height": 15.05,
		"layer_count": 75, "filament_total": 356.38,
	}))
	return srv
}

// status applies a status diff the way the listener does, running the
// follow-up Cmds (the metadata fetch) and feeding back their results.
func status(t *testing.T, m model, objects map[string]any) model {
	t.Helper()
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range msg {
				run(c)
			}
		case jobMetaMsg:
			m = update(t, m, msg)
		}
	}
	run(m.onStatusUpdate(rawParams(t, objects, 2.0)))
	return m
}

func printingDiff(state string) map[string]any {
	return map[string]any{
		"print_stats": map[string]any{
			"state": state, "filename": npFile,
			"print_duration": 527.39, "total_duration": 881.71, "filament_used": 269.97,
			"info": map[string]any{"current_layer": 53.0, "total_layer": 75.0},
		},
		"virtual_sdcard": map[string]any{"progress": 0.7037},
		"gcode_move":     map[string]any{"gcode_position": []any{133.4, 134.4, 10.65, 0.89}},
	}
}

func TestNowPrintingReplacesFilesDuringPrint(t *testing.T) {
	srv := nowPrintingPrinter(t)
	m := readyModel(t, srv)
	if got := m.paneTitle(focusFiles); !strings.Contains(got, "Files") {
		t.Fatalf("idle title = %q", got)
	}

	m = status(t, m, printingDiff("printing"))
	if got := m.paneTitle(focusFiles); !strings.Contains(got, "Now printing") {
		t.Fatalf("printing title = %q", got)
	}
	body := m.renderFiles()
	for _, want := range []string{
		"U1 Docking Pin", "70%",
		"53 / 75", "10.65 / 15.05 mm",
		"8m47s (14m41s total)", "Slicer", "11m47s",
		"0.27 / 0.36 m",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	calls := srv.CallsTo("server.files.metadata")
	if len(calls) != 1 || !strings.Contains(string(calls[0].Params), npFile) {
		t.Fatalf("metadata calls = %v", calls)
	}

	// Another diff for the same file doesn't fetch again.
	m = status(t, m, map[string]any{"virtual_sdcard": map[string]any{"progress": 0.71}})
	if n := len(srv.CallsTo("server.files.metadata")); n != 1 {
		t.Fatalf("metadata fetched %d times", n)
	}

	m = status(t, m, map[string]any{"print_stats": map[string]any{"state": "paused"}})
	if got := m.paneTitle(focusFiles); !strings.Contains(got, "Paused") {
		t.Fatalf("paused title = %q", got)
	}

	m = status(t, m, map[string]any{"print_stats": map[string]any{"state": "complete"}})
	if got := m.paneTitle(focusFiles); !strings.Contains(got, "Files") {
		t.Fatalf("title after the print = %q", got)
	}
}

func TestNowPrintingListToggle(t *testing.T) {
	srv := nowPrintingPrinter(t)
	m := readyModel(t, srv)
	m.setFocus(focusFiles)

	// Idle: l does nothing and isn't offered.
	m = press(t, m, "l")
	if m.showFileList {
		t.Fatal("l toggled with no print running")
	}
	if pane, _ := footerHints(&m); strings.Contains(strings.Join(pane, " "), "list/status") {
		t.Fatal("l offered with no print running")
	}

	m = status(t, m, printingDiff("printing"))
	pane, _ := footerHints(&m)
	joined := strings.Join(pane, " ")
	if !strings.Contains(joined, "l list/status") || strings.Contains(joined, "enter print") {
		t.Fatalf("footer during print = %q", joined)
	}

	// enter would start the hidden list's selection — it must not.
	m = press(t, m, "enter")
	if m.confirmation != nil {
		t.Fatal("enter in Now printing asked to start a print")
	}

	m = press(t, m, "l")
	if !m.showFileList || strings.Contains(m.paneTitle(focusFiles), "Now printing") {
		t.Fatal("l didn't switch to the file list")
	}
	m = press(t, m, "l")
	if m.showFileList {
		t.Fatal("second l didn't switch back")
	}

	// The list choice ends with the print.
	m = press(t, m, "l")
	m = status(t, m, map[string]any{"print_stats": map[string]any{"state": "complete"}})
	if m.showFileList {
		t.Fatal("file-list choice outlived the print")
	}
}

func TestLayersFallBackToFileAndZ(t *testing.T) {
	md := moonraker.FileMetadata{FirstLayerHeight: 0.25, LayerHeight: 0.2, ObjectHeight: 15.05}
	for _, tc := range []struct {
		name       string
		job        printJob
		md         moonraker.FileMetadata
		z          float64
		zOK        bool
		cur, total int
	}{
		{"print_stats info wins", printJob{Layer: 12, TotalLayers: 40}, md, 10.65, true, 12, 40},
		{"from Z and heights", printJob{}, md, 10.65, true, 53, 75},
		{"first layer", printJob{}, md, 0.25, true, 1, 75},
		{"layer_count", printJob{}, moonraker.FileMetadata{LayerCount: 80, FirstLayerHeight: 0.2, LayerHeight: 0.2}, 2.0, true, 10, 80},
		{"clamped to total", printJob{}, md, 30, true, 75, 75},
		{"no metadata", printJob{}, moonraker.FileMetadata{}, 10.65, true, 0, 0},
		{"Z unknown", printJob{}, md, 0, false, 0, 75},
	} {
		cur, total := layers(tc.job, tc.md, tc.z, tc.zOK)
		if cur != tc.cur || total != tc.total {
			t.Errorf("%s: got %d / %d, want %d / %d", tc.name, cur, total, tc.cur, tc.total)
		}
	}
}

// A null info field (SET_PRINT_STATS_INFO never called) reads as unknown.
func TestPrintStatsInfoNulls(t *testing.T) {
	var job printJob
	var raw map[string]map[string]any
	if err := json.Unmarshal([]byte(`{"print_stats":{"info":{"current_layer":null,"total_layer":null}}}`), &raw); err != nil {
		t.Fatal(err)
	}
	mergeStatus(map[string]*sensorState{}, new([3]float64), &job, new(limits), new(klippyStatus), rawObjects{}, raw)
	if job.Layer != 0 || job.TotalLayers != 0 {
		t.Fatalf("got %d / %d", job.Layer, job.TotalLayers)
	}
}
