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
	"github.com/0p3nMike/p1ped/internal/engine"
	"github.com/0p3nMike/p1ped/internal/win98"
)

// MixerScreen is the main view: outputs bar, bucket strips (with custom
// bucket management), and live app cards with per-app volume and mute.
type MixerScreen struct {
	cfg *config.Config
	eng *engine.Engine

	outBox     *fyne.Container
	bucketBox  *fyne.Container
	newName    *widget.Entry
	statusText *canvas.Text
	object     fyne.CanvasObject

	outSig    string
	bucketSig string
	appSig    string

	outMeters map[string]*win98.Meter
	outLEDs   map[string]*win98.LED
	busMeters map[string]*win98.Meter
	appMeters map[string]*win98.Meter
}

func NewMixerScreen(cfg *config.Config, eng *engine.Engine) *MixerScreen {
	m := &MixerScreen{
		cfg:       cfg,
		eng:       eng,
		outBox:    container.NewHBox(),
		bucketBox: container.NewHBox(),
		outMeters: map[string]*win98.Meter{},
		outLEDs:   map[string]*win98.LED{},
		busMeters: map[string]*win98.Meter{},
		appMeters: map[string]*win98.Meter{},
	}
	m.newName = widget.NewEntry()
	m.newName.SetPlaceHolder("New bucket name")
	addBtn := win98.NewButton("+ Bucket", func() {
		name := strings.TrimSpace(m.newName.Text)
		if name == "" {
			return
		}
		if _, err := m.cfg.AddBucket(name); err != nil {
			m.setStatus(err.Error())
			return
		}
		m.cfg.SaveQuiet()
		m.newName.SetText("")
		m.eng.ReloadConfig()
		m.forceRebuild()
	})
	m.statusText = canvas.NewText("", win98.Muted())
	m.statusText.TextSize = 11

	addRow := container.NewBorder(nil, nil, nil, addBtn, m.newName)
	topBar := win98.NewPanel(container.NewVBox(
		sectionTitle("Outputs"),
		container.NewHScroll(m.outBox),
	))
	bucketsArea := container.NewHScroll(m.bucketBox)
	m.object = container.NewBorder(
		container.NewVBox(topBar, addRow),
		m.statusText,
		nil, nil,
		bucketsArea,
	)
	m.Tick()
	return m
}

func (m *MixerScreen) Object() fyne.CanvasObject { return m.object }

func (m *MixerScreen) setStatus(s string) {
	m.statusText.Text = s
	m.statusText.Refresh()
}

func (m *MixerScreen) forceRebuild() {
	m.outSig, m.bucketSig, m.appSig = "", "", ""
	m.Tick()
}

// Tick refreshes meters at 10 Hz and rebuilds panels only when topology changes.
func (m *MixerScreen) Tick() {
	snap := m.eng.Snapshot()
	if snap == nil {
		return
	}
	osig := outputsSig(snap.Outputs)
	if osig != m.outSig {
		m.outSig = osig
		m.rebuildOutputs(snap.Outputs)
	}
	bsig := bucketsSig(snap.Buckets, snap.Outputs)
	asig := appsSig(snap.Apps)
	if bsig != m.bucketSig || asig != m.appSig {
		m.bucketSig, m.appSig = bsig, asig
		m.rebuildBuckets(snap)
	}
	for _, o := range snap.Outputs {
		if mt := m.outMeters[o.ID]; mt != nil {
			mt.Dim = o.Mute
			mt.Set(o.Level)
		}
		if led := m.outLEDs[o.ID]; led != nil {
			if o.Connected {
				led.Set(win98.LEDOn)
			} else {
				led.Set(win98.LEDOff)
			}
		}
	}
	for _, b := range snap.Buckets {
		if mt := m.busMeters[b.ID]; mt != nil {
			mt.Dim = b.Mute
			mt.Set(b.Level)
		}
	}
	for _, a := range snap.Apps {
		if mt := m.appMeters[a.Exe]; mt != nil {
			mt.Dim = a.Mute
			mt.Set(a.Peak)
		}
	}
}

func (m *MixerScreen) rebuildOutputs(outs []engine.OutputView) {
	m.outBox.Objects = nil
	m.outMeters = map[string]*win98.Meter{}
	m.outLEDs = map[string]*win98.LED{}
	if len(outs) == 0 {
		m.outBox.Add(canvas.NewText("No outputs configured (open Devices & Health to add one).", win98.Muted()))
		m.outBox.Refresh()
		return
	}
	for _, o := range outs {
		out := o
		led := win98.NewLED(win98.LEDOff)
		if out.Connected {
			led.Set(win98.LEDOn)
		}
		m.outLEDs[out.ID] = led
		mt := win98.NewHMeter()
		mt.Dim = out.Mute
		m.outMeters[out.ID] = mt

		lbl := out.Name
		if out.Stream {
			lbl += " [OBS]"
		}
		title := canvas.NewText(lbl, win98.Text())
		title.TextSize = 12
		dbLbl := canvas.NewText(fmt.Sprintf("%+.1f dB", out.Gain), win98.Muted())
		dbLbl.TextSize = 11

		fader := win98.NewFader(config.GainMin, config.GainMax, out.Gain)
		fader.OnChange = func(v float64) {
			dbLbl.Text = fmt.Sprintf("%+.1f dB", v)
			dbLbl.Refresh()
			m.cfg.Mutate(func(c *config.Config) {
				for i := range c.Outputs {
					if c.Outputs[i].ID == out.ID {
						c.Outputs[i].Gain = v
					}
				}
			})
			m.cfg.SaveQuiet()
			m.eng.ReloadConfig()
		}
		muteBtn := win98.NewButton("M", nil)
		muteBtn.SetActive(out.Mute)
		muteBtn.SetDanger(out.Mute)
		muteBtn.OnTapped = func() {
			next := !muteBtn.Active
			muteBtn.SetActive(next)
			muteBtn.SetDanger(next)
			m.cfg.Mutate(func(c *config.Config) {
				for i := range c.Outputs {
					if c.Outputs[i].ID == out.ID {
						c.Outputs[i].Mute = next
					}
				}
			})
			m.cfg.SaveQuiet()
			m.eng.ReloadConfig()
		}
		head := container.NewBorder(nil, nil, container.NewCenter(led), muteBtn, title)
		m.outBox.Add(win98.NewPanel(container.NewVBox(head, mt, container.NewBorder(nil, nil, nil, dbLbl, fader))))
	}
	m.outBox.Refresh()
}

func (m *MixerScreen) rebuildBuckets(snap *engine.Snapshot) {
	m.bucketBox.Objects = nil
	m.busMeters = map[string]*win98.Meter{}
	m.appMeters = map[string]*win98.Meter{}

	byBucket := map[string][]engine.AppView{}
	for _, a := range snap.Apps {
		byBucket[a.Bucket] = append(byBucket[a.Bucket], a)
	}

	for _, b := range snap.Buckets {
		bv := b
		mt := win98.NewHMeter()
		mt.Dim = bv.Mute
		m.busMeters[bv.ID] = mt

		title := canvas.NewText(strings.ToUpper(bv.Name), win98.Accent())
		title.TextSize = 13

		muteBtn := win98.NewButton("MUTE", nil)
		muteBtn.SetActive(bv.Mute)
		muteBtn.SetDanger(bv.Mute)
		muteBtn.OnTapped = func() {
			next := !muteBtn.Active
			muteBtn.SetActive(next)
			muteBtn.SetDanger(next)
			m.cfg.Mutate(func(c *config.Config) {
				for _, cb := range c.Buckets {
					if cb.ID == bv.ID {
						cb.Mute = next
					}
				}
			})
			m.cfg.SaveQuiet()
			m.eng.ReloadConfig()
		}

		linkBtn := win98.NewButton("LINK", nil)
		linkBtn.SetActive(bv.Linked)
		linkBtn.OnTapped = func() {
			next := !bv.Linked
			m.cfg.Mutate(func(c *config.Config) {
				for _, cb := range c.Buckets {
					if cb.ID == bv.ID {
						cb.Linked = next
					}
				}
			})
			m.cfg.SaveQuiet()
			m.eng.ReloadConfig()
			m.forceRebuild()
		}

		hdrRight := container.NewHBox(linkBtn, muteBtn)
		if !bv.IsDefault {
			delBtn := win98.NewButton("X", func() {
				if err := m.cfg.RemoveBucket(bv.ID); err != nil {
					m.setStatus(err.Error())
					return
				}
				m.cfg.SaveQuiet()
				m.eng.ReloadConfig()
				m.forceRebuild()
			})
			hdrRight.Add(delBtn)
		}

		col := container.NewVBox(
			container.NewBorder(nil, nil, nil, hdrRight, title),
			mt,
		)

		if bv.Linked {
			dbLbl := canvas.NewText(fmt.Sprintf("%+.1f dB", bv.Gain), win98.Muted())
			dbLbl.TextSize = 11
			fader := win98.NewFader(config.GainMin, config.GainMax, bv.Gain)
			fader.OnChange = func(v float64) {
				dbLbl.Text = fmt.Sprintf("%+.1f dB", v)
				dbLbl.Refresh()
				m.cfg.Mutate(func(c *config.Config) {
					for _, cb := range c.Buckets {
						if cb.ID == bv.ID {
							cb.Gain = v
						}
					}
				})
				m.cfg.SaveQuiet()
				m.eng.ReloadConfig()
			}
			col.Add(container.NewBorder(nil, nil, nil, dbLbl, fader))
		}

		// Per-output route gates (and independent send faders when unlinked).
		for _, o := range snap.Outputs {
			out := o
			st := bv.Sends[out.ID]
			on, gain := true, 0.0
			if st != nil {
				on, gain = st.On, st.Gain
			}
			gate := win98.NewButton(out.Name, nil)
			gate.SetActive(on)
			gate.OnTapped = func() {
				next := !gate.Active
				gate.SetActive(next)
				m.cfg.Mutate(func(c *config.Config) {
					for _, cb := range c.Buckets {
						if cb.ID == bv.ID {
							if cb.Sends[out.ID] == nil {
								cb.Sends[out.ID] = &config.SendState{On: next, Gain: gain}
							} else {
								cb.Sends[out.ID].On = next
							}
						}
					}
				})
				m.cfg.SaveQuiet()
				m.eng.ReloadConfig()
			}
			if bv.Linked {
				col.Add(gate)
			} else {
				dbLbl := canvas.NewText(fmt.Sprintf("%+.1f", gain), win98.Muted())
				dbLbl.TextSize = 11
				sf := win98.NewFader(config.GainMin, config.GainMax, gain)
				sf.OnChange = func(v float64) {
					dbLbl.Text = fmt.Sprintf("%+.1f", v)
					dbLbl.Refresh()
					m.cfg.Mutate(func(c *config.Config) {
						for _, cb := range c.Buckets {
							if cb.ID == bv.ID {
								if cb.Sends[out.ID] == nil {
									cb.Sends[out.ID] = &config.SendState{On: true, Gain: v}
								} else {
									cb.Sends[out.ID].Gain = v
								}
							}
						}
					})
					m.cfg.SaveQuiet()
					m.eng.ReloadConfig()
				}
				col.Add(container.NewBorder(nil, nil, gate, dbLbl, sf))
			}
		}

		col.Add(widget.NewSeparator())
		appsIn := byBucket[bv.ID]
		if len(appsIn) == 0 {
			empty := canvas.NewText("No active apps", win98.Muted())
			empty.TextSize = 11
			col.Add(empty)
		}
		for _, a := range appsIn {
			col.Add(m.appCard(a, snap.Buckets))
		}
		m.bucketBox.Add(win98.NewPanel(container.NewVScroll(col)))
	}
	m.bucketBox.Refresh()
}

func (m *MixerScreen) appCard(a engine.AppView, allBuckets []engine.BucketView) fyne.CanvasObject {
	app := a
	name := canvas.NewText(app.Label, win98.Text())
	name.TextSize = 12
	am := win98.NewHMeter()
	am.Dim = app.Mute
	m.appMeters[app.Exe] = am

	muteBtn := win98.NewButton("M", nil)
	muteBtn.SetActive(app.Mute)
	muteBtn.SetDanger(app.Mute)
	dbLbl := canvas.NewText(fmt.Sprintf("%+.0f dB", app.Gain), win98.Muted())
	dbLbl.TextSize = 10

	fader := win98.NewFader(config.GainMin, config.GainMax, app.Gain)
	fader.OnChange = func(v float64) {
		dbLbl.Text = fmt.Sprintf("%+.0f dB", v)
		dbLbl.Refresh()
		m.eng.SetAppMix(app.Exe, v, muteBtn.Active)
	}
	muteBtn.OnTapped = func() {
		next := !muteBtn.Active
		muteBtn.SetActive(next)
		muteBtn.SetDanger(next)
		m.eng.SetAppMix(app.Exe, fader.Value, next)
	}

	chips := container.NewHBox()
	for _, b := range allBuckets {
		if b.ID == app.Bucket {
			continue
		}
		bid, bname := b.ID, b.Name
		chips.Add(win98.NewButton("-> "+bname, func() {
			if err := m.eng.SetAppBucket(app.Exe, bid); err != nil {
				m.setStatus(err.Error())
				return
			}
			m.forceRebuild()
		}))
	}

	box := container.NewVBox(
		container.NewBorder(nil, nil, nil, muteBtn, name),
		am,
		container.NewBorder(nil, nil, nil, dbLbl, fader),
	)
	if app.Direct {
		warn := canvas.NewText("playing direct: "+app.Device, win98.Warn())
		warn.TextSize = 10
		box.Add(warn)
	} else if app.Rule == "" && app.Guess != "" {
		g := canvas.NewText("auto: "+app.GuessWhy, win98.Muted())
		g.TextSize = 10
		box.Add(g)
	}
	if len(chips.Objects) > 0 {
		box.Add(chips)
	}
	return win98.NewWell(box)
}

func sectionTitle(s string) *canvas.Text {
	t := canvas.NewText(strings.ToUpper(s), win98.Accent())
	t.TextSize = 12
	return t
}

func outputsSig(outs []engine.OutputView) string {
	var b strings.Builder
	for _, o := range outs {
		fmt.Fprintf(&b, "%s:%s:%v;", o.ID, o.Name, o.Stream)
	}
	return b.String()
}

func bucketsSig(bs []engine.BucketView, outs []engine.OutputView) string {
	var b strings.Builder
	for _, x := range bs {
		fmt.Fprintf(&b, "%s:%s:%v:%v;", x.ID, x.Name, x.Linked, x.IsDefault)
	}
	b.WriteString("|")
	b.WriteString(outputsSig(outs))
	return b.String()
}

func appsSig(as []engine.AppView) string {
	var b strings.Builder
	for _, a := range as {
		fmt.Fprintf(&b, "%s:%s:%s:%s:%v;", a.Exe, a.Bucket, a.Rule, a.Guess, a.Direct)
	}
	return b.String()
}
