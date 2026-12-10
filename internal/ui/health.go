//go:build windows

package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/coreaudio"
	"github.com/0p3nMike/p1ped/internal/engine"
	"github.com/0p3nMike/p1ped/internal/win98"
)

// HealthScreen manages the silent Sink, Outputs list, and live Engine Health
// diagnostics (fill, buffer size, clock drift ppm, underruns, resets, reconnect).
type HealthScreen struct {
	cfg *config.Config
	eng *engine.Engine

	status    *canvas.Text
	outList   *fyne.Container
	healthBox *fyne.Container
	summary   *canvas.Text
	object    fyne.CanvasObject
}

func NewHealthScreen(cfg *config.Config, eng *engine.Engine) *HealthScreen {
	h := &HealthScreen{
		cfg:       cfg,
		eng:       eng,
		status:    canvas.NewText("", win98.Muted()),
		outList:   container.NewVBox(),
		healthBox: container.NewVBox(),
		summary:   canvas.NewText("", win98.Muted()),
	}
	h.status.TextSize = 11
	h.summary.TextSize = 11

	devs, _ := coreaudio.Devices()
	devNames := make([]string, 0, len(devs))
	for _, d := range devs {
		devNames = append(devNames, d.Full)
	}
	_, _, curSink, _ := cfg.Snapshot()
	sinkPick := widget.NewSelect(devNames, func(v string) {
		cfg.Mutate(func(c *config.Config) { c.Sink = v })
		cfg.SaveQuiet()
		eng.ReloadConfig()
		h.setStatus("Sink updated: " + v)
	})
	if curSink != "" {
		sinkPick.SetSelected(curSink)
	}
	setDefBtn := win98.NewButton("Set as Windows Default", func() {
		if err := eng.ApplySinkAsDefault(); err != nil {
			h.setStatus(err.Error())
			return
		}
		h.setStatus("Windows default output set to sink")
	})

	// Add Output form
	addPick := widget.NewSelect(devNames, nil)
	addName := widget.NewEntry()
	addName.SetPlaceHolder("Label (e.g. Headset, Speakers, Stream)")
	streamChk := widget.NewCheck("Mute endpoint for OBS Audio Output Capture", nil)
	addOutBtn := win98.NewButton("Add Output", func() {
		dev := addPick.Selected
		if dev == "" {
			h.setStatus("Select a playback device first")
			return
		}
		lbl := strings.TrimSpace(addName.Text)
		if lbl == "" {
			lbl = shortName(dev)
		}
		_, outs, _, _ := cfg.Snapshot()
		id := fmt.Sprintf("out-%d", len(outs)+1)
		if streamChk.Checked {
			id = "stream"
			for _, o := range outs {
				if o.ID == id {
					id = fmt.Sprintf("stream-%d", len(outs)+1)
				}
			}
		}
		outs = append(outs, config.Output{ID: id, Name: lbl, Device: dev, Stream: streamChk.Checked})
		cfg.SetOutputs(outs)
		cfg.SaveQuiet()
		eng.ReloadConfig()
		addName.SetText("")
		streamChk.SetChecked(false)
		h.rebuildOutputs()
		h.setStatus("Added output " + lbl)
	})

	sinkPanel := win98.NewPanel(container.NewVBox(
		sectionTitle("Silent Sink (Windows Default Output)"),
		container.NewBorder(nil, nil, nil, setDefBtn, sinkPick),
	))
	outsPanel := win98.NewPanel(container.NewVBox(
		sectionTitle("Playback Outputs"),
		h.outList,
		widget.NewSeparator(),
		addPick,
		container.NewBorder(nil, nil, nil, addOutBtn, addName),
		streamChk,
	))
	healthPanel := win98.NewPanel(container.NewVBox(
		sectionTitle("Engine Health"),
		h.summary,
		h.healthBox,
	))

	h.object = container.NewVScroll(container.NewVBox(sinkPanel, outsPanel, healthPanel, h.status))
	h.rebuildOutputs()
	h.Tick()
	return h
}

func (h *HealthScreen) Object() fyne.CanvasObject { return h.object }

func (h *HealthScreen) setStatus(s string) {
	h.status.Text = s
	h.status.Refresh()
}

func (h *HealthScreen) rebuildOutputs() {
	h.outList.Objects = nil
	_, outs, _, _ := h.cfg.Snapshot()
	if len(outs) == 0 {
		h.outList.Add(canvas.NewText("No outputs added yet.", win98.Muted()))
	}
	for _, o := range outs {
		out := o
		tag := ""
		if out.Stream {
			tag = " [OBS muted]"
		}
		lbl := canvas.NewText(fmt.Sprintf("%s%s -> %s", out.Name, tag, out.Device), win98.Text())
		lbl.TextSize = 11
		recBtn := win98.NewButton("Reconnect", func() {
			h.eng.ReconnectOutput(out.ID)
			h.setStatus("Reconnecting " + out.Name)
		})
		rmBtn := win98.NewButton("Remove", func() {
			_, cur, _, _ := h.cfg.Snapshot()
			next := make([]config.Output, 0, len(cur))
			for _, x := range cur {
				if x.ID != out.ID {
					next = append(next, x)
				}
			}
			h.cfg.SetOutputs(next)
			h.cfg.SaveQuiet()
			h.eng.ReloadConfig()
			h.rebuildOutputs()
		})
		h.outList.Add(container.NewBorder(nil, nil, nil, container.NewHBox(recBtn, rmBtn), lbl))
	}
	h.outList.Refresh()
}

// Tick refreshes live engine health metrics (called at ~1 Hz).
func (h *HealthScreen) Tick() {
	stats, blocks, late := h.eng.Stats()
	h.summary.Text = fmt.Sprintf("Mixer blocks: %d | Late skips: %d | Active streams: %d", blocks, late, len(stats))
	h.summary.Refresh()

	h.healthBox.Objects = nil
	if len(stats) == 0 {
		h.healthBox.Add(canvas.NewText("No active audio streams.", win98.Muted()))
		h.healthBox.Refresh()
		return
	}
	for _, st := range stats {
		s := st
		led := win98.NewLED(win98.LEDOff)
		if s.Connected {
			if s.Underruns > 0 || s.HWUnderruns > 0 || s.Resets > 0 {
				led.Set(win98.LEDWarn)
			} else {
				led.Set(win98.LEDOn)
			}
		}
		line := fmt.Sprintf("%-3s %-26s fill %4.1fms  buf %4.1fms  under %d  hw %d  rst %d  %+d ppm",
			s.Kind, truncate(s.ID, 26), s.FillMs, s.DeviceMs, s.Underruns, s.HWUnderruns, s.Resets, s.PPM)
		txt := canvas.NewText(line, win98.Text())
		txt.TextSize = 11
		var right fyne.CanvasObject
		if s.Kind == "out" {
			id := s.ID
			right = win98.NewButton("Reconnect", func() { h.eng.ReconnectOutput(id) })
		} else if s.ID == "mic" || s.ID == "monitor" {
			id := s.ID
			right = win98.NewButton("Reconnect", func() { h.eng.ReconnectInput(id) })
		}
		h.healthBox.Add(container.NewBorder(nil, nil, container.NewCenter(led), right, txt))
	}
	h.healthBox.Refresh()
}

func shortName(full string) string {
	if i := strings.IndexByte(full, '('); i >= 0 {
		if j := strings.LastIndexByte(full, ')'); j > i {
			return strings.TrimSpace(full[i+1 : j])
		}
	}
	return full
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-1] + "~"
}
