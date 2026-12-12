package rnnoise

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindControlNode(t *testing.T) {
	dump := `[
  {"id": 30, "info": {"props": {"node.name": "alsa_input.usb-mic"}}},
  {"id": 49, "info": {"props": {"node.name": "input.filter-chain-3484-12", "node.link-group": "filter-chain-3484-12"},
    "params": {"Props": [{"params": ["monitor.channel-volumes", false]}, {"params": ["VAD Threshold (%)", 74, "Dry Mix", 0.0]}]}}},
  {"id": 50, "info": {"props": {"node.name": "input.filter-chain-3484-13", "node.link-group": "filter-chain-3484-13"},
    "params": {"Props": [{"params": ["VAD Threshold (%)", 74]}]}}},
  {"id": 51, "info": {"props": {"node.name": "linuxmic_rnnoise", "node.link-group": "filter-chain-3484-12"}}}
]
[
  {"id": 98, "info": null}
]`
	id, err := findControlNode([]byte(dump), "linuxmic_rnnoise")
	if err != nil || id != 49 {
		t.Fatalf("got %d, %v; want 49", id, err)
	}
	if _, err := findControlNode([]byte(dump), "missing"); err == nil {
		t.Error("found a node for a missing source")
	}
}

func TestControlsArg(t *testing.T) {
	c := Controls{VADThreshold: 50, GraceMS: 200, RetroMS: 20, DryMix: 0.05}
	if got := c.Arg(); got != "control=50,200,20,0,0.05" {
		t.Errorf("got %q", got)
	}
}

// extract keeps only a plugin with the pinned checksum.
func TestExtractRejectsOtherPlugins(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "fake.zip")
	f, _ := os.Create(zipPath)
	zw := zip.NewWriter(f)
	w, _ := zw.Create(zipEntry)
	w.Write([]byte("not the real plugin"))
	zw.Close()
	f.Close()
	if _, err := extract(zipPath, dir); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("got %v, want a checksum error", err)
	}
	if isFile(filepath.Join(dir, fileName)) {
		t.Error("a plugin with the wrong checksum was kept")
	}
}

// The real release, when it was downloaded for a manual check.
func TestExtractRealRelease(t *testing.T) {
	zipPath := os.Getenv("RNNOISE_ZIP")
	if zipPath == "" {
		t.Skip("set RNNOISE_ZIP to the downloaded linux-rnnoise.zip")
	}
	dst, err := extract(zipPath, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !isFile(dst) {
		t.Fatal("no plugin extracted")
	}
}
