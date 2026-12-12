package main

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/tbdsux/linux-mic/internal/meter"
)

// app is the window's state, in signals.
type app struct {
	update     func(Settings) // sends the user's settings to the controller
	setAtLogin func(bool) error
	mic        string // MicCard etc. are kept by the controller
	card       string

	// Settings the user edits.
	selMic    *ui.Signal[string]
	volume    *ui.Signal[float64]
	lock      *ui.Signal[bool]
	clarity   *ui.Signal[bool]
	autoLevel *ui.Signal[bool]
	atLogin   *ui.Signal[bool]
	usbFix    *ui.Signal[bool]
	usbBusy   *ui.Signal[bool]

	// What the controller saw.
	mics     *ui.Signal[[]string]
	micNames *ui.Signal[map[string]string] // node name → description
	present  *ui.Signal[bool]
	known    *ui.Signal[bool] // a status has arrived
	sysVol   *ui.Signal[int]
	clearMic *ui.Signal[bool]
	drops    *ui.Signal[int]
	errText  *ui.Signal[string]
	logLines *ui.Signal[[]logLine]
	logSeq   int

	// The level meter.
	level  *ui.Signal[float64] // 0…1 of the meter's range, decaying
	holdDB *ui.Signal[int]     // loudest peak of the last 4 s, in dBFS
	levels levelTracker
}

func newApp(st Settings, update func(Settings)) *app {
	a := &app{
		update:     update,
		setAtLogin: func(bool) error { return nil },
		selMic:     ui.NewSignal(st.Mic),
		volume:     ui.NewSignal(float64(st.Volume)),
		lock:       ui.NewSignal(st.Lock),
		clarity:    ui.NewSignal(st.Clarity),
		autoLevel:  ui.NewSignal(st.AutoLevel),
		atLogin:    ui.NewSignal(false),
		usbFix:     ui.NewSignal(false),
		usbBusy:    ui.NewSignal(false),
		mics:       ui.NewSignalFunc([]string(nil), slices.Equal[[]string]),
		micNames:   ui.NewSignalFunc(map[string]string{}, maps.Equal[map[string]string]),
		present:    ui.NewSignal(false),
		known:      ui.NewSignal(false),
		sysVol:     ui.NewSignal(0),
		clearMic:   ui.NewSignal(false),
		drops:      ui.NewSignal(0),
		errText:    ui.NewSignal(""),
		logLines:   ui.NewSignalFunc([]logLine(nil), slices.Equal[[]logLine]),
		level:      ui.NewSignal(0.0),
		holdDB:     ui.NewSignal(int(meter.Floor)),
	}
	a.mic, a.card = st.Mic, st.MicCard
	return a
}

// settings reads the settings the window shows, following them.
func (a *app) settings() Settings {
	st := Settings{
		Mic:       a.selMic.Get(),
		Volume:    int(math.Round(a.volume.Get())),
		Lock:      a.lock.Get(),
		Clarity:   a.clarity.Get(),
		AutoLevel: a.autoLevel.Get(),
	}
	if st.Mic == a.mic {
		st.MicCard = a.card
	}
	return st
}

func (a *app) applyStatus(st Status) {
	names := make([]string, 0, len(st.Mics))
	descs := maps.Clone(a.micNames.Peek())
	for _, m := range st.Mics {
		names = append(names, m.Name)
		descs[m.Name] = m.Description
	}
	a.micNames.Set(descs)
	// The chosen microphone stays in the list while it is unplugged.
	if st.Mic != "" && !slices.Contains(names, st.Mic) {
		names = append(names, st.Mic)
	}
	a.mics.Set(names)
	a.known.Set(true)
	a.present.Set(st.Present)
	a.sysVol.Set(st.Volume)
	a.clearMic.Set(st.ClearMic)
	a.drops.Set(st.Drops)
	a.errText.Set(st.Err)
}

// applySettings shows what the controller filled in: the microphone it
// found, the volume it read.
func (a *app) applySettings(st Settings) {
	a.mic, a.card = st.Mic, st.MicCard
	a.selMic.Set(st.Mic)
	if a.volume.Peek() == 0 {
		a.volume.Set(float64(st.Volume))
	}
}

// logLine is a line of the activity log; ID keeps its row.
type logLine struct {
	ID   int
	Text string
}

func (a *app) addLog(text string) {
	a.logSeq++
	lines := append([]logLine{{a.logSeq, text}}, a.logLines.Peek()...)
	if len(lines) > 8 {
		lines = lines[:8]
	}
	a.logLines.Set(lines)
}

func (a *app) micName(name string) string {
	if d, ok := a.micNames.Get()[name]; ok {
		return d
	}
	if name == "" {
		return "No microphone"
	}
	return name
}

// levelTracker smooths the meter's levels on the meter's goroutine, so the
// window only hears of changes it shows.
type levelTracker struct {
	mu      sync.Mutex
	shown   float64
	history [80]float64 // peaks of the last 4 s
	n       int
}

const meterRange = -meter.Floor // dB shown by the meter: −60…0

// levelCallback returns the meter's callback, which runs on the meter's
// goroutine and sets the meter's signals through post, on the main thread.
func (a *app) levelCallback(post func(func())) func(meter.Level) {
	t := &a.levels
	return func(l meter.Level) {
		t.mu.Lock()
		// Fall back slowly (about 30 dB a second) so the bar is readable.
		t.shown = max(l.PeakDB, t.shown-1.5)
		t.history[t.n%len(t.history)] = l.PeakDB
		t.n++
		hold := meter.Floor
		for _, v := range t.history {
			hold = max(hold, v)
		}
		shown := (t.shown + meterRange) / meterRange
		t.mu.Unlock()
		db := int(math.Round(hold))
		post(func() {
			a.level.Set(shown)
			a.holdDB.Set(db)
		})
	}
}

// levelAdvice says what the loudest recent peak means for a voice call.
func levelAdvice(db int) (string, s.Color) {
	switch {
	case db <= -55:
		return "No sound. Say something, and check the mic's mute button and cable.", s.Palette.TextMuted
	case db < -30:
		return "Quiet. If you're talking, raise the volume or move closer.", s.Palette.Danger
	case db < -18:
		return "A little quiet while talking: speak up or nudge the volume.", s.Palette.Warning
	case db < -2:
		return "Good level.", s.Palette.Success
	default:
		return "Too loud, it clips: lower the volume.", s.Palette.Danger
	}
}

var (
	page    = s.Of(s.Width(s.Fill), s.Padding(20), s.Gap(14))
	title   = s.Of(s.FontSize(24), s.FontWeight(s.Bold))
	card    = s.Of(s.Width(s.Fill), s.Padding(16), s.Gap(10), s.Radius(12), s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border))
	heading = s.Of(s.FontSize(15), s.FontWeight(s.Bold))
	muted   = s.Of(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
	row     = s.Of(s.Width(s.Fill), s.Gap(12), s.Align(s.Center))
	grow    = s.Grow(1)
)

// view makes the window's interface. It runs once, as the window opens.
func (a *app) view() {
	// Every change of a setting goes to the controller.
	ui.Watch(a.settings, func(st, _ Settings) { a.update(st) })

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(page).Children(func() {
			a.header()
			a.micCard()
			a.volumeCard()
			a.clarityCard()
			a.fixesCard()
			a.discordCard()
			a.logCard()
		})
	})
}

func (a *app) header() {
	ui.Column().Style(s.Gap(4)).Children(func() {
		ui.Text("Linux Mic").Style(title)
		ui.Text(func() string {
			switch {
			case a.errText.Get() != "":
				return a.errText.Get()
			case !a.known.Get():
				return "Looking for your microphone…"
			case a.selMic.Get() == "":
				return "No microphone found. Plug one in."
			case !a.present.Get():
				return "● " + a.micName(a.selMic.Get()) + " is disconnected — waiting for it"
			}
			msg := "● " + a.micName(a.selMic.Get()) + " is connected"
			if n := a.drops.Get(); n > 0 {
				msg += fmt.Sprintf(" (dropped %d× since the app started)", n)
			}
			return msg
		}).Style(s.FontSize(13), s.Dynamic(func() s.Attr {
			if a.errText.Get() != "" || (a.known.Get() && !a.present.Get()) {
				return s.TextColor(s.Palette.Danger)
			}
			return s.TextColor(s.Palette.Success)
		}))
	})
}

func (a *app) micCard() {
	ui.Column().Style(card).Children(func() {
		ui.Text("Microphone").Style(heading)
		ui.SelectNamed(a.selMic, a.mics, a.micName).Label("Microphone").Style(s.Width(s.Fill))
		ui.Meter(a.level, 0, 1, &ui.MeterLevels{Warning: (meterRange - 12) / meterRange, Critical: (meterRange - 3) / meterRange}).
			Label("Input level").Style(s.Width(s.Fill), s.Height(12), s.Radius(6))
		ui.Row().Style(row).Children(func() {
			ui.Text(func() string {
				advice, _ := levelAdvice(a.holdDB.Get())
				return advice
			}).Style(s.FontSize(13), grow, s.Dynamic(func() s.Attr {
				_, color := levelAdvice(a.holdDB.Get())
				return s.TextColor(color)
			}))
			ui.Textf("peak %d dB", a.holdDB).Style(muted)
		})
		ui.Text(func() string {
			if a.clearMic.Get() {
				return "Showing what Discord hears: Clear Mic, after noise suppression. Talk normally; aim for peaks between −18 and −3 dB."
			}
			return "Talk normally; aim for peaks between −18 and −3 dB."
		}).Style(muted)
	})
}

func (a *app) volumeCard() {
	agc := func() bool { return a.clarity.Get() && a.autoLevel.Get() }
	ui.Column().Style(card).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Text("Volume").Style(heading, grow)
			ui.Text(func() string {
				if agc() {
					return fmt.Sprintf("auto: %d%%", a.sysVol.Get())
				}
				return fmt.Sprintf("%.0f%%", a.volume.Get())
			}).Style(s.FontWeight(s.Bold))
		})
		ui.StepSlider(a.volume, 10, 200, 1).Label("Volume").Style(s.Width(s.Fill)).Disabled(agc)
		ui.Text(func() string {
			if agc() {
				return "Auto level is on: WebRTC sets the volume as you speak."
			}
			msg := "100% is the mic's own gain. Above it is a software boost, which raises the hiss too: move closer first if you can."
			if v := a.sysVol.Get(); a.present.Get() && v != int(math.Round(a.volume.Get())) {
				msg = fmt.Sprintf("The system has it at %d%%. ", v) + msg
			}
			return msg
		}).Style(muted)
		ui.Divider()
		ui.Row().Style(row).Children(func() {
			ui.Column().Style(grow, s.Gap(2)).Children(func() {
				ui.Text("Keep it locked").Style(s.FontWeight(s.Bold))
				ui.Text("Puts the volume back, unmutes the mic and keeps it the default input whenever anything changes them, Discord's automatic gain control included, and after the mic reconnects.").Style(muted)
			})
			ui.Switch(a.lock, "").Label("Keep it locked")
		})
	})
}

func (a *app) clarityCard() {
	ui.Column().Style(card).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Column().Style(grow, s.Gap(2)).Children(func() {
				ui.Text("Clear Mic").Style(heading)
				ui.Text("Records through a virtual “Clear Mic” with WebRTC noise suppression and a filter for rumble and hum, and makes it the default input.").Style(muted)
			})
			ui.Switch(a.clarity, "").Label("Clear Mic")
		})
		ui.Row().Style(row).Children(func() {
			ui.Column().Style(grow, s.Gap(2)).Children(func() {
				ui.Text("Auto level").Style(s.FontWeight(s.Bold))
				ui.Text("Lets WebRTC raise and lower the mic's volume as you speak, instead of your fixed volume. It caps at 100%, so a quiet mic may stay quiet.").Style(muted)
			})
			ui.Switch(a.autoLevel, "").Label("Auto level").Disabled(func() bool { return !a.clarity.Get() })
		})
	})
}

func (a *app) fixesCard() {
	ui.Column().Style(card).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Column().Style(grow, s.Gap(2)).Children(func() {
				ui.Text("Keep USB mics awake").Style(heading)
				ui.Text("PipeWire puts idle mics to sleep; many USB mics wake up silent or quiet. This adds a WirePlumber rule that stops it, which works even when this app is closed. Applying it restarts WirePlumber: sound pauses for a second.").Style(muted)
			})
			ui.Button(func() string {
				switch {
				case a.usbBusy.Get():
					return "Applying…"
				case a.usbFix.Get():
					return "Remove"
				}
				return "Apply"
			}).Disabled(a.usbBusy).OnClick(func() {
				c := ui.Current()
				on := !a.usbFix.Peek()
				a.usbBusy.Set(true)
				go func() {
					err := setUSBFix(on)
					c.Post(func() {
						a.usbBusy.Set(false)
						if err != nil {
							c.Toast("Could not change the USB rule: " + err.Error())
							return
						}
						a.usbFix.Set(on)
						if on {
							c.Toast("USB mics will no longer be put to sleep")
						} else {
							c.Toast("USB rule removed")
						}
					})
				}()
			})
		})
		ui.Divider()
		ui.Row().Style(row).Children(func() {
			ui.Column().Style(grow, s.Gap(2)).Children(func() {
				ui.Text("Start at login").Style(s.FontWeight(s.Bold))
				ui.Text("Starts in the tray so the mic stays guarded. Closing the window keeps it running there.").Style(muted)
			})
			ui.Switch(a.atLogin, "").Label("Start at login").OnChange(func() {
				on := a.atLogin.Peek()
				if err := a.setAtLogin(on); err != nil {
					ui.Current().Toast("Could not change it: " + err.Error())
					a.atLogin.Set(!on)
				}
			})
		})
	})
}

func (a *app) discordCard() {
	ui.Column().Style(card).Children(func() {
		ui.Text("In Discord").Style(heading)
		ui.Text("User Settings → Voice & Video:").Style(s.FontSize(13))
		for _, tip := range []string{
			"Input Device: Default, so it follows this app (Clear Mic when that is on).",
			"Turn off Automatic Gain Control: it turns your mic down over time, the usual cause of “too low”. The lock above undoes it too.",
			"With Clear Mic on, set Noise Suppression to None or Standard, not Krisp on top: two suppressors chop words.",
			"Input Sensitivity: turn off “Automatically determine” and set the threshold just above your background noise.",
		} {
			ui.Text("•  " + tip).Style(s.FontSize(13))
		}
	})
}

func (a *app) logCard() {
	ui.Column().Style(card).Children(func() {
		ui.Text("Activity").Style(heading)
		ui.Show(func() bool { return len(a.logLines.Get()) == 0 }, func() {
			ui.Text("Nothing to fix yet.").Style(muted)
		})
		ui.For(a.logLines, func(l logLine) int { return l.ID }, func(l logLine) {
			ui.Text(l.Text).Style(s.FontSize(12.5))
		})
	})
}
