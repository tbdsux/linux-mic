# Linux Mic

[![CI](https://github.com/tbdsux/linux-mic/actions/workflows/ci.yml/badge.svg)](https://github.com/tbdsux/linux-mic/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/tbdsux/linux-mic?include_prereleases)](https://github.com/tbdsux/linux-mic/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Linux Mic keeps a USB microphone usable for Discord, and other voice apps, on Linux. It fixes the two usual complaints:

- **"My mic keeps going off."** USB mics drop off the bus, or PipeWire puts them to sleep and they come back silent. Discord then stays attached to a device that no longer exists.
- **"My mic is too low."** Discord's *Automatic Gain Control*, built on WebRTC, turns the system volume of your mic down over time, and nothing turns it back up.

- **"My mic sounds bad."** Fans, air conditioning and hiss sit under your voice, and the usual fix, WebRTC or Krisp noise suppression, makes voices sound watery and "digital".

It's a small native desktop app written in Go with [MyGo](https://mygo.run). It has its own voice filter, uses no cgo and no webview, and sits in your tray.

<p align="center"><img src="docs/screenshot.png" alt="Linux Mic window: microphone picker with a live level meter, volume with lock, and the voice filter with noise reduction, rumble cut, auto loudness and hear yourself" width="420"></p>

## Features

| | |
|---|---|
| **Keep it locked** | Puts the mic volume back whenever anything changes it, unmutes the mic, and keeps it the default input. Discord's gain control is undone within about a second. |
| **Survives dropouts** | When the mic disconnects and comes back, it restores your volume and default input and re-attaches the filter. Discord stays connected to the filter's source the whole time. The activity log shows every event. |
| **Linux Mic voice filter** | Its own filter, in pure Go: rumble cut, noise reduction that turns background noise down instead of carving it out, auto loudness and a limiter. Apps record it as **Linux Mic Voice**, the default input. See [the voice filter](#the-voice-filter). |
| **RNNoise filter** | The neural noise remover NoiseTorch uses, set up the way NoiseTorch does it: a virtual mic inside PipeWire that works even with the app closed. It removes noise that comes and goes too: keyboards, clicks, voices in the room. Linux Mic downloads the plugin on request and verifies it. It has an optional voice gate and a room sound mix. See [RNNoise](#rnnoise). |
| **WebRTC filter** | Or PipeWire's WebRTC suppressor (`module-echo-cancel`), with optional WebRTC auto level. |
| **Hear yourself** | Plays what Discord hears to your headphones, so you can tune the filter by ear. |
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

**Requirements:** PipeWire (with `pipewire-pulse`), plus `pactl` and `parec` 16 or later. On Debian and Ubuntu those come in `pulseaudio-utils`. The WebRTC filter also needs PipeWire's WebRTC plugin (`libspa-0.2-modules`), which is installed by default on most desktops. The Linux Mic filter needs nothing more. The RNNoise filter runs on x86-64 with the downloaded plugin, or anywhere with your distribution's `noise-suppression-for-voice` package.

## Recommended Discord settings

In **User Settings → Voice & Video**:

1. **Input Device:** `Default`, or the filter's own mic: `Linux Mic (RNNoise)`, `Linux Mic Voice` or `Clear Mic`. If it's set to the USB mic itself, Discord bypasses every filter.
2. **Automatic Gain Control:** off. This is the usual cause of "too low", and Linux Mic's auto loudness does the job without pumping up the noise.
3. **Noise Suppression:** `None` when a voice filter is on. Krisp or Standard on top of it is a second suppressor, and two chop words and sound robotic.
4. **Input Sensitivity:** turn off "Automatically determine" and set the threshold just above your background noise.

If your mic still drops out, plug it directly into a port on the computer instead of a hub or front-panel port. Then click **Apply** under *Keep USB mics awake*.

## The voice filter

The Linux Mic filter is in [`internal/dsp`](internal/dsp). It runs at 48 kHz mono, about 23 ms behind the mic, and uses under 1% of one CPU core.

1. **Rumble cut:** a 4th-order Butterworth high-pass at 100 Hz. Fans, AC and desk thumps put most of their energy under it, and voices put almost none there.
2. **Ultrasonic cut:** a low-pass at 16 kHz.
3. **Noise reduction:** a short-time Fourier transform (1024-sample frames, 50% overlap, square-root Hann windows) with a Wiener gain per frequency.
   - The noise estimate follows each frequency's minimum power over the last 1.5 s (minimum statistics). It adapts to a fan speeding up, but not to your voice.
   - A decision-directed SNR estimate, plus smoothing of the gains across frequency, avoids the "musical noise" of simple spectral subtraction.
   - The gain never drops below a floor: the *Noise reduction* setting, 18 dB by default. The noise is turned down, not removed, so your voice stays intact.
4. **Auto loudness:** while the filter hears a voice, it moves the gain slowly toward −20 dBFS: up at 3 dB/s, down at 10 dB/s. Between words it holds still.
5. **Limiter:** a −1 dBFS ceiling with 1.5 ms of look-ahead, so nothing clips.

On a real recording of a fifine USB mic with fan noise, the default setting lowered the noise between words from −48 to −66 dBFS, and changed the voice level by 0.1 dB.

## RNNoise

[RNNoise](https://gitlab.xiph.org/xiph/rnnoise) is Xiph's neural network noise suppressor, and the engine inside [NoiseTorch](https://github.com/noisetorch/NoiseTorch). Linux Mic sets it up the way NoiseTorch does, as a virtual microphone made inside PipeWire: **Linux Mic (RNNoise)**. It needs no `setcap`, and it keeps working when Linux Mic is closed. Select it in Discord, or select `Default`.

- **The plugin:** the LADSPA build of [werman/noise-suppression-for-voice](https://github.com/werman/noise-suppression-for-voice). It is GPL-3.0 software, so Linux Mic doesn't ship it.
  - **Download RNNoise** fetches release `v1.22` from GitHub and checks the zip's SHA-256 (`df97df45…f186aa`, as GitHub lists it) and the plugin's (`240234d4…5a90e4`). It keeps only `librnnoise_ladspa.so`, in `~/.local/share/linux-mic/rnnoise/v1.22/`.
  - If your distribution's `noise-suppression-for-voice` package installed it in `/usr/lib/ladspa` (or similar), Linux Mic uses that one instead.
- **How it's loaded:** `module-ladspa-source`, with label `noise_suppressor_mono`, on your mic. When you change a setting, it's applied to the running plugin with `pw-cli set-param`, so the sound isn't interrupted.
- **Voice gate:** RNNoise's VAD threshold. It silences everything RNNoise isn't that sure is a voice, as NoiseTorch's threshold does. It's off by default. It opens 20 ms early and stays open 200 ms after you stop.
- **Room sound:** the plugin's dry mix. It mixes a few percent of the unfiltered sound back in, so your voice sounds less processed.
- **Dropouts:** the virtual mic stays put, so apps keep it. While the USB mic is gone, WirePlumber moves the filter's recording elsewhere, never to the filter itself, because it won't link nodes of one `node.link-group`. When the mic comes back, Linux Mic moves the recording back to it.

On a fifine USB mic with fan noise, RNNoise took the noise floor from −48.5 to −84.7 dBFS. The Linux Mic filter alone reached −66 dBFS.

### Which filters need the app running

| Filter | Lives in | Keeps working when Linux Mic is closed |
|---|---|---|
| RNNoise | PipeWire (`module-ladspa-source`) | yes |
| WebRTC | PipeWire (`module-echo-cancel`) | yes. After a USB dropout, the app is what re-attaches it. |
| Linux Mic | this app (parec → Go → `module-pipe-source`) | no. On quit the app removes its source and hands the default input back to your mic, so apps never sit on a silent device. |

## How it works

Linux Mic drives the sound server through `pactl`; the only audio it processes itself is the voice filter's.

- `pactl subscribe`, plus a check every 3 seconds as a backup, notices volume changes, mutes, and devices coming and going. Then it puts back whatever drifted from your settings.
- Module device names are passed as a single-quoted property list (`source_properties='device.description="Linux Mic Voice"'`). Unquoted, the server cuts the name at the first space, and apps list it as just "Linux".
- **Linux Mic filter:** `parec` records the mic as 32-bit float into the filter, which writes 16-bit PCM into the FIFO of a `module-pipe-source` named `Linux Mic Voice`.
  - The pipe holds at most about 40 ms, and when nothing is recording, the filter drops blocks rather than fall behind.
  - Its recording stream is marked `node.dont-reconnect`. If the mic disconnects, the stream ends instead of being moved to the default input, which is the filter's own output and would make a feedback loop. When the mic comes back, it records again.
- **WebRTC filter:** `module-echo-cancel` with `aec_method=webrtc`. After a dropout, its capture stream is moved back with `pactl move-source-output`.
- **Hear yourself:** `module-loopback` from the filter's source to your output.
- The level meter records what apps hear with `parec` and computes peak and RMS levels.
- The USB fix writes `~/.config/wireplumber/main.lua.d/51-linux-mic-usb.lua` on WirePlumber 0.4, or `wireplumber.conf.d/51-linux-mic-usb.conf` on 0.5+, which sets `session.suspend-timeout-seconds = 0` for `alsa_input.usb-*`. Then it restarts WirePlumber.

Settings are stored in `~/.config/linux-mic/settings.json`. See [which filters need the app running](#which-filters-need-the-app-running).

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
internal/dsp          the voice filter: FFT, denoiser, filters, leveler, limiter
internal/voice        runs the filter: parec → dsp → pipe source
internal/rnnoise      RNNoise plugin: verified download, controls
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
