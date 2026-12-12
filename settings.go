package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/tbdsux/linux-mic/internal/dsp"
	"github.com/tbdsux/linux-mic/internal/rnnoise"
)

// Voice filters.
const (
	FilterOff     = "off"
	FilterBuiltin = "builtin" // Linux Mic's own filter, package dsp
	FilterWebRTC  = "webrtc"  // PipeWire's echo-cancel module with WebRTC
	FilterRNNoise = "rnnoise" // the RNNoise LADSPA plugin in PipeWire, as NoiseTorch
)

// Settings are what the user chose; the controller keeps the system to them.
type Settings struct {
	// Mic is the node name of the microphone, as
	// alsa_input.usb-…fifine_Microphone….iec958-stereo.
	Mic string `json:"mic"`
	// MicCard is the microphone's card, which stays the same when the
	// node's name changes with the card's profile.
	MicCard string `json:"micCard"`
	// Volume is the microphone's volume in percent; 0 until first read.
	Volume int `json:"volume"`
	// Lock puts the volume back, unmutes the microphone and keeps it the
	// default input whenever anything changes it.
	Lock bool `json:"lock"`

	// Filter is the voice filter apps record through: FilterOff,
	// FilterBuiltin, FilterRNNoise or FilterWebRTC.
	Filter string `json:"filter"`
	// NoiseReduction is how far the built-in filter turns noise down, in dB.
	NoiseReduction int `json:"noiseReduction"`
	// RumbleCut removes sound under 100 Hz, with the built-in filter.
	RumbleCut bool `json:"rumbleCut"`
	// AutoLoudness levels the voice, with the built-in filter.
	AutoLoudness bool `json:"autoLoudness"`
	// AutoLevel lets WebRTC's gain control set the microphone's volume,
	// with the WebRTC filter.
	AutoLevel bool `json:"autoLevel"`
	// VoiceGate is RNNoise's voice threshold in percent: it mutes what is
	// less likely a voice. 0 is off.
	VoiceGate int `json:"voiceGate"`
	// RoomSound mixes this percentage of the unfiltered sound back in,
	// with RNNoise, so the voice sounds less processed.
	RoomSound int `json:"roomSound"`

	// Monitor plays the filtered voice to the speakers, to hear yourself.
	// It is never saved: it would greet the user with their own echo.
	Monitor bool `json:"-"`

	// Clarity is the setting of version 0.1, which meant the WebRTC filter.
	Clarity bool `json:"clarity,omitempty"`
}

func defaultSettings() Settings {
	return Settings{
		Lock:           true,
		Filter:         FilterBuiltin,
		NoiseReduction: 18,
		RumbleCut:      true,
		AutoLoudness:   true,
	}
}

// params are the built-in filter's settings.
func (st Settings) params() dsp.Params {
	p := dsp.DefaultParams()
	p.NoiseReduction = float64(st.NoiseReduction)
	p.RumbleCut = st.RumbleCut
	p.AutoLoudness = st.AutoLoudness
	return p
}

// rnnoiseControls are the RNNoise plugin's settings.
func (st Settings) rnnoiseControls() rnnoise.Controls {
	c := rnnoise.Controls{VADThreshold: float64(st.VoiceGate), GraceMS: 200, DryMix: float64(st.RoomSound) / 100}
	if st.VoiceGate > 0 {
		c.RetroMS = 20 // open the gate a little early: word starts survive
	}
	return c
}

func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "linux-mic", "settings.json")
}

func loadSettings(path string) Settings {
	st := defaultSettings()
	data, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	// Settings of 0.1 had no filter field: Clear Mic on becomes the
	// built-in filter, which replaces it as the recommended one.
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) == nil {
		if _, ok := fields["filter"]; !ok {
			st.Filter = FilterOff
			if st.Clarity {
				st.Filter = FilterBuiltin
			}
		}
	}
	st.Clarity = false
	switch st.Filter {
	case FilterOff, FilterBuiltin, FilterWebRTC, FilterRNNoise:
	default:
		st.Filter = FilterBuiltin
	}
	return st
}

func saveSettings(path string, st Settings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
