package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The USB fix keeps USB microphones awake: PipeWire suspends a source a few
// seconds after nothing records from it, and many cheap USB microphones come
// back from that silent, crackling or at the wrong gain until replugged. It
// is a WirePlumber rule, so it holds without this app running.

const usbFixName = "51-linux-mic-usb"

const usbFixLua = `-- Written by Linux Mic. Keeps USB microphones from being suspended when
-- idle, which makes some of them drop out or come back quiet.
-- Delete this file and restart WirePlumber to undo.
table.insert(alsa_monitor.rules, {
  matches = {
    {
      { "node.name", "matches", "alsa_input.usb-*" },
    },
  },
  apply_properties = {
    ["session.suspend-timeout-seconds"] = 0,
  },
})
`

const usbFixConf = `# Written by Linux Mic. Keeps USB microphones from being suspended when
# idle, which makes some of them drop out or come back quiet.
# Delete this file and restart WirePlumber to undo.
monitor.alsa.rules = [
  {
    matches = [
      { node.name = "~alsa_input.usb-.*" }
    ]
    actions = {
      update-props = {
        session.suspend-timeout-seconds = 0
      }
    }
  }
]
`

// usbFixPath returns where the rule goes for the installed WirePlumber:
// Lua scripts for 0.4, SPA-JSON configuration for 0.5 and later.
func usbFixPath() (path, content string) {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	out, _ := exec.Command("wireplumber", "--version").CombinedOutput()
	if strings.Contains(string(out), "libwireplumber 0.4") {
		return filepath.Join(dir, "wireplumber", "main.lua.d", usbFixName+".lua"), usbFixLua
	}
	return filepath.Join(dir, "wireplumber", "wireplumber.conf.d", usbFixName+".conf"), usbFixConf
}

func usbFixInstalled() bool {
	path, _ := usbFixPath()
	_, err := os.Stat(path)
	return err == nil
}

// setUSBFix installs or removes the rule and restarts WirePlumber, which
// applies it (audio pauses for about a second).
func setUSBFix(on bool) error {
	path, content := usbFixPath()
	if on {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return err
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if out, err := exec.Command("systemctl", "--user", "restart", "wireplumber").CombinedOutput(); err != nil {
		return fmt.Errorf("restarting WirePlumber: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
