package main

import (
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/justinh-rahb/moontop/internal/moonraker"
)

// ---------------------------------------------------------------------------
// Now printing
//
// While a print is running or paused, pane 1 shows the job instead of
// the file list, as Mainsail's status panel does: file, progress, layer,
// height, times and filament. l flips back to the list for the rest of
// the print. Everything shown comes from print_stats, virtual_sdcard,
// gcode_move and the file's metadata.
// ---------------------------------------------------------------------------

// jobMetaMsg carries the running file's metadata.
type jobMetaMsg struct {
	filename string
	meta     moonraker.FileMetadata
	err      error
}

// showingNowPrinting reports whether pane 1 is the job view right now.
func (m *model) showingNowPrinting() bool {
	return jobActive(m.job.State) && !m.showFileList
}

// fileListShown is the key registry's predicate for the file-list keys.
func fileListShown(m *model) (bool, string) {
	return !m.showingNowPrinting(), "with the file list (l)"
}

// duringPrint is the key registry's predicate for the l toggle.
func duringPrint(m *model) (bool, string) {
	return jobActive(m.job.State), "while printing"
}

// syncJobMeta fetches the job file's metadata once per file, and puts
// the pane back to the job view when a print ends.
func (m *model) syncJobMeta() tea.Cmd {
	if !jobActive(m.job.State) {
		m.showFileList = false
		return nil
	}
	name := m.job.Filename
	if name == "" || name == m.jobMetaFor {
		return nil
	}
	m.jobMetaFor = name
	m.jobMeta = moonraker.FileMetadata{}
	client := m.client
	return func() tea.Msg {
		md, err := client.Metadata(name)
		return jobMetaMsg{filename: name, meta: md, err: err}
	}
}

func (m *model) onJobMeta(msg jobMetaMsg) {
	if msg.filename != m.jobMetaFor {
		return // the print changed while this was in flight
	}
	if msg.err != nil {
		// Files printed from outside the gcodes root (or deleted) have
		// none; the pane just leaves the slicer fields out.
		return
	}
	m.jobMeta = msg.meta
}

// gcodeZ is the toolhead Z in gcode coordinates, ok false if unknown.
func (m *model) gcodeZ() (float64, bool) {
	pos, _ := m.raw["gcode_move"]["gcode_position"].([]any)
	if len(pos) < 3 {
		return 0, false
	}
	z, ok := pos[2].(float64)
	return z, ok
}

// layers returns the current and total layer: print_stats.info when the
// slicer sets it, otherwise worked out from the file's layer heights
// and the toolhead Z, as Mainsail does. 0 means unknown.
func layers(job printJob, md moonraker.FileMetadata, z float64, zKnown bool) (cur, total int) {
	cur, total = job.Layer, job.TotalLayers
	first, lh := float64(md.FirstLayerHeight), float64(md.LayerHeight)
	if total == 0 {
		switch {
		case md.LayerCount > 0:
			total = int(md.LayerCount)
		case md.ObjectHeight > 0 && first > 0 && lh > 0:
			total = ceilLayer((float64(md.ObjectHeight)-first)/lh + 1)
		}
	}
	if cur == 0 && zKnown && z > 0 && first > 0 && lh > 0 {
		cur = ceilLayer((z-first)/lh + 1)
		if cur < 1 {
			cur = 1
		}
		if total > 0 && cur > total {
			cur = total
		}
	}
	return cur, total
}

// renderNowPrinting is pane 1's body during a print.
func (m model) renderNowPrinting() string {
	w := m.layout.filesContentW
	if w < 10 {
		w = 10
	}
	const labelW = 9
	row := func(label, value string) string {
		return jogHintStyle.Render(fmt.Sprintf("%-*s", labelW, label)) + truncateRunes(value, w-labelW)
	}

	lines := []string{ellipsizeMiddle(m.job.Filename, w)}

	pct := int(m.job.Progress*100 + 0.5)
	barW := w - 5
	if barW > 0 {
		fill := int(m.job.Progress*float64(barW) + 0.5)
		if fill > barW {
			fill = barW
		}
		lines = append(lines, jogStepStyle.Render(strings.Repeat("█", fill))+
			jogHintStyle.Render(strings.Repeat("░", barW-fill))+fmt.Sprintf("%4d%%", pct))
	}
	lines = append(lines, "")

	z, zOK := m.gcodeZ()
	if cur, total := layers(m.job, m.jobMeta, z, zOK); cur > 0 || total > 0 {
		v := fmt.Sprint(cur)
		if cur == 0 {
			v = "–"
		}
		if total > 0 {
			v += fmt.Sprintf(" / %d", total)
		}
		lines = append(lines, row("Layer", v))
	}
	if zOK {
		v := fmt.Sprintf("%.2f", z)
		if h := float64(m.jobMeta.ObjectHeight); h > 0 {
			v += fmt.Sprintf(" / %.2f", h)
		}
		lines = append(lines, row("Height", v+" mm"))
	}

	elapsed := formatDuration(m.job.Duration)
	if m.job.TotalDuration > m.job.Duration+1 {
		elapsed += " (" + formatDuration(m.job.TotalDuration) + " total)"
	}
	lines = append(lines, row("Elapsed", elapsed))
	left := formatETA(m.job.Duration, m.job.Progress)
	if m.job.State == "printing" && m.job.Progress >= 0.01 {
		rem := m.job.Duration/m.job.Progress - m.job.Duration
		left += " · done " + time.Now().Add(time.Duration(rem)*time.Second).Format("15:04")
	}
	lines = append(lines, row("Left", left))
	if est := float64(m.jobMeta.EstimatedTime); est > 0 {
		lines = append(lines, row("Slicer", formatDuration(est)))
	}
	if m.job.FilamentUsed > 0 || m.jobMeta.FilamentTotal > 0 {
		v := fmt.Sprintf("%.2f", m.job.FilamentUsed/1000)
		if t := float64(m.jobMeta.FilamentTotal); t > 0 {
			v += fmt.Sprintf(" / %.2f", t/1000)
		}
		lines = append(lines, row("Filament", v+" m"))
	}

	return strings.Join(lines, "\n")
}

// ceilLayer rounds a layer number up, ignoring float noise: 10.4/0.2
// is 52.000000000000007, which is layer 52, not 53.
func ceilLayer(v float64) int {
	return int(math.Ceil(v - 1e-6))
}
