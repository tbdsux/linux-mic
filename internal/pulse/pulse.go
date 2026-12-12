// Package pulse talks to the PulseAudio server (PipeWire's pipewire-pulse on
// modern desktops) through the pactl command line tool, which every
// PipeWire/PulseAudio desktop has. It needs pactl 16 or later for JSON output.
package pulse

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Source is a capture device: a microphone, a monitor of an output, or a
// virtual source made by a module.
type Source struct {
	Index       int
	Name        string
	Description string
	State       string // RUNNING, IDLE, SUSPENDED
	VolumePct   int    // average of the channels, 100 = 0 dB
	Mute        bool
	Monitor     bool   // a monitor of an output: never a microphone
	Card        string // device.name of the card, as alsa_card.usb-…; "" for virtual sources
	OwnerModule int    // -1 when no module owns it
}

// Physical reports whether the source is a real input device.
func (s Source) Physical() bool { return !s.Monitor && s.Card != "" && s.OwnerModule < 0 }

// Module is a loaded server module.
type Module struct {
	Index    int
	Name     string
	Argument string
}

// SourceOutput is a stream recording from a source.
type SourceOutput struct {
	Index       int
	Source      int
	OwnerModule int
	NodeName    string
	AppName     string
}

const noModule = 4294967295 // PA_INVALID_INDEX

var timeout = 5 * time.Second

func pactl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pactl", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("pactl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("pactl %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

type jsonVolume map[string]struct {
	ValuePercent string `json:"value_percent"`
}

func (v jsonVolume) percent() int {
	if len(v) == 0 {
		return 0
	}
	sum := 0
	for _, ch := range v {
		n, _ := strconv.Atoi(strings.TrimSuffix(ch.ValuePercent, "%"))
		sum += n
	}
	return (sum + len(v)/2) / len(v)
}

type jsonSource struct {
	Index         int               `json:"index"`
	State         string            `json:"state"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	OwnerModule   json.RawMessage   `json:"owner_module"`
	Mute          bool              `json:"mute"`
	Volume        jsonVolume        `json:"volume"`
	MonitorSource string            `json:"monitor_source"`
	Properties    map[string]string `json:"properties"`
}

// ParseSources decodes the output of `pactl -f json list sources`.
func ParseSources(data []byte) ([]Source, error) {
	var raw []jsonSource
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decoding sources: %w", err)
	}
	out := make([]Source, 0, len(raw))
	for _, r := range raw {
		s := Source{
			Index:       r.Index,
			Name:        r.Name,
			Description: r.Description,
			State:       r.State,
			VolumePct:   r.Volume.percent(),
			Mute:        r.Mute,
			Monitor:     r.MonitorSource != "" || r.Properties["device.class"] == "monitor",
			OwnerModule: parseIndex(r.OwnerModule),
		}
		if strings.HasPrefix(r.Properties["device.api"], "alsa") || r.Properties["device.name"] != "" {
			s.Card = r.Properties["device.name"]
		}
		if s.Description == "" {
			s.Description = r.Properties["node.description"]
		}
		if s.Description == "" {
			s.Description = s.Name
		}
		out = append(out, s)
	}
	return out, nil
}

// parseIndex reads an index pactl prints as a number or a quoted number,
// returning -1 for none.
func parseIndex(raw json.RawMessage) int {
	str := strings.Trim(string(raw), `"`)
	if str == "" || str == "null" {
		return -1
	}
	n, err := strconv.ParseInt(str, 10, 64)
	if err != nil || n == noModule {
		return -1
	}
	return int(n)
}

// Sources lists every source.
func Sources() ([]Source, error) {
	out, err := pactl("-f", "json", "list", "sources")
	if err != nil {
		return nil, err
	}
	return ParseSources(out)
}

// DefaultSource returns the name of the default source.
func DefaultSource() (string, error) {
	out, err := pactl("get-default-source")
	return strings.TrimSpace(string(out)), err
}

// SetDefaultSource makes name the default source.
func SetDefaultSource(name string) error {
	_, err := pactl("set-default-source", name)
	return err
}

// SetVolume sets every channel of the source to pct percent.
func SetVolume(name string, pct int) error {
	_, err := pactl("set-source-volume", name, strconv.Itoa(pct)+"%")
	return err
}

// SetMute mutes or unmutes the source.
func SetMute(name string, mute bool) error {
	v := "0"
	if mute {
		v = "1"
	}
	_, err := pactl("set-source-mute", name, v)
	return err
}

// Modules lists the loaded modules. pactl's JSON output leaves out module
// indexes, so this reads the short listing: one "index\tname\targument" line
// per module, where PipeWire's own modules may continue their argument on
// further lines, which don't start with an index.
func Modules() ([]Module, error) {
	out, err := pactl("list", "modules", "short")
	if err != nil {
		return nil, err
	}
	return ParseModules(string(out)), nil
}

// ParseModules decodes the output of `pactl list modules short`.
func ParseModules(out string) []Module {
	var mods []Module
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		m := Module{Index: n, Name: f[1]}
		if len(f) == 3 {
			m.Argument = strings.TrimSpace(f[2])
		}
		mods = append(mods, m)
	}
	return mods
}

// LoadModule loads a module and returns its index.
func LoadModule(name string, args ...string) (int, error) {
	out, err := pactl(append([]string{"load-module", name}, args...)...)
	if err != nil {
		return -1, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return -1, fmt.Errorf("load-module %s: unexpected reply %q", name, out)
	}
	return n, nil
}

// UnloadModule unloads the module of index id.
func UnloadModule(id int) error {
	_, err := pactl("unload-module", strconv.Itoa(id))
	return err
}

// SourceOutputs lists the streams recording from sources.
func SourceOutputs() ([]SourceOutput, error) {
	out, err := pactl("-f", "json", "list", "source-outputs")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Index       int               `json:"index"`
		Source      int               `json:"source"`
		OwnerModule json.RawMessage   `json:"owner_module"`
		Properties  map[string]string `json:"properties"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decoding source outputs: %w", err)
	}
	outs := make([]SourceOutput, 0, len(raw))
	for _, r := range raw {
		outs = append(outs, SourceOutput{
			Index:       r.Index,
			Source:      r.Source,
			OwnerModule: parseIndex(r.OwnerModule),
			NodeName:    r.Properties["node.name"],
			AppName:     r.Properties["application.name"],
		})
	}
	return outs, nil
}

// MoveSourceOutput moves a recording stream to another source.
func MoveSourceOutput(index int, source string) error {
	_, err := pactl("move-source-output", strconv.Itoa(index), source)
	return err
}

// Subscribe runs `pactl subscribe` until ctx ends or the server goes away,
// calling onEvent with each event line, as "Event 'change' on source #872".
func Subscribe(ctx context.Context, onEvent func(line string)) error {
	cmd := exec.CommandContext(ctx, "pactl", "subscribe")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		onEvent(sc.Text())
	}
	return cmd.Wait()
}
