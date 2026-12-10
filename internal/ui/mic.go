//go:build windows

package ui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/coreaudio"
	"github.com/0p3nMike/p1ped/internal/engine"
	"github.com/0p3nMike/p1ped/internal/win98"
)

// MicScreen manages the optional Microphone DSP chain and Monitor (aux) input.
type MicScreen struct {
	cfg *config.Config
	eng *engine.Engine

	micMeter  *win98.Meter
	micLED    *win98.LED
	monMeter  *win98.Meter
	monLED    *win98.LED
	micRoutes *fyne.Container
	monRoutes *fyne.Container
	routeSig  string
	object    fyne.CanvasObject
}

func NewMicScreen(cfg *config.Config, eng *engine.Engine) *MicScreen {
	s := &MicScreen{
		cfg:       cfg,
		eng:       eng,
		micMeter:  win98.NewHMeter(),
		micLED:    win98.NewLED(win98.LEDIdle),
		monMeter:  win98.NewHMeter(),
		monLED:    win98.NewLED(win98.LEDIdle),
		micRoutes: container.NewHBox(),
		monRoutes: container.NewHBox(),
	}

	caps, _ := coreaudio.CaptureDevices()
	opts := []string{"(None)"}
	for _, d := range caps {
		opts = append(opts, d.Full)
	}

	var curMicDev, curMonDev string
	var ms config.MicSettings
	var monGain float64
	var monMute bool
	cfg.Mutate(func(c *config.Config) {
		curMicDev = c.Mic.Device
		ms = c.Mic.Settings
		curMonDev = c.Monitor.Device
		monGain = c.Monitor.Gain
		monMute = c.Monitor.Mute
	})

	micPick := widget.NewSelect(opts, func(v string) {
		if v == "(None)" {
			v = ""
		}
		cfg.Mutate(func(c *config.Config) { c.Mic.Device = v })
		cfg.SaveQuiet()
		eng.ReloadConfig()
	})
	if curMicDev == "" {
		micPick.SetSelected("(None)")
	} else {
		micPick.SetSelected(curMicDev)
	}

	knobRow := func(label string, minV, maxV, val, step float64, unit string, set func(float64)) fyne.CanvasObject {
		l := canvas.NewText(label, win98.Text())
		l.TextSize = 11
		vl := canvas.NewText(fmt.Sprintf("%.1f%s", val, unit), win98.Muted())
		vl.TextSize = 11
		f := win98.NewFader(minV, maxV, val)
		f.Step = step
		f.OnChange = func(v float64) {
			vl.Text = fmt.Sprintf("%.1f%s", v, unit)
			vl.Refresh()
			set(v)
			cfg.SaveQuiet()
			eng.ReloadConfig()
		}
		return container.NewBorder(nil, nil, l, vl, f)
	}

	micMute := win98.NewButton("MUTE MIC", nil)
	micMute.SetActive(ms.Mute)
	micMute.SetDanger(ms.Mute)
	micMute.OnTapped = func() {
		next := !micMute.Active
		micMute.SetActive(next)
		micMute.SetDanger(next)
		cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Mute = next })
		cfg.SaveQuiet()
		eng.ReloadConfig()
	}

	eqOn := win98.NewButton("EQ", nil)
	eqOn.SetActive(ms.EQOn)
	eqOn.OnTapped = func() {
		next := !eqOn.Active
		eqOn.SetActive(next)
		cfg.Mutate(func(c *config.Config) { c.Mic.Settings.EQOn = next })
		cfg.SaveQuiet()
		eng.ReloadConfig()
	}

	micPanel := win98.NewPanel(container.NewVBox(
		container.NewBorder(nil, nil, container.NewCenter(s.micLED), container.NewHBox(eqOn, micMute), sectionTitle("Microphone")),
		micPick,
		s.micMeter,
		knobRow("Gain    ", config.GainMin, config.GainMax, ms.Gain, 0.5, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Gain = v }) }),
		knobRow("Gate    ", 0, 10, ms.Gate, 0.2, "", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Gate = v }) }),
		knobRow("Comp    ", 0, 10, ms.Comp, 0.2, "", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Comp = v }) }),
		knobRow("Denoise ", 0, 10, ms.Denoiser, 0.2, "", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Denoiser = v }) }),
		knobRow("EQ Bass ", -12, 12, ms.EQBass, 0.5, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.EQBass = v }) }),
		knobRow("EQ Mid  ", -12, 12, ms.EQMid, 0.5, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.EQMid = v }) }),
		knobRow("EQ High ", -12, 12, ms.EQHigh, 0.5, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.EQHigh = v }) }),
		knobRow("Limiter ", -40, 12, ms.Limit, 1, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Mic.Settings.Limit = v }) }),
		canvas.NewText("Send mic to outputs:", win98.Muted()),
		s.micRoutes,
	))

	monPick := widget.NewSelect(opts, func(v string) {
		if v == "(None)" {
			v = ""
		}
		cfg.Mutate(func(c *config.Config) { c.Monitor.Device = v })
		cfg.SaveQuiet()
		eng.ReloadConfig()
	})
	if curMonDev == "" {
		monPick.SetSelected("(None)")
	} else {
		monPick.SetSelected(curMonDev)
	}
	monMuteBtn := win98.NewButton("MUTE", nil)
	monMuteBtn.SetActive(monMute)
	monMuteBtn.SetDanger(monMute)
	monMuteBtn.OnTapped = func() {
		next := !monMuteBtn.Active
		monMuteBtn.SetActive(next)
		monMuteBtn.SetDanger(next)
		cfg.Mutate(func(c *config.Config) { c.Monitor.Mute = next })
		cfg.SaveQuiet()
		eng.ReloadConfig()
	}

	monPanel := win98.NewPanel(container.NewVBox(
		container.NewBorder(nil, nil, container.NewCenter(s.monLED), monMuteBtn, sectionTitle("Monitor Input (Aux)")),
		monPick,
		s.monMeter,
		knobRow("Gain    ", config.GainMin, config.GainMax, monGain, 0.5, " dB", func(v float64) { cfg.Mutate(func(c *config.Config) { c.Monitor.Gain = v }) }),
		canvas.NewText("Send monitor input to outputs:", win98.Muted()),
		s.monRoutes,
	))

	s.object = container.NewVScroll(container.NewVBox(micPanel, monPanel))
	s.Tick()
	return s
}

func (s *MicScreen) Object() fyne.CanvasObject { return s.object }

func (s *MicScreen) Tick() {
	snap := s.eng.Snapshot()
	if snap == nil {
		return
	}
	s.micMeter.Set(snap.MicLevel)
	s.monMeter.Set(snap.MonLevel)
	if snap.MicConnected {
		s.micLED.Set(win98.LEDOn)
	} else {
		s.micLED.Set(win98.LEDIdle)
	}
	if snap.MonConnected {
		s.monLED.Set(win98.LEDOn)
	} else {
		s.monLED.Set(win98.LEDIdle)
	}

	sig := outputsSig(snap.Outputs)
	if sig != s.routeSig {
		s.routeSig = sig
		s.rebuildRoutes(snap.Outputs)
	}
}

func (s *MicScreen) rebuildRoutes(outs []engine.OutputView) {
	s.micRoutes.Objects = nil
	s.monRoutes.Objects = nil
	var micR, monR map[string]bool
	s.cfg.Mutate(func(c *config.Config) {
		micR = map[string]bool{}
		for k, v := range c.Mic.Routes {
			micR[k] = v
		}
		monR = map[string]bool{}
		for k, v := range c.Monitor.Routes {
			monR[k] = v
		}
	})
	for _, o := range outs {
		out := o
		mb := win98.NewButton(out.Name, nil)
		mb.SetActive(micR[out.ID])
		mb.OnTapped = func() {
			next := !mb.Active
			mb.SetActive(next)
			s.cfg.Mutate(func(c *config.Config) { c.Mic.Routes[out.ID] = next })
			s.cfg.SaveQuiet()
			s.eng.ReloadConfig()
		}
		s.micRoutes.Add(mb)

		ab := win98.NewButton(out.Name, nil)
		ab.SetActive(monR[out.ID])
		ab.OnTapped = func() {
			next := !ab.Active
			ab.SetActive(next)
			s.cfg.Mutate(func(c *config.Config) { c.Monitor.Routes[out.ID] = next })
			s.cfg.SaveQuiet()
			s.eng.ReloadConfig()
		}
		s.monRoutes.Add(ab)
	}
	s.micRoutes.Refresh()
	s.monRoutes.Refresh()
}
