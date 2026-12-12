// Package rnnoise finds, downloads and drives the RNNoise LADSPA plugin of
// werman/noise-suppression-for-voice: Xiph's RNNoise neural network noise
// suppressor, the engine NoiseTorch uses. Linux Mic does not ship the
// plugin (it is GPL-3.0); it downloads the upstream release on request,
// checks it against pinned SHA-256 sums, and loads it into PipeWire.
package rnnoise

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// The pinned upstream release.
const (
	Version   = "v1.22"
	URL       = "https://github.com/werman/noise-suppression-for-voice/releases/download/" + Version + "/linux-rnnoise.zip"
	zipSHA256 = "df97df45a4ce81709ec20db75d3f771e4fcad33c5b863d1c29a87e9a49f186aa"
	soSHA256  = "240234d4f3e0a3a5b34be93cac1215248e9446c3b799e6bfa29f9328fd5a90e4"
	zipEntry  = "linux-rnnoise/ladspa/librnnoise_ladspa.so"
	maxZip    = 64 << 20

	// Label is the plugin's mono suppressor.
	Label = "noise_suppressor_mono"
)

const fileName = "librnnoise_ladspa.so"

// systemDirs are where distributions install LADSPA plugins, as Arch's
// and Fedora's noise-suppression-for-voice packages do.
var systemDirs = []string{
	"/usr/lib/ladspa", "/usr/lib64/ladspa", "/usr/local/lib/ladspa",
	"/usr/lib/x86_64-linux-gnu/ladspa", "/usr/lib/aarch64-linux-gnu/ladspa",
}

// Downloadable reports whether the pinned release has a plugin for this
// machine: it is built for x86-64 only.
func Downloadable() bool { return runtime.GOARCH == "amd64" }

func dataDir() string {
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".local", "share")
	}
	return filepath.Join(dir, "linux-mic", "rnnoise", Version)
}

// PluginPath returns the plugin to load: a system one, or the one this app
// downloaded; "" when there is none.
func PluginPath() string {
	for _, dir := range systemDirs {
		if p := filepath.Join(dir, fileName); isFile(p) {
			return p
		}
	}
	if p := filepath.Join(dataDir(), fileName); isFile(p) {
		return p
	}
	return ""
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// Install downloads the pinned release, checks it, and keeps the LADSPA
// plugin from it. progress, which may be nil, hears the bytes downloaded
// and the total (-1 when unknown).
func Install(ctx context.Context, progress func(done, total int64)) (string, error) {
	if !Downloadable() {
		return "", fmt.Errorf("the RNNoise release has no plugin for %s: install your distribution's noise-suppression-for-voice package", runtime.GOARCH)
	}
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	zipFile, err := os.CreateTemp(dir, "download-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(zipFile.Name())
	defer zipFile.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("downloading RNNoise: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading RNNoise: %s", resp.Status)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(zipFile, h), &progressReader{
		r: io.LimitReader(resp.Body, maxZip+1), total: resp.ContentLength, progress: progress,
	})
	if err != nil {
		return "", fmt.Errorf("downloading RNNoise: %w", err)
	}
	if n > maxZip {
		return "", errors.New("downloading RNNoise: the file is far larger than the release")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != zipSHA256 {
		return "", fmt.Errorf("the download does not match RNNoise %s (SHA-256 %s): not installed", Version, got)
	}
	return extract(zipFile.Name(), dir)
}

// extract keeps the plugin of the zip at zipPath in dir, if its SHA-256
// is the pinned one.
func extract(zipPath, dir string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != zipEntry {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		tmp, err := os.CreateTemp(dir, "plugin-*.so")
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		h := sha256.New()
		if _, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(rc, maxZip)); err != nil {
			tmp.Close()
			return "", err
		}
		if err := tmp.Close(); err != nil {
			return "", err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != soSHA256 {
			return "", fmt.Errorf("the plugin in the download does not match RNNoise %s (SHA-256 %s): not installed", Version, got)
		}
		if err := os.Chmod(tmp.Name(), 0o644); err != nil {
			return "", err
		}
		dst := filepath.Join(dir, fileName)
		if err := os.Rename(tmp.Name(), dst); err != nil {
			return "", err
		}
		return dst, nil
	}
	return "", errors.New("the download has no LADSPA plugin")
}

type progressReader struct {
	r        io.Reader
	done     int64
	total    int64
	progress func(done, total int64)
	last     time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.progress != nil && (time.Since(p.last) > 100*time.Millisecond || err != nil) {
		p.last = time.Now()
		p.progress(p.done, p.total)
	}
	return n, err
}

// Controls are the plugin's settings.
type Controls struct {
	// VADThreshold is the voice gate, in percent: below this likelihood of
	// a voice, the plugin outputs silence. 0 turns the gate off.
	VADThreshold float64
	// GraceMS keeps the gate open this long after the voice stops.
	GraceMS float64
	// RetroMS opens the gate this long before the voice starts, delaying
	// the sound by as much, so the starts of words aren't cut.
	RetroMS float64
	// DryMix mixes this much of the unfiltered sound back in, 0 to 1, for
	// a more natural sound.
	DryMix float64
}

// Arg is the module-ladspa-source argument setting the controls, by the
// order of the plugin's control ports.
func (c Controls) Arg() string {
	return fmt.Sprintf("control=%g,%g,%g,0,%g", c.VADThreshold, c.GraceMS, c.RetroMS, c.DryMix)
}

// SetLive changes the controls of the running filter whose source is
// sourceName, without interrupting it.
func SetLive(sourceName string, c Controls) error {
	out, err := exec.Command("pw-dump").Output()
	if err != nil {
		return fmt.Errorf("pw-dump: %w", err)
	}
	id, err := findControlNode(out, sourceName)
	if err != nil {
		return err
	}
	params := fmt.Sprintf(`{ params = [ "VAD Threshold (%%)" %g "VAD Grace Period (ms)" %g "Retroactive VAD Grace (ms)" %g "Dry Mix" %g ] }`,
		c.VADThreshold, c.GraceMS, c.RetroMS, c.DryMix)
	if out, err := exec.Command("pw-cli", "set-param", fmt.Sprint(id), "Props", params).CombinedOutput(); err != nil {
		return fmt.Errorf("pw-cli set-param: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// findControlNode finds, in pw-dump's output, the node holding the
// plugin's controls for the filter whose source is sourceName: the node
// of the same filter-chain (its node.link-group) with a "VAD Threshold"
// parameter.
func findControlNode(dump []byte, sourceName string) (int, error) {
	type object struct {
		ID   int `json:"id"`
		Info *struct {
			Props  map[string]any `json:"props"`
			Params struct {
				Props []struct {
					Params []any `json:"params"`
				} `json:"Props"`
			} `json:"params"`
		} `json:"info"`
	}
	// pw-dump writes an array of objects, and may follow it with arrays of
	// updates, in which info is null for objects that went away.
	var objs []object
	dec := json.NewDecoder(bytes.NewReader(dump))
	for {
		var batch []object
		if err := dec.Decode(&batch); err == io.EOF {
			break
		} else if err != nil {
			return -1, fmt.Errorf("reading pw-dump: %w", err)
		}
		for _, o := range batch {
			if o.Info != nil {
				objs = append(objs, o)
			}
		}
	}
	group := ""
	for _, o := range objs {
		if o.Info.Props["node.name"] == sourceName {
			group, _ = o.Info.Props["node.link-group"].(string)
		}
	}
	if group == "" {
		return -1, fmt.Errorf("no filter node for %s", sourceName)
	}
	for _, o := range objs {
		if g, _ := o.Info.Props["node.link-group"].(string); g != group {
			continue
		}
		for _, p := range o.Info.Params.Props {
			for _, v := range p.Params {
				if v == "VAD Threshold (%)" {
					return o.ID, nil
				}
			}
		}
	}
	return -1, fmt.Errorf("no RNNoise controls for %s", sourceName)
}
