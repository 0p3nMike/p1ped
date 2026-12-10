//go:build windows

// Command p1ped is a standalone native Windows audio mixer built on WASAPI
// per-process loopback and shared-mode multi-device rendering.
package main

import (
	"log"
	"os"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"

	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/engine"
	"github.com/0p3nMike/p1ped/internal/ui"
	"github.com/0p3nMike/p1ped/internal/win98"
)

func main() {
	attachLogFile()
	defer logPanic()

	if !claimSingleInstance() {
		log.Println("p1ped: another instance is already running; exiting")
		return
	}

	startHidden := false
	for _, arg := range os.Args[1:] {
		if arg == "--tray" {
			startHidden = true
		}
	}

	cfg := config.Load()
	eng := engine.New(cfg)
	defer eng.Close()

	a := app.NewWithID("io.github.0p3nMike.p1ped")
	win98.SetDark(cfg.Theme != "light")
	a.Settings().SetTheme(win98.Theme{})

	win := a.NewWindow("p1ped")
	win.Resize(fyne.NewSize(920, 560))

	if desk, ok := a.(desktop.App); ok {
		menu := fyne.NewMenu("p1ped",
			fyne.NewMenuItem("Show p1ped", func() {
				win.Show()
				win.RequestFocus()
			}),
			fyne.NewMenuItemSeparator(),
			fyne.NewMenuItem("Quit", func() {
				eng.Close()
				a.Quit()
			}),
		)
		desk.SetSystemTrayMenu(menu)
	}
	win.SetCloseIntercept(func() { win.Hide() })

	root := container.NewStack()
	win.SetContent(root)

	stopTick := make(chan struct{})
	defer close(stopTick)

	var showMain func()
	var showWizard func()

	showMain = func() {
		eng.Start()
		mixerTab := ui.NewMixerScreen(cfg, eng)
		micTab := ui.NewMicScreen(cfg, eng)
		healthTab := ui.NewHealthScreen(cfg, eng)
		settingsTab := ui.NewSettingsScreen(a, cfg, eng, showWizard)

		tabs := container.NewAppTabs(
			container.NewTabItem("Mixer", mixerTab.Object()),
			container.NewTabItem("Mic & Monitor", micTab.Object()),
			container.NewTabItem("Devices & Health", healthTab.Object()),
			container.NewTabItem("Settings", settingsTab),
		)
		root.Objects = []fyne.CanvasObject{tabs}
		root.Refresh()

		go func() {
			fast := time.NewTicker(100 * time.Millisecond)
			slow := time.NewTicker(time.Second)
			defer fast.Stop()
			defer slow.Stop()
			for {
				select {
				case <-stopTick:
					return
				case <-fast.C:
					fyne.Do(func() {
						switch tabs.SelectedIndex() {
						case 0:
							mixerTab.Tick()
						case 1:
							micTab.Tick()
						}
					})
				case <-slow.C:
					fyne.Do(func() {
						if tabs.SelectedIndex() == 2 {
							healthTab.Tick()
						}
					})
				}
			}
		}()
	}

	showWizard = func() {
		wiz := ui.NewWizard(cfg, eng, showMain)
		root.Objects = []fyne.CanvasObject{wiz}
		root.Refresh()
	}

	if cfg.SetupDone && len(cfg.Outputs) > 0 {
		showMain()
		if startHidden {
			go func() {
				time.Sleep(150 * time.Millisecond)
				fyne.Do(func() { win.Hide() })
			}()
		}
	} else {
		showWizard()
	}

	win.ShowAndRun()
}
