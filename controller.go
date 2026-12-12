package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tbdsux/linux-mic/internal/meter"
	"github.com/tbdsux/linux-mic/internal/pulse"
	"github.com/tbdsux/linux-mic/internal/rnnoise"
	"github.com/tbdsux/linux-mic/internal/voice"
)

// The sources the filters make, which apps record from.
const (
	clearMicName = "linuxmic_clear"   // the WebRTC filter's
	voiceName    = "linuxmic_voice"   // the built-in filter's
	rnnoiseName  = "linuxmic_rnnoise" // RNNoise's
	rnnoiseTitle = "Linux Mic (RNNoise)"
)

// MicOption is a microphone the user can pick.
type MicOption struct {
	Name        string
	Description string
}

// Status is what the controller last saw of the audio system.
type Status struct {
	Mics      []MicOption
	Mic       string // the microphone's node name, "" when none
	Present   bool   // the microphone is plugged in
	Volume    int    // its volume in percent
	Muted     bool
	Listen    string // the source apps should record: the mic or a filter's
	Filtered  bool   // Listen is a filter's source
	NoRNNoise bool   // RNNoise is chosen but its plugin isn't installed
	Drops     int    // times the microphone disconnected since the app started
	Err       string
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
	done    chan struct{} // closed when the enforcing loop of Start ends
	meter   *meter.Meter
	engine  *voice.Engine

	// Owned by the enforce goroutine.
	seen       bool
	wasPresent bool
	trackedMic string
	drops      int
	lastErr    string
	rnModule   int              // the RNNoise module whose controls rnControls are
	rnControls rnnoise.Controls // the controls it was last given
}

// NewController returns a controller keeping to the settings saved at path.
func NewController(path string) *Controller {
	c := &Controller{path: path, settings: loadSettings(path), trigger: make(chan struct{}, 1)}
	c.engine = voice.New()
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
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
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
		clearProps,
		propList("sink_properties", "device.description", "Clear Mic echo reference (Linux Mic)"),
	}
}

func clarityMatches(arg, mic string, autoLevel bool) bool {
	return strings.Contains(arg, "source_master="+mic+" ") &&
		strings.Contains(arg, fmt.Sprintf("webrtc.gain_control=%t", autoLevel)) &&
		strings.Contains(arg, clearProps)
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

	// Volume and mute. WebRTC's gain control sets the volume itself.
	agc := st.Filter == FilterWebRTC && st.AutoLevel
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

	mods, _ := pulse.Modules()
	listen := mic.Name
	if name := c.enforceWebRTC(st, mic, srcs, mods); name != "" {
		listen = name
	}
	if name := c.enforceRNNoise(st, mic, srcs, mods); name != "" {
		listen = name
	}
	status.NoRNNoise = st.Filter == FilterRNNoise && listen != rnnoiseName
	if name := c.enforceBuiltin(st, mic, srcs, mods, reconnected); name != "" {
		listen = name
	}
	status.Listen = listen
	status.Filtered = listen != mic.Name

	if listen != mic.Name {
		// Discord's (Chromium's) gain control turns down the source it
		// records, which is the filter's: keep it at 100%.
		if src := find(srcs, listen); src != nil && st.Lock && (src.VolumePct != 100 || src.Mute) {
			_ = pulse.SetMute(listen, false)
			if pulse.SetVolume(listen, 100) == nil && src.VolumePct != 100 {
				c.log("Filtered voice volume drifted to %d%% — put back to 100%%", src.VolumePct)
			}
		}
	}

	if def != listen {
		if err := pulse.SetDefaultSource(listen); err == nil {
			c.log("Default input set to %s", sourceTitle(listen, mic))
		}
	}

	c.enforceMonitor(st.Monitor, listen, mods)

	c.meter.Follow(listen)
	if reconnected {
		c.meter.Restart()
	}
	c.lastErr = ""
	if c.OnStatus != nil {
		c.OnStatus(status)
	}
}

func sourceTitle(name string, mic *pulse.Source) string {
	switch name {
	case voiceName:
		return "Linux Mic Voice"
	case rnnoiseName:
		return rnnoiseTitle
	case clearMicName:
		return "Clear Mic (WebRTC)"
	}
	return mic.Description
}

func findModule(mods []pulse.Module, name, marker string) *pulse.Module {
	for i := range mods {
		if mods[i].Name == name && strings.Contains(mods[i].Argument, marker) {
			return &mods[i]
		}
	}
	return nil
}

// enforceWebRTC keeps Clear Mic, the WebRTC filter, loaded while chosen,
// and returns its source's name while it exists.
func (c *Controller) enforceWebRTC(st Settings, mic *pulse.Source, srcs []pulse.Source, mods []pulse.Module) string {
	want := st.Filter == FilterWebRTC
	mod := findModule(mods, "module-echo-cancel", "source_name="+clearMicName)
	switch {
	case !want:
		if mod != nil {
			_ = pulse.UnloadModule(mod.Index)
			c.log("WebRTC filter is off")
		}
		return ""
	case mod != nil && !clarityMatches(mod.Argument+" ", mic.Name, st.AutoLevel):
		// Another microphone, or auto level switched: make it anew.
		_ = pulse.UnloadModule(mod.Index)
		mod = nil
	}
	if mod == nil {
		if _, err := pulse.LoadModule("module-echo-cancel", clarityArgs(mic.Name, st.AutoLevel)...); err != nil {
			c.log("Could not start the WebRTC filter: %v", err)
			return ""
		}
		c.log("WebRTC filter is on for %s", mic.Description)
		return clearMicName
	}
	// The server moves the filter's recording to another source while the
	// microphone is unplugged; bring it back.
	if outs, err := pulse.SourceOutputs(); err == nil {
		for _, o := range outs {
			if o.NodeName == "echo-cancel-capture" && (o.OwnerModule < 0 || o.OwnerModule == mod.Index) && o.Source != mic.Index {
				if pulse.MoveSourceOutput(o.Index, mic.Name) == nil {
					c.log("Reattached the WebRTC filter to the microphone")
				}
			}
		}
	}
	if find(srcs, clearMicName) == nil {
		return ""
	}
	return clearMicName
}

// voiceArgs are the arguments of the pipe source that the built-in
// filter writes the filtered voice into.
func voiceArgs(fifo string) []string {
	return []string{
		"source_name=" + voiceName,
		"file=" + fifo,
		"format=s16le",
		fmt.Sprintf("rate=%d", voice.Rate),
		"channels=1",
		voiceProps,
	}
}

// voiceFIFO is where the pipe source makes its FIFO.
func voiceFIFO() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "linux-mic-voice.fifo")
}

// enforceBuiltin keeps Linux Mic's own filter running while chosen, and
// returns its source's name while it exists. Its sound passes through this
// app, so it only works while the app runs (see Shutdown).
func (c *Controller) enforceBuiltin(st Settings, mic *pulse.Source, srcs []pulse.Source, mods []pulse.Module, reconnected bool) string {
	mod := findModule(mods, "module-pipe-source", "source_name="+voiceName)
	if st.Filter != FilterBuiltin {
		c.engine.Stop()
		if mod != nil {
			_ = pulse.UnloadModule(mod.Index)
			c.log("Linux Mic filter is off")
		}
		return ""
	}
	c.engine.SetParams(st.params())
	fifo := voiceFIFO()
	if mod == nil || find(srcs, voiceName) == nil || !strings.Contains(mod.Argument, voiceProps) {
		if mod != nil {
			_ = pulse.UnloadModule(mod.Index)
		}
		// A FIFO left by a crash would be reused with its old contents.
		_ = os.Remove(fifo)
		if _, err := pulse.LoadModule("module-pipe-source", voiceArgs(fifo)...); err != nil {
			c.log("Could not start the Linux Mic filter: %v", err)
			c.engine.Stop()
			return ""
		}
		c.log("Linux Mic filter is on for %s", mic.Description)
		c.engine.Stop() // write into the new FIFO
	}
	c.engine.Run(mic.Name, fifo)
	if reconnected {
		c.engine.Restart()
	}
	return voiceName
}

// rnnoiseArgs are the arguments of the module running the RNNoise plugin
// on mic.
func rnnoiseArgs(mic, plugin string, ctl rnnoise.Controls) []string {
	return []string{
		"source_name=" + rnnoiseName,
		"master=" + mic,
		"plugin=" + plugin,
		"label=" + rnnoise.Label,
		"channels=1",
		fmt.Sprintf("rate=%d", voice.Rate),
		ctl.Arg(),
		rnnoiseProps,
	}
}

// enforceRNNoise keeps the RNNoise plugin running on mic while chosen, as
// NoiseTorch does: a virtual microphone made by a module inside PipeWire,
// "Linux Mic (RNNoise)", which goes on working when this app is closed. It
// returns the source's name while it exists.
//
// While the microphone is unplugged, the server moves the filter's
// recording to another source (never to the filter's own output:
// WirePlumber doesn't link nodes of one link group), and the virtual
// microphone stays, so apps keep it; when the microphone is back, its
// recording is moved back to it.
func (c *Controller) enforceRNNoise(st Settings, mic *pulse.Source, srcs []pulse.Source, mods []pulse.Module) string {
	mod := findModule(mods, "module-ladspa-source", "source_name="+rnnoiseName)
	plugin := ""
	if st.Filter == FilterRNNoise {
		plugin = rnnoise.PluginPath()
	}
	if plugin == "" {
		if mod != nil {
			_ = pulse.UnloadModule(mod.Index)
			c.log("RNNoise is off")
		}
		return ""
	}
	want := st.rnnoiseControls()
	arg := ""
	if mod != nil {
		arg = mod.Argument + " "
	}
	if mod != nil && (!strings.Contains(arg, "master="+mic.Name+" ") || !strings.Contains(arg, "plugin="+plugin+" ") ||
		!strings.Contains(arg, rnnoiseProps)) {
		_ = pulse.UnloadModule(mod.Index) // another microphone or plugin, or an older version's
		mod = nil
	}
	if mod != nil && find(srcs, rnnoiseName) == nil {
		_ = pulse.UnloadModule(mod.Index)
		mod = nil
	}
	if mod == nil {
		idx, err := pulse.LoadModule("module-ladspa-source", rnnoiseArgs(mic.Name, plugin, want)...)
		if err != nil {
			c.log("Could not start RNNoise: %v", err)
			return ""
		}
		c.rnModule, c.rnControls = idx, want
		c.log("RNNoise is on for %s", mic.Description)
		return rnnoiseName
	}
	if mod.Index != c.rnModule || c.rnControls != want {
		// Change the controls without interrupting the sound.
		if err := rnnoise.SetLive(rnnoiseName, want); err != nil {
			c.log("Could not change RNNoise's settings (%v): restarting it", err)
			_ = pulse.UnloadModule(mod.Index)
			return "" // loaded again on the next check
		}
		c.rnModule, c.rnControls = mod.Index, want
	}
	// Back from a disconnect: record the microphone again.
	if outs, err := pulse.SourceOutputs(); err == nil {
		for _, o := range outs {
			if o.OwnerModule == mod.Index && o.Source != mic.Index {
				if pulse.MoveSourceOutput(o.Index, mic.Name) == nil {
					c.log("Reattached RNNoise to the microphone")
				}
			}
		}
	}
	return rnnoiseName
}

// Shutdown, as the app quits, takes away what works only while the app
// runs: the built-in filter's source, which would go silent, and the
// playback of "hear yourself". It gives the default input back to the
// microphone if it was the built-in filter's. RNNoise and WebRTC run in
// PipeWire, so they stay. ctx of Start must be done.
func (c *Controller) Shutdown() {
	if c.done != nil {
		select {
		case <-c.done:
		case <-time.After(3 * time.Second):
		}
	}
	c.engine.Stop()
	c.meter.Stop()
	mods, err := pulse.Modules()
	if err != nil {
		return
	}
	if m := findModule(mods, "module-loopback", monitorMarker); m != nil {
		_ = pulse.UnloadModule(m.Index)
	}
	m := findModule(mods, "module-pipe-source", "source_name="+voiceName)
	if m == nil {
		return
	}
	def, _ := pulse.DefaultSource()
	_ = pulse.UnloadModule(m.Index)
	if mic := c.Settings().Mic; def == voiceName && mic != "" {
		_ = pulse.SetDefaultSource(mic)
	}
	log.Print("Linux Mic filter stopped with the app; default input back to the microphone")
}

// enforceMonitor plays source to the default output while on, so the user
// hears what apps hear.
func (c *Controller) enforceMonitor(on bool, source string, mods []pulse.Module) {
	mod := findModule(mods, "module-loopback", monitorMarker)
	if mod != nil && (!on || !strings.Contains(mod.Argument, "source="+source+" ")) {
		_ = pulse.UnloadModule(mod.Index)
		mod = nil
	}
	if on && mod == nil {
		if _, err := pulse.LoadModule("module-loopback",
			"source="+source, "latency_msec=40", "source_dont_move=true",
			monitorMarker); err != nil {
			c.log("Could not play your voice back: %v", err)
		}
	}
}

// monitorMarker names the loopback that plays the voice back.
var monitorMarker = propList("sink_input_properties", "media.name", "Linux Mic: hear yourself")

// propList is a module argument setting one property of what the module
// makes. The list is quoted whole: unquoted, the server cuts it at the
// first space, and "Linux Mic Voice" shows up in apps as "Linux".
func propList(arg, key, value string) string {
	return fmt.Sprintf(`%s='%s="%s"'`, arg, key, value)
}

// The names apps show for the filters' microphones. Modules whose
// arguments lack them are made anew (as an older version's, which named
// them unquoted).
var (
	clearProps   = propList("source_properties", "device.description", "Clear Mic (Linux Mic)")
	voiceProps   = propList("source_properties", "device.description", "Linux Mic Voice")
	rnnoiseProps = propList("source_properties", "device.description", rnnoiseTitle)
)
