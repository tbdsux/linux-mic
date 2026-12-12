package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/tbdsux/linux-mic/internal/meter"
	"github.com/tbdsux/linux-mic/internal/rnnoise"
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
	filter    *ui.Signal[int] // index in filterModes
	noiseRed  *ui.Signal[float64]
	rumble    *ui.Signal[bool]
	autoLoud  *ui.Signal[bool]
	autoLevel *ui.Signal[bool]
	monitor   *ui.Signal[bool]
	voiceGate *ui.Signal[float64]
	roomSound *ui.Signal[float64]

	// RNNoise's plugin.
	rnReady    *ui.Signal[bool]
	rnProgress *ui.Signal[string] // "" unless downloading
	recheck    func()             // asks the controller to look again
	atLogin    *ui.Signal[bool]
	usbFix     *ui.Signal[bool]
	usbBusy    *ui.Signal[bool]

	// What the controller saw.
	mics     *ui.Signal[[]string]
	micNames *ui.Signal[map[string]string] // node name → description
	present  *ui.Signal[bool]
	known    *ui.Signal[bool] // a status has arrived
	sysVol   *ui.Signal[int]
	filtered *ui.Signal[bool]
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
		filter:     ui.NewSignal(max(0, slices.Index(filterModes, st.Filter))),
		noiseRed:   ui.NewSignal(float64(st.NoiseReduction)),
		rumble:     ui.NewSignal(st.RumbleCut),
		autoLoud:   ui.NewSignal(st.AutoLoudness),
		autoLevel:  ui.NewSignal(st.AutoLevel),
		monitor:    ui.NewSignal(false),
		voiceGate:  ui.NewSignal(float64(st.VoiceGate)),
		roomSound:  ui.NewSignal(float64(st.RoomSound)),
		rnReady:    ui.NewSignal(rnnoise.PluginPath() != ""),
		rnProgress: ui.NewSignal(""),
		recheck:    func() {},
		atLogin:    ui.NewSignal(false),
		usbFix:     ui.NewSignal(false),
		usbBusy:    ui.NewSignal(false),
		mics:       ui.NewSignalFunc([]string(nil), slices.Equal[[]string]),
		micNames:   ui.NewSignalFunc(map[string]string{}, maps.Equal[map[string]string]),
		present:    ui.NewSignal(false),
		known:      ui.NewSignal(false),
		sysVol:     ui.NewSignal(0),
		filtered:   ui.NewSignal(false),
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
		Mic:            a.selMic.Get(),
		Volume:         int(math.Round(a.volume.Get())),
		Lock:           a.lock.Get(),
		Filter:         filterModes[a.filter.Get()],
		NoiseReduction: int(math.Round(a.noiseRed.Get())),
		RumbleCut:      a.rumble.Get(),
		AutoLoudness:   a.autoLoud.Get(),
		AutoLevel:      a.autoLevel.Get(),
		Monitor:        a.monitor.Get(),
		VoiceGate:      int(math.Round(a.voiceGate.Get())),
		RoomSound:      int(math.Round(a.roomSound.Get())),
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
	a.filtered.Set(st.Filtered)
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
			a.filterCard()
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
			if a.filtered.Get() {
				return "Showing what Discord hears, after the voice filter. Talk normally; aim for peaks between −18 and −3 dB."
			}
			return "Talk normally; aim for peaks between −18 and −3 dB."
		}).Style(muted)
	})
}

func (a *app) volumeCard() {
	agc := func() bool { return filterModes[a.filter.Get()] == FilterWebRTC && a.autoLevel.Get() }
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
			if filterModes[a.filter.Get()] == FilterBuiltin && a.autoLoud.Get() {
				msg = "Auto loudness is on: keep this near 100%. The filter adds gain after it removes the noise, so the noise doesn't get louder with you."
			}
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

// filterModes are the filters in the order the segmented control shows.
var filterModes = []string{FilterOff, FilterBuiltin, FilterRNNoise, FilterWebRTC}

// settingRow is a setting's title and description beside its control.
func settingRow(title, desc string, control func()) {
	ui.Row().Style(row).Children(func() {
		ui.Column().Style(grow, s.Gap(2)).Children(func() {
			ui.Text(title).Style(s.FontWeight(s.Bold))
			ui.Text(desc).Style(muted)
		})
		control()
	})
}

func reductionName(db float64) string {
	switch {
	case db < 1:
		return "off"
	case db < 13:
		return fmt.Sprintf("gentle, −%.0f dB", db)
	case db < 23:
		return fmt.Sprintf("medium, −%.0f dB", db)
	}
	return fmt.Sprintf("strong, −%.0f dB", db)
}

func (a *app) filterCard() {
	mode := func() string { return filterModes[a.filter.Get()] }
	ui.Column().Style(card).Children(func() {
		ui.Text("Voice filter").Style(heading)
		ui.Segmented(a.filter, "Off", "Linux Mic", "RNNoise", "WebRTC").FillEqually().Label("Voice filter")
		ui.Text(func() string {
			switch mode() {
			case FilterBuiltin:
				return "Linux Mic's own filter: cuts rumble, turns steady background noise (fans, AC, hiss) down without carving up your voice, levels your loudness, and stops clipping. Apps record it as “Linux Mic Voice”."
			case FilterRNNoise:
				return "RNNoise, the neural noise remover inside NoiseTorch: it also removes noise that comes and goes, as keyboards, clicks, dogs and voices in the room. Like NoiseTorch it's a virtual microphone inside PipeWire, “Linux Mic (RNNoise)”, which keeps working when this app is closed."
			case FilterWebRTC:
				return "PipeWire's WebRTC suppressor, as in Chrome and Discord. It can make voices sound processed or “digital”. Apps record it as “Clear Mic”."
			}
			return "Apps record the microphone as it is."
		}).Style(muted)

		ui.Show(func() bool { return mode() == FilterBuiltin }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Row().Style(row).Children(func() {
					ui.Text("Noise reduction").Style(s.FontWeight(s.Bold), grow)
					ui.Text(func() string { return reductionName(a.noiseRed.Get()) }).Style(muted)
				})
				ui.StepSlider(a.noiseRed, 0, 30, 1).Label("Noise reduction").Style(s.Width(s.Fill))
				ui.Text("Turn it up until the background is quiet between words. Too far and soft sounds of your voice fade too.").Style(muted)
				a.shapingSettings()
			})
		})
		ui.Show(func() bool { return mode() == FilterRNNoise }, func() {
			ui.Show(a.rnReady, a.rnnoiseSettings, a.rnnoiseInstall)
		})
		ui.Show(func() bool { return mode() == FilterWebRTC }, func() {
			settingRow("Auto level", "Lets WebRTC raise and lower the mic's volume as you speak, instead of your fixed volume. It caps at 100%, so a quiet mic may stay quiet.",
				func() { ui.Switch(a.autoLevel, "").Label("Auto level") })
		})
		ui.Divider()
		settingRow("Hear yourself", "Plays what Discord hears to your output, so you can tune the filter by ear. Use headphones, or it will echo.",
			func() { ui.Switch(a.monitor, "").Label("Hear yourself") })
	})
}

// shapingSettings are the built-in filter's settings that apply with
// RNNoise too.
func (a *app) shapingSettings() {
	settingRow("Rumble cut", "Removes everything under 100 Hz: fans, AC, desk bumps, handling noise. Voices have almost nothing there.",
		func() { ui.Switch(a.rumble, "").Label("Rumble cut") })
	settingRow("Auto loudness", "Brings your voice to a steady level, about −20 dBFS, while you talk, and holds still between words, so the noise isn't pumped up.",
		func() { ui.Switch(a.autoLoud, "").Label("Auto loudness") })
}

func (a *app) rnnoiseSettings() {
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Text("Voice gate").Style(s.FontWeight(s.Bold), grow)
			ui.Text(func() string {
				if v := a.voiceGate.Get(); v >= 1 {
					return fmt.Sprintf("%.0f%% sure it's a voice", v)
				}
				return "off"
			}).Style(muted)
		})
		ui.StepSlider(a.voiceGate, 0, 95, 5).Label("Voice gate").Style(s.Width(s.Fill))
		ui.Text("Silences everything RNNoise isn't this sure is a voice, as NoiseTorch's threshold does: total quiet between words. Too high and quiet words get cut; 50–85% suits most.").Style(muted)
		ui.Row().Style(row).Children(func() {
			ui.Text("Room sound").Style(s.FontWeight(s.Bold), grow)
			ui.Text(func() string {
				if v := a.roomSound.Get(); v >= 1 {
					return fmt.Sprintf("%.0f%% unfiltered", v)
				}
				return "none"
			}).Style(muted)
		})
		ui.StepSlider(a.roomSound, 0, 30, 1).Label("Room sound").Style(s.Width(s.Fill))
		ui.Text("Mixes a little of the unfiltered sound back in. 3–10% makes your voice sound less processed, at the cost of some noise.").Style(muted)
		ui.Text("RNNoise plugin " + rnnoise.Version + " by werman/noise-suppression-for-voice (GPL-3.0), with Xiph's RNNoise (BSD).").Style(muted)
	})
}

func (a *app) rnnoiseInstall() {
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		if !rnnoise.Downloadable() {
			ui.Text("RNNoise isn't installed, and its release has no plugin for this processor. Install your distribution's noise-suppression-for-voice package, then reopen Linux Mic.").Style(s.FontSize(13))
			return
		}
		ui.Text("RNNoise isn't installed. Linux Mic can download the RNNoise plugin " + rnnoise.Version + " from werman/noise-suppression-for-voice on GitHub (a 14 MB release; 1.5 MB is kept), check it against its known SHA-256, and keep it in ~/.local/share/linux-mic. The plugin is GPL-3.0 software, kept separate from this app. Your distribution's noise-suppression-for-voice package works too.").Style(s.FontSize(13))
		ui.Row().Style(row).Children(func() {
			ui.PrimaryButton(func() string {
				if p := a.rnProgress.Get(); p != "" {
					return p
				}
				return "Download RNNoise"
			}).Disabled(func() bool { return a.rnProgress.Get() != "" }).OnClick(func() {
				c := ui.Current()
				a.rnProgress.Set("Downloading…")
				go func() {
					_, err := rnnoise.Install(context.Background(), func(done, total int64) {
						msg := fmt.Sprintf("Downloading… %.1f MB", float64(done)/1e6)
						if total > 0 {
							msg = fmt.Sprintf("Downloading… %d%%", done*100/total)
						}
						c.Post(func() { a.rnProgress.Set(msg) })
					})
					c.Post(func() {
						a.rnProgress.Set("")
						if err != nil {
							c.Toast(err.Error())
							return
						}
						a.rnReady.Set(true)
						a.recheck()
						c.Toast("RNNoise is installed")
					})
				}()
			})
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
			"Input Device: Default, or the filter's own microphone (“Linux Mic (RNNoise)”, “Linux Mic Voice” or “Clear Mic”). Not your USB mic itself: that skips every filter.",
			"Turn off Automatic Gain Control: it turns your mic down over time, the usual cause of “too low”. The lock above undoes it too.",
			"With a voice filter on, set Noise Suppression to None: Krisp or Standard on top of it is a second suppressor, and two chop words and sound robotic.",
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
