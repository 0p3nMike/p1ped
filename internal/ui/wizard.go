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

// NewWizard builds the first-run native setup wizard:
// 1. Pick a silent Sink (apps play here; p1ped captures them per process).
// 2. Check every headphone/speaker output you want to hear.
// 3. Optionally pick a muted output for OBS Stream capture.
func NewWizard(cfg *config.Config, eng *engine.Engine, onDone func()) fyne.CanvasObject {
	devs, _ := coreaudio.Devices()
	names := make([]string, 0, len(devs))
	suggestedSink := ""
	for _, d := range devs {
		names = append(names, d.Full)
		low := strings.ToLower(d.Full)
		if suggestedSink == "" && (strings.Contains(low, "steam streaming speakers") ||
			strings.Contains(low, "cable input") ||
			strings.Contains(low, "nvidia high definition") ||
			strings.Contains(low, "amd high definition")) {
			suggestedSink = d.Full
		}
	}
	if suggestedSink == "" && len(names) > 0 {
		suggestedSink = names[0]
	}

	status := canvas.NewText("", win98.Muted())
	status.TextSize = 11

	sinkPick := widget.NewSelect(names, nil)
	if suggestedSink != "" {
		sinkPick.SetSelected(suggestedSink)
	}

	outChecks := map[string]*widget.Check{}
	outBox := container.NewVBox()
	for _, d := range devs {
		name := d.Full
		chk := widget.NewCheck(name, nil)
		low := strings.ToLower(name)
		if name != suggestedSink && !strings.Contains(low, "steam streaming") && !strings.Contains(low, "cable") && !strings.Contains(low, "nvidia") {
			chk.SetChecked(true)
		}
		outChecks[name] = chk
		outBox.Add(chk)
	}

	streamOpts := append([]string{"(None)"}, names...)
	streamPick := widget.NewSelect(streamOpts, nil)
	streamPick.SetSelected("(None)")

	finishBtn := win98.NewButton("Finish Setup", func() {
		sink := sinkPick.Selected
		if sink == "" {
			status.Text = "Select a sink device first."
			status.Refresh()
			return
		}
		var outs []config.Output
		idx := 1
		for _, d := range devs {
			if c := outChecks[d.Full]; c != nil && c.Checked {
				if d.Full == sink {
					continue
				}
				outs = append(outs, config.Output{
					ID:     fmt.Sprintf("out-%d", idx),
					Name:   shortName(d.Full),
					Device: d.Full,
				})
				idx++
			}
		}
		if st := streamPick.Selected; st != "" && st != "(None)" && st != sink {
			outs = append(outs, config.Output{
				ID:     "stream",
				Name:   "Stream",
				Device: st,
				Stream: true,
			})
		}
		if len(outs) == 0 {
			status.Text = "Select at least one playback output (headset or speakers)."
			status.Refresh()
			return
		}
		cfg.Mutate(func(c *config.Config) {
			c.Sink = sink
			c.SetupDone = true
		})
		cfg.SetOutputs(outs)
		if err := cfg.Save(); err != nil {
			status.Text = err.Error()
			status.Refresh()
			return
		}
		_ = eng.ApplySinkAsDefault()
		eng.ReloadConfig()
		if onDone != nil {
			onDone()
		}
	})

	step1 := win98.NewPanel(container.NewVBox(
		sectionTitle("1. Silent Sink (Windows Default)"),
		canvas.NewText("Apps play into this device; p1ped captures each app by process and mixes to your outputs.", win98.Muted()),
		canvas.NewText("Use an unused monitor HDMI output, Steam Streaming Speakers, or free VB-CABLE.", win98.Muted()),
		sinkPick,
	))
	step2 := win98.NewPanel(container.NewVBox(
		sectionTitle("2. Headphones and Speakers"),
		outBox,
	))
	step3 := win98.NewPanel(container.NewVBox(
		sectionTitle("3. Stream Feed for OBS (Optional)"),
		canvas.NewText("p1ped mutes this output so OBS captures it cleanly via Audio Output Capture.", win98.Muted()),
		streamPick,
	))

	return container.NewBorder(
		nil,
		container.NewBorder(nil, nil, nil, finishBtn, status),
		nil, nil,
		container.NewVScroll(container.NewVBox(step1, step2, step3)),
	)
}
