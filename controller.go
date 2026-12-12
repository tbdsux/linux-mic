package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/tbdsux/linux-mic/internal/meter"
	"github.com/tbdsux/linux-mic/internal/pulse"
)

// clearMicName is the virtual source that Clarity records through.
const clearMicName = "linuxmic_clear"

// MicOption is a microphone the user can pick.
type MicOption struct {
	Name        string
	Description string
}

// Status is what the controller last saw of the audio system.
type Status struct {
	Mics     []MicOption
	Mic      string // the microphone's node name, "" when none
	Present  bool   // the microphone is plugged in
	Volume   int    // its volume in percent
	Muted    bool
	Listen   string // the source apps should record: the mic or Clear Mic
	ClearMic bool   // Clear Mic exists
	Drops    int    // times the microphone disconnected since the app started
	Err      string
}

// Controller watches the audio server and keeps it to the settings. It runs
// on goroutines of its own and reports through callbacks, which the app
// sends to the window's main thread.
type Controller struct {
	path string

	// Callbacks, set before Start.
	OnStatus   func(Status)
	OnSettings func(Settings) // the controller filled in a setting (mic, first volume)
	OnLog      func(string)
	OnLevel    func(meter.Level)

	mu            sync.Mutex
	settings      Settings
	pendingVolume bool // the user moved the volume: apply it once even unlocked

	trigger chan struct{}
	meter   *meter.Meter

	// Owned by the enforce goroutine.
	seen       bool
	wasPresent bool
	trackedMic string
	drops      int
	lastErr    string
}

// NewController returns a controller keeping to the settings saved at path.
func NewController(path string) *Controller {
	c := &Controller{path: path, settings: loadSettings(path), trigger: make(chan struct{}, 1)}
	c.meter = meter.New(func(l meter.Level) {
		if c.OnLevel != nil {
			c.OnLevel(l)
		}
	})
	return c
}

// Settings returns the current settings.
func (c *Controller) Settings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

// Update takes the user's settings and applies them.
func (c *Controller) Update(st Settings) {
	c.mu.Lock()
	if st == c.settings {
		c.mu.Unlock()
		return
	}
	if st.Volume != c.settings.Volume {
		c.pendingVolume = true
	}
	if st.Mic != c.settings.Mic {
		st.MicCard = "" // resolved again from the new node
	}
	c.settings = st
	c.mu.Unlock()
	if err := saveSettings(c.path, st); err != nil {
		c.log("Could not save settings: %v", err)
	}
	c.Trigger()
}

// Trigger asks for the system to be checked soon.
func (c *Controller) Trigger() {
	select {
	case c.trigger <- struct{}{}:
	default:
	}
}

// Start watches the audio server until ctx ends.
func (c *Controller) Start(ctx context.Context) {
	// Events from the server: devices coming and going, volumes changing.
	go func() {
		for ctx.Err() == nil {
			_ = pulse.Subscribe(ctx, func(line string) {
				if strings.Contains(line, "source") || strings.Contains(line, "card") ||
					strings.Contains(line, "server") || strings.Contains(line, "module") {
					c.Trigger()
				}
			})
			// The server restarted, or pactl failed: check again shortly.
			c.Trigger()
			sleep(ctx, 2*time.Second)
		}
	}()
	// A slow check too, in case an event is missed.
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.Trigger()
			}
		}
	}()
	go func() {
		defer c.meter.Stop()
		c.Trigger()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.trigger:
			}
			// Let a burst of events settle (a reconnect sends dozens).
			sleep(ctx, 150*time.Millisecond)
			select {
			case <-c.trigger:
			default:
			}
			c.enforce()
		}
	}()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (c *Controller) log(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	if c.OnLog != nil {
		c.OnLog(time.Now().Format("15:04:05") + "  " + msg)
	}
}

func (c *Controller) fail(st Status, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	st.Err = msg
	if msg != c.lastErr {
		c.log("%s", msg)
	}
	c.lastErr = msg
	if c.OnStatus != nil {
		c.OnStatus(st)
	}
}

// clarityArgs are the arguments of the echo-cancel module making Clear Mic
// from mic: WebRTC's noise suppression and high-pass filter, and its gain
// control when autoLevel is set.
func clarityArgs(mic string, autoLevel bool) []string {
	return []string{
		"aec_method=webrtc",
		"source_master=" + mic,
		"source_name=" + clearMicName,
		"sink_name=linuxmic_echo_ref",
		fmt.Sprintf(`aec_args="webrtc.gain_control=%t webrtc.noise_suppression=true webrtc.high_pass_filter=true webrtc.voice_detection=true webrtc.extended_filter=false"`, autoLevel),
		`source_properties=device.description="Clear Mic (Linux Mic)"`,
		`sink_properties=device.description="Clear Mic echo reference (Linux Mic)"`,
	}
}

func clarityMatches(arg, mic string, autoLevel bool) bool {
	return strings.Contains(arg, "source_master="+mic+" ") &&
		strings.Contains(arg, fmt.Sprintf("webrtc.gain_control=%t", autoLevel))
}

// pickMic chooses the microphone the settings name: the same node, or a
// node of the same card (its name changes with the card's profile), or,
// when none was chosen yet, the default source or the first USB one.
func pickMic(srcs []pulse.Source, st Settings, def string) *pulse.Source {
	var byCard, defSrc, usb, first *pulse.Source
	for i := range srcs {
		s := &srcs[i]
		if !s.Physical() {
			continue
		}
		if s.Name == st.Mic {
			return s
		}
		if st.MicCard != "" && s.Card == st.MicCard && byCard == nil {
			byCard = s
		}
		if s.Name == def {
			defSrc = s
		}
		if usb == nil && strings.Contains(s.Name, ".usb-") {
			usb = s
		}
		if first == nil {
			first = s
		}
	}
	if byCard != nil {
		return byCard
	}
	if st.Mic != "" {
		return nil // the chosen microphone is unplugged: wait for it
	}
	for _, s := range []*pulse.Source{defSrc, usb, first} {
		if s != nil {
			return s
		}
	}
	return nil
}

func find(srcs []pulse.Source, name string) *pulse.Source {
	for i := range srcs {
		if srcs[i].Name == name {
			return &srcs[i]
		}
	}
	return nil
}

// enforce reads the audio system and puts back what drifted from the
// settings. It runs on one goroutine at a time.
func (c *Controller) enforce() {
	c.mu.Lock()
	st := c.settings
	applyVolume := c.pendingVolume
	c.pendingVolume = false
	c.mu.Unlock()

	var status Status
	status.Drops = c.drops
	srcs, err := pulse.Sources()
	if err != nil {
		c.meter.Follow("")
		c.fail(status, "Cannot reach the sound server: %v", err)
		return
	}
	def, _ := pulse.DefaultSource()
	for _, s := range srcs {
		if s.Physical() {
			status.Mics = append(status.Mics, MicOption{s.Name, s.Description})
		}
	}

	mic := pickMic(srcs, st, def)

	// Fill in what the user hasn't chosen yet, and follow the node's name
	// when the card's profile changes it.
	if mic != nil && (st.Mic != mic.Name || st.MicCard != mic.Card || st.Volume == 0) {
		c.mu.Lock()
		if c.settings.Mic == st.Mic {
			c.settings.Mic, c.settings.MicCard = mic.Name, mic.Card
		}
		if c.settings.Volume == 0 {
			c.settings.Volume = mic.VolumePct
		}
		st = c.settings
		c.mu.Unlock()
		_ = saveSettings(c.path, st)
		if c.OnSettings != nil {
			c.OnSettings(st)
		}
	}

	present := mic != nil
	reconnected := false
	if c.seen && st.Mic == c.trackedMic && present != c.wasPresent {
		if present {
			reconnected = true
			c.log("Microphone is back — restoring your settings")
		} else {
			c.drops++
			c.log("Microphone disconnected! Waiting for it to come back…")
		}
	}
	c.seen, c.wasPresent, c.trackedMic = true, present, st.Mic
	status.Drops = c.drops
	status.Mic = st.Mic

	if !present {
		c.meter.Follow("")
		if c.OnStatus != nil {
			c.OnStatus(status)
		}
		return
	}
	status.Present = true

	// Volume and mute.
	agc := st.Clarity && st.AutoLevel
	if !agc && (st.Lock || applyVolume) && st.Volume > 0 && mic.VolumePct != st.Volume {
		if err := pulse.SetVolume(mic.Name, st.Volume); err != nil {
			c.log("Could not set the volume: %v", err)
		} else {
			if !applyVolume {
				c.log("Volume drifted to %d%% — put back to %d%%", mic.VolumePct, st.Volume)
			}
			mic.VolumePct = st.Volume
		}
	}
	if st.Lock && mic.Mute {
		if err := pulse.SetMute(mic.Name, false); err == nil {
			c.log("Microphone was muted — unmuted it")
			mic.Mute = false
		}
	}
	status.Volume, status.Muted = mic.VolumePct, mic.Mute

	// Clear Mic.
	clearMod := -1
	clearArg := ""
	if mods, err := pulse.Modules(); err == nil {
		for _, m := range mods {
			if m.Name == "module-echo-cancel" && strings.Contains(m.Argument, "source_name="+clearMicName) {
				clearMod, clearArg = m.Index, m.Argument+" "
			}
		}
	}
	clear := find(srcs, clearMicName)
	switch {
	case st.Clarity && clearMod >= 0 && !clarityMatches(clearArg, mic.Name, st.AutoLevel):
		// Another microphone, or auto level switched: make it anew.
		_ = pulse.UnloadModule(clearMod)
		clearMod, clear = -1, nil
		fallthrough
	case st.Clarity && clearMod < 0:
		if _, err := pulse.LoadModule("module-echo-cancel", clarityArgs(mic.Name, st.AutoLevel)...); err != nil {
			c.log("Could not start Clear Mic: %v", err)
		} else {
			c.log("Clear Mic is on: noise suppression for %s", mic.Description)
			if again, err := pulse.Sources(); err == nil {
				clear = find(again, clearMicName)
			}
		}
	case st.Clarity:
		// The server moves Clear Mic's recording to another source while
		// the microphone is unplugged; bring it back.
		if outs, err := pulse.SourceOutputs(); err == nil {
			for _, o := range outs {
				if o.NodeName == "echo-cancel-capture" && (o.OwnerModule < 0 || o.OwnerModule == clearMod) && o.Source != mic.Index {
					if pulse.MoveSourceOutput(o.Index, mic.Name) == nil {
						c.log("Reattached Clear Mic to the microphone")
					}
				}
			}
		}
	case clearMod >= 0:
		_ = pulse.UnloadModule(clearMod)
		clear = nil
		c.log("Clear Mic is off")
	}

	listen := mic.Name
	if st.Clarity && clear != nil {
		listen = clearMicName
		status.ClearMic = true
		// Discord's (Chromium's) gain control turns down the source it
		// records, which is Clear Mic: keep it at 100%.
		if st.Lock && (clear.VolumePct != 100 || clear.Mute) {
			_ = pulse.SetMute(clearMicName, false)
			if pulse.SetVolume(clearMicName, 100) == nil && clear.VolumePct != 100 {
				c.log("Clear Mic volume drifted to %d%% — put back to 100%%", clear.VolumePct)
			}
		}
	}
	status.Listen = listen

	if def != listen {
		if err := pulse.SetDefaultSource(listen); err == nil {
			c.log("Default input set to %s", map[bool]string{true: "Clear Mic", false: mic.Description}[listen == clearMicName])
		}
	}

	c.meter.Follow(listen)
	if reconnected {
		c.meter.Restart()
	}
	c.lastErr = ""
	if c.OnStatus != nil {
		c.OnStatus(status)
	}
}
