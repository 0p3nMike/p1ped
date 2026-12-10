//go:build windows

package ui

import (
	"os/exec"
	"path/filepath"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/engine"
	"github.com/0p3nMike/p1ped/internal/win98"
)

// Version is stamped at build time via -ldflags -X.
var Version = "v1.0.0-dev"

// NewSettingsScreen builds the Settings tab.
func NewSettingsScreen(app fyne.App, cfg *config.Config, eng *engine.Engine, onRerunWizard func()) fyne.CanvasObject {
	_, _, _, curAuto := cfg.Snapshot()
	autoChk := widget.NewCheck("Auto-sort apps into Game / Chat / Media", func(on bool) {
		cfg.Mutate(func(c *config.Config) { c.AutoSort = on })
		cfg.SaveQuiet()
	})
	autoChk.SetChecked(curAuto)

	themeBtn := win98.NewButton("Switch to Light Theme", nil)
	updateThemeLbl := func() {
		if win98.IsDark() {
			themeBtn.SetText("Switch to Light Theme")
		} else {
			themeBtn.SetText("Switch to Dark Theme")
		}
	}
	updateThemeLbl()
	themeBtn.OnTapped = func() {
		nextDark := !win98.IsDark()
		win98.SetDark(nextDark)
		cfg.Mutate(func(c *config.Config) {
			if nextDark {
				c.Theme = "dark"
			} else {
				c.Theme = "light"
			}
		})
		cfg.SaveQuiet()
		app.Settings().SetTheme(win98.Theme{})
		updateThemeLbl()
	}

	openCfgBtn := win98.NewButton("Open Config Folder", func() {
		if p, err := config.Path(); err == nil {
			_ = exec.Command("explorer.exe", filepath.Dir(p)).Start()
		}
	})

	wizBtn := win98.NewButton("Re-run Setup Wizard", func() {
		if onRerunWizard != nil {
			onRerunWizard()
		}
	})

	ver := canvas.NewText("p1ped "+Version+" (GPLv3)", win98.Muted())
	ver.TextSize = 11

	return container.NewVScroll(container.NewVBox(
		win98.NewPanel(container.NewVBox(
			sectionTitle("General"),
			autoChk,
			container.NewHBox(themeBtn, openCfgBtn, wizBtn),
		)),
		win98.NewPanel(container.NewVBox(
			sectionTitle("About"),
			ver,
		)),
	))
}
