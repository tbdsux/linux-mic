package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	// Clarity records through "Clear Mic": WebRTC noise suppression and a
	// high-pass filter, in a virtual source.
	Clarity bool `json:"clarity"`
	// AutoLevel lets WebRTC's gain control set the microphone's volume,
	// with Clarity.
	AutoLevel bool `json:"autoLevel"`
}

func defaultSettings() Settings { return Settings{Lock: true} }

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
