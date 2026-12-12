# Linux Mic

[![CI](https://github.com/tbdsux/linux-mic/actions/workflows/ci.yml/badge.svg)](https://github.com/tbdsux/linux-mic/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/tbdsux/linux-mic?include_prereleases)](https://github.com/tbdsux/linux-mic/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Linux Mic keeps a USB microphone usable for Discord, and other voice apps, on Linux. It fixes the two usual complaints:

- **"My mic keeps going off."** USB mics drop off the bus, or PipeWire puts them to sleep and they come back silent. Discord then stays attached to a device that no longer exists.
- **"My mic is too low."** Discord's *Automatic Gain Control*, built on WebRTC, turns the system volume of your mic down over time, and nothing turns it back up.

It's a small native desktop app written in Go with [MyGo](https://mygo.run). It uses no cgo and no webview, and sits in your tray.

<p align="center"><img src="docs/screenshot.png" alt="Linux Mic window: microphone picker with a live level meter, volume slider with lock, Clear Mic and auto level switches" width="440"></p>

## Features

| | |
|---|---|
| **Keep it locked** | Puts the mic volume back whenever anything changes it, unmutes the mic, and keeps it the default input. Discord's gain control is undone within about a second. |
| **Survives dropouts** | When the mic disconnects and comes back, it restores your volume and default input and re-attaches Clear Mic. The activity log shows every event. |
| **Clear Mic** | A virtual source made with PipeWire's `module-echo-cancel` and WebRTC. It gives you noise suppression plus a high-pass filter for rumble and hum, and becomes the default input. Discord stays connected to it even while the USB mic is unplugged. |
| **Auto level** | Optional WebRTC automatic gain control on Clear Mic. |
| **Level meter** | Shows what Discord actually hears, with advice: too quiet, good, or clipping. |
| **Keep USB mics awake** | Installs a WirePlumber rule that stops PipeWire from suspending idle USB inputs. It keeps working when the app is closed. |
| **Tray & autostart** | Closing the window keeps the app running in the tray. It can start at login, and only one copy runs at a time. |

## Install

Download the latest release from [Releases](https://github.com/tbdsux/linux-mic/releases). Builds are available for `amd64` and `arm64`.

```sh
# Debian / Ubuntu
sudo apt install ./linux-mic_*_amd64.deb

# Fedora / openSUSE
sudo dnf install ./linux-mic-*.x86_64.rpm

# Any distro, no root: put install.sh and the .tar.gz in one folder, then
sh install.sh            # sh install.sh --uninstall removes it
```

Or build it from source, which needs Go 1.27 or later:

```sh
go install github.com/tbdsux/linux-mic@latest
```

**Requirements:** PipeWire (with `pipewire-pulse`) or PulseAudio, plus `pactl` and `parec` 16 or later. On Debian and Ubuntu those come in `pulseaudio-utils`. Clear Mic also needs PipeWire's WebRTC echo-cancel plugin (`libspa-0.2-modules`), which is installed by default on most desktops.

## Recommended Discord settings

In **User Settings → Voice & Video**:

1. **Input Device:** `Default`, so Discord follows Linux Mic and uses Clear Mic when that's on.
2. **Automatic Gain Control:** off. This is the usual cause of "too low". The lock undoes it anyway.
3. **Noise Suppression:** `None` or `Standard` when Clear Mic is on. Running Krisp on top of it chops words.
4. **Input Sensitivity:** turn off "Automatically determine" and set the threshold just above your background noise.

If your mic still drops out, plug it directly into a port on the computer instead of a hub or front-panel port. Then click **Apply** under *Keep USB mics awake*.

## How it works

Linux Mic doesn't run an audio engine of its own. It drives the sound server through `pactl`:

- `pactl subscribe`, plus a check every 3 seconds as a backup, notices volume changes, mutes, and devices coming and going. Then it puts back whatever drifted from your settings.
- Clear Mic is `module-echo-cancel` with `aec_method=webrtc` and noise suppression plus a high-pass filter. When the USB mic reappears, its capture stream is moved back to the mic with `pactl move-source-output`, so the Clear Mic source itself never goes away.
- The level meter records the input with `parec` at 16 kHz mono and computes peak and RMS levels.
- The USB fix writes `~/.config/wireplumber/main.lua.d/51-linux-mic-usb.lua` on WirePlumber 0.4, or `wireplumber.conf.d/51-linux-mic-usb.conf` on 0.5+, which sets `session.suspend-timeout-seconds = 0` for `alsa_input.usb-*`. Then it restarts WirePlumber.

Settings are stored in `~/.config/linux-mic/settings.json`. When you quit the app, Clear Mic stays loaded until you turn it off or PipeWire restarts.

## Development

```sh
go tool mygo dev                                   # run with live reload
go test ./...                                      # tests: the UI runs headless, no window or audio needed
go tool mygo vet .                                 # MyGo's checks for signal and view mistakes
go tool mygo build -platform linux/amd64,linux/arm64   # packages in build/
```

```
main.go               app, window, tray, single instance
view.go               the UI (package ui, signals)
controller.go         watches the sound server and enforces the settings
settings.go           settings file
usbfix.go             WirePlumber rule
internal/pulse        pactl wrapper
internal/meter        parec level meter
```

### Releasing

CI (`.github/workflows/ci.yml`) runs gofmt, vet, `mygo vet`, the tests (with and without `-race`) and a package build on every push and pull request.

To publish a release, bump `version` in `mygo.json`, commit, and push a matching tag:

```sh
git tag v0.1.0
git push origin v0.1.0
```

`.github/workflows/release.yml` checks that the tag matches `mygo.json` and runs the tests. It then builds the `.deb`, `.rpm` and `.tar.gz` for amd64 and arm64, and publishes a GitHub release with `install.sh`, `SHA256SUMS` and generated notes. A tag with a hyphen, such as `v0.2.0-beta.1`, is published as a prerelease.

## License

[MIT](LICENSE) © 2026 Joshue Abance
