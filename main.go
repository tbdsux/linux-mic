// Linux Mic keeps a USB microphone usable for Discord on Linux: it puts the
// volume back when something turns it down, unmutes it, keeps it the
// default input, follows it through USB disconnects, and can record through
// "Clear Mic", a PipeWire source with WebRTC noise suppression.
package main

import (
	"context"
	_ "embed"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

//go:embed resources/tray.png
var trayIcon []byte

func main() {
	// Two copies would fight over the volume: a second launch shows the
	// first one's window instead.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	ctl := NewController(settingsPath())
	a := newApp(ctl.Settings(), ctl.Update)
	a.recheck = ctl.Trigger
	a.usbFix.Set(usbFixInstalled())

	mygo.App.WhenReady(func() {
		atLogin := mygo.App.WasOpenedAtLogin()
		a.atLogin.Set(mygo.App.OpenAtLogin())
		a.setAtLogin = func(on bool) error { return mygo.App.SetOpenAtLogin(on) }

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Linux Mic",
			Width:     500,
			Height:    760,
			MinWidth:  420,
			MinHeight: 480,
			StateKey:  "main",
			Hidden:    true,
			Content:   ui.View(a.view),
		})

		// The controller's goroutines reach the window's signals through
		// Update, which runs on the main thread.
		ctl.OnStatus = func(st Status) { win.Update(func() { a.applyStatus(st) }) }
		ctl.OnSettings = func(st Settings) { win.Update(func() { a.applySettings(st) }) }
		ctl.OnLog = func(line string) { win.Update(func() { a.addLog(line) }) }
		ctl.OnLevel = a.levelCallback(win.Update)

		// Closing the window keeps the app in the tray, so it goes on
		// guarding the microphone while Discord runs.
		tray, err := mygo.NewTray(mygo.TrayOptions{
			ID:             "linux-mic",
			Icon:           trayIcon,
			IconIsTemplate: true,
			ToolTip:        "Linux Mic",
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: "Show Linux Mic", Click: func(*mygo.MenuItem, *mygo.Window) { win.Show() }},
				mygo.Separator(),
				{Label: "Quit", Role: mygo.RoleQuit},
			}),
		})
		if err != nil {
			log.Println("tray:", err)
		} else {
			tray.OnClick(win.Show)
			quitting := false
			mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
			win.OnClose(func(e *mygo.CloseEvent) {
				if !quitting {
					e.PreventDefault()
					win.Hide()
				}
			})
		}
		mygo.App.OnSecondInstance(func([]string, string) { win.Show() })
		// Opened at login, start in the tray, when there is one.
		if !atLogin || tray == nil {
			win.Show()
		}

		ctx, cancel := context.WithCancel(context.Background())
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
			cancel()
			ctl.Shutdown()
		})
		ctl.Start(ctx)

		// Quit cleanly when the session ends or the app is killed, so the
		// built-in filter's source doesn't stay behind, silent.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		go func() {
			<-sig
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
