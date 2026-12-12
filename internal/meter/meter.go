// Package meter measures the level of a source by recording it with parec,
// 16 kHz mono, and computing the peak and RMS of every 50 ms frame.
package meter

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"os/exec"
	"sync"
	"time"
)

// Floor is the quietest level reported, in dBFS: silence reads as Floor.
const Floor = -60.0

const (
	rate      = 16000
	frameSize = rate / 20 // 50 ms
)

// Level is the loudness of one frame, in dBFS (0 is full scale).
type Level struct {
	PeakDB float64
	RMSDB  float64
}

// Measure computes the level of 16-bit samples.
func Measure(samples []int16) Level {
	if len(samples) == 0 {
		return Level{Floor, Floor}
	}
	var peak, sum float64
	for _, s := range samples {
		v := math.Abs(float64(s) / 32768)
		peak = max(peak, v)
		sum += v * v
	}
	return Level{toDB(peak), toDB(math.Sqrt(sum / float64(len(samples))))}
}

func toDB(v float64) float64 {
	if v <= 0 {
		return Floor
	}
	return max(Floor, min(0, 20*math.Log10(v)))
}

// Meter follows one source at a time, restarting parec when it exits, as it
// does when a USB microphone disconnects.
type Meter struct {
	onLevel func(Level)

	mu     sync.Mutex
	device string
	cancel context.CancelFunc
}

// New returns a meter calling onLevel from its own goroutine, about 20 times
// a second while a source is followed.
func New(onLevel func(Level)) *Meter { return &Meter{onLevel: onLevel} }

// Follow measures device, a source name; "" stops measuring.
func (m *Meter) Follow(device string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if device == m.device {
		return
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.device = device
	if device == "" {
		m.onLevel(Level{Floor, Floor})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	go m.run(ctx, device)
}

// Restart records the followed source anew: the server moves a stream to
// another source when its own goes away, so a microphone that comes back
// must be followed again.
func (m *Meter) Restart() {
	m.mu.Lock()
	d := m.device
	m.mu.Unlock()
	m.Follow("")
	m.Follow(d)
}

// Stop stops measuring.
func (m *Meter) Stop() { m.Follow("") }

func (m *Meter) run(ctx context.Context, device string) {
	for ctx.Err() == nil {
		m.record(ctx, device)
		m.onLevel(Level{Floor, Floor})
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (m *Meter) record(ctx context.Context, device string) {
	cmd := exec.CommandContext(ctx, "parec",
		"--device="+device,
		"--client-name=Linux Mic",
		"--stream-name=Level meter",
		"--raw", "--format=s16le", "--rate=16000", "--channels=1",
		"--latency-msec=50",
		// Stop, rather than be moved to another source, when this one
		// goes: the meter must never measure the wrong microphone.
		"--property=node.dont-reconnect=true",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	defer cmd.Wait()
	buf := make([]byte, frameSize*2)
	samples := make([]int16, frameSize)
	for {
		if _, err := io.ReadFull(stdout, buf); err != nil {
			return
		}
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(buf[2*i:]))
		}
		m.onLevel(Measure(samples))
	}
}
