package main

import (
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

	// Turning Clear Mic on reaches the controller.
	if err := tt.Click("Clear Mic"); err != nil {
		t.Fatal(err)
	}
	if !got[len(got)-1].Clarity {
		t.Errorf("Clear Mic switch not sent: %+v", got[len(got)-1])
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
