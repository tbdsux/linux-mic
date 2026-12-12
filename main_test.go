package main

import (
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/tbdsux/linux-mic/internal/pulse"
)

const fifine = "alsa_input.usb-MV-SILICON_fifine_Microphone_20190808-00.iec958-stereo"

// The view runs without a window: it shows the controller's status and
// sends the user's changes back.
func TestView(t *testing.T) {
	var got []Settings
	a := newApp(Settings{Lock: true}, func(st Settings) { got = append(got, st) })
	tt := ui.NewTester(a.view, 500, 1400)

	a.applySettings(Settings{Mic: fifine, MicCard: "alsa_card.usb-fifine", Volume: 153, Lock: true})
	a.applyStatus(Status{
		Mics:    []MicOption{{fifine, "fifine Microphone Digital Stereo (IEC958)"}},
		Mic:     fifine,
		Present: true,
		Volume:  153,
	})
	tt.Advance(0)
	if !tt.HasText("● fifine Microphone Digital Stereo (IEC958) is connected") {
		t.Errorf("status not shown, texts %q", tt.Texts())
	}
	if !tt.HasText("153%") {
		t.Errorf("volume not shown, texts %q", tt.Texts())
	}
	if len(got) == 0 || got[len(got)-1].Volume != 153 || got[len(got)-1].MicCard != "alsa_card.usb-fifine" {
		t.Fatalf("controller got %+v", got)
	}

	// The microphone drops off USB.
	a.applyStatus(Status{Mic: fifine, Drops: 1})
	tt.Advance(0)
	if !tt.HasText("● fifine Microphone Digital Stereo (IEC958) is disconnected — waiting for it") {
		t.Errorf("disconnect not shown, texts %q", tt.Texts())
	}

	// Choosing the built-in filter reaches the controller, and shows its
	// settings.
	if tt.HasText("Rumble cut") {
		t.Error("built-in filter settings shown while off")
	}
	if err := tt.Click("Linux Mic"); err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1].Filter != FilterBuiltin {
		t.Errorf("filter not sent: %+v", got[len(got)-1])
	}
	if !tt.HasText("Rumble cut") {
		t.Errorf("built-in filter settings not shown, texts %q", tt.Texts())
	}
	// RNNoise asks to be downloaded until it is installed, then shows its
	// settings, and its controls reach the controller.
	a.rnReady.Set(false)
	if err := tt.Click("RNNoise"); err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1].Filter != FilterRNNoise || !tt.HasText("Download RNNoise") {
		t.Errorf("RNNoise without its plugin: %+v, texts %q", got[len(got)-1], tt.Texts())
	}
	a.rnReady.Set(true)
	tt.Advance(0)
	if !tt.HasText("Voice gate") || tt.HasText("Download RNNoise") {
		t.Errorf("RNNoise settings not shown, texts %q", tt.Texts())
	}
	a.voiceGate.Set(60)
	a.roomSound.Set(5)
	tt.Advance(0)
	if st := got[len(got)-1]; st.VoiceGate != 60 || st.RoomSound != 5 {
		t.Errorf("RNNoise controls not sent: %+v", st)
	}
	if c := got[len(got)-1].rnnoiseControls(); c.VADThreshold != 60 || c.DryMix != 0.05 || c.RetroMS == 0 {
		t.Errorf("RNNoise controls %+v", c)
	}
	if err := tt.Click("Linux Mic"); err != nil {
		t.Fatal(err)
	}

	if err := tt.Click("Hear yourself"); err != nil {
		t.Fatal(err)
	}
	if !got[len(got)-1].Monitor {
		t.Errorf("hear yourself not sent: %+v", got[len(got)-1])
	}

	// Levels show advice.
	a.level.Set(0.8)
	a.holdDB.Set(-40)
	tt.Advance(0)
	if !tt.HasText("Quiet. If you're talking, raise the volume or move closer.") {
		t.Errorf("advice not shown, texts %q", tt.Texts())
	}

	a.addLog("12:00:00  Volume drifted to 80% — put back to 153%")
	tt.Advance(0)
	if !tt.HasText("12:00:00  Volume drifted to 80% — put back to 153%") {
		t.Errorf("log not shown, texts %q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("signals read once, outside any binding, at %v", u)
	}
}

func TestPickMic(t *testing.T) {
	srcs := []pulse.Source{
		{Name: "alsa_output.x.monitor", Monitor: true, Card: "alsa_card.x", OwnerModule: -1},
		{Name: "alsa_input.pci-0000_06_00.6.analog-stereo", Card: "alsa_card.pci", OwnerModule: -1},
		{Name: "alsa_input.usb-fifine.analog-stereo", Card: "alsa_card.usb-fifine", OwnerModule: -1},
		{Name: clearMicName, OwnerModule: 7},
	}
	tests := []struct {
		name string
		st   Settings
		def  string
		want string
	}{
		{"chosen", Settings{Mic: "alsa_input.pci-0000_06_00.6.analog-stereo"}, "", "alsa_input.pci-0000_06_00.6.analog-stereo"},
		{"profile changed", Settings{Mic: "alsa_input.usb-fifine.iec958-stereo", MicCard: "alsa_card.usb-fifine"}, "", "alsa_input.usb-fifine.analog-stereo"},
		{"unplugged", Settings{Mic: "alsa_input.usb-other.mono"}, "", ""},
		{"default first", Settings{}, "alsa_input.pci-0000_06_00.6.analog-stereo", "alsa_input.pci-0000_06_00.6.analog-stereo"},
		{"usb when default is virtual", Settings{}, clearMicName, "alsa_input.usb-fifine.analog-stereo"},
	}
	for _, tc := range tests {
		got := ""
		if m := pickMic(srcs, tc.st, tc.def); m != nil {
			got = m.Name
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestClarityMatches(t *testing.T) {
	arg := strings.Join(clarityArgs(fifine, false), " ") + " "
	if !clarityMatches(arg, fifine, false) {
		t.Error("own arguments don't match")
	}
	if clarityMatches(arg, fifine, true) {
		t.Error("auto level change not noticed")
	}
	if clarityMatches(arg, "alsa_input.other", false) {
		t.Error("microphone change not noticed")
	}
}

func TestSettingsMigration(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/settings.json"
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 0.1 with Clear Mic on: the built-in filter, with its defaults.
	write(`{"mic":"m","volume":200,"lock":true,"clarity":true,"autoLevel":true}`)
	st := loadSettings(path)
	if st.Filter != FilterBuiltin || st.NoiseReduction != 18 || !st.RumbleCut || !st.AutoLoudness || st.Volume != 200 {
		t.Errorf("0.1 with Clear Mic: %+v", st)
	}
	// 0.1 with Clear Mic off keeps sound unfiltered.
	write(`{"mic":"m","volume":100,"lock":true,"clarity":false}`)
	if st := loadSettings(path); st.Filter != FilterOff {
		t.Errorf("0.1 without Clear Mic: %+v", st)
	}
	// Monitor is never saved.
	st.Monitor = true
	if err := saveSettings(path, st); err != nil {
		t.Fatal(err)
	}
	if loadSettings(path).Monitor {
		t.Error("monitor came back from the file")
	}
	// No file: the defaults.
	if st := loadSettings(dir + "/none.json"); st != defaultSettings() {
		t.Errorf("defaults: %+v", st)
	}
}

// Every name the app gives a module's device survives the server's
// argument parsing: the property list is quoted whole.
func TestPropListsQuoted(t *testing.T) {
	for _, arg := range []string{clearProps, voiceProps, rnnoiseProps, monitorMarker} {
		key, value, ok := strings.Cut(arg, "=")
		if !ok || !strings.HasPrefix(value, "'") || !strings.HasSuffix(value, "\"'") || strings.Count(value, "'") != 2 {
			t.Errorf("%s: property list of %s not quoted whole: %s", arg, key, value)
		}
	}
	if !strings.Contains(strings.Join(voiceArgs("/f"), " "), voiceProps) {
		t.Error("the pipe source isn't named")
	}
}
