// Package voice runs Linux Mic's own voice filter: it records the
// microphone with parec, filters it with package dsp, and writes it into
// the FIFO of a module-pipe-source, the "Linux Mic Voice" source that apps
// record from.
package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/tbdsux/linux-mic/internal/dsp"
)

const (
	// Rate is the sample rate of the filter and of the source it feeds.
	Rate  = 48000
	block = Rate / 100 // 10 ms
)

// Engine filters one microphone into one FIFO at a time, recording again
// when the microphone comes back from a disconnect.
type Engine struct {
	chain *dsp.Chain

	mu     sync.Mutex
	mic    string
	fifo   string
	cancel context.CancelFunc
	gen    int

	// OnError hears why recording stopped, as when the microphone is
	// unplugged; it may be nil.
	OnError func(error)
}

// New returns a stopped engine.
func New() *Engine { return &Engine{chain: dsp.NewChain(Rate)} }

// SetParams changes the filter's settings at once.
func (e *Engine) SetParams(p dsp.Params) { e.chain.SetParams(p) }

// Run filters mic into fifo, until Stop or another Run; it returns at once.
// Running the same mic and fifo again changes nothing.
func (e *Engine) Run(mic, fifo string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if mic == e.mic && fifo == e.fifo && e.cancel != nil {
		return
	}
	e.startLocked(mic, fifo)
}

// Restart records again at once, as after the microphone reconnected or
// the source was made anew.
func (e *Engine) Restart() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.startLocked(e.mic, e.fifo)
	}
}

// Stop stops filtering.
func (e *Engine) Stop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.mic, e.fifo = "", ""
}

func (e *Engine) startLocked(mic, fifo string) {
	if e.cancel != nil {
		e.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.mic, e.fifo, e.cancel = mic, fifo, cancel
	e.gen++
	gen := e.gen
	go func() {
		for ctx.Err() == nil {
			err := e.runOnce(ctx, mic, fifo, gen)
			if ctx.Err() != nil {
				return
			}
			if err != nil && e.OnError != nil {
				e.OnError(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
}

// runOnce filters until parec stops, as it does when the microphone goes.
// Only one generation runs the chain at a time.
func (e *Engine) runOnce(ctx context.Context, mic, fifo string, gen int) error {
	out, err := openFIFO(fifo)
	if err != nil {
		return err
	}
	defer unix.Close(out)

	cmd := exec.CommandContext(ctx, "parec",
		"--device="+mic,
		"--client-name=Linux Mic",
		"--stream-name=Voice filter",
		// Never moved to another source when the microphone goes away:
		// the default source is the filter's own output, and recording it
		// would feed the filter back into itself.
		"--property=node.dont-reconnect=true",
		"--property=media.role=phone",
		"--raw", "--format=float32le", "--rate=48000", "--channels=1",
		"--latency-msec=10",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()

	in := make([]byte, block*4)
	samples := make([]float32, block)
	pcm := make([]byte, block*2)
	for {
		if _, err := io.ReadFull(stdout, in); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("the microphone stopped sending sound")
		}
		for i := range samples {
			samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(in[4*i:]))
		}
		e.mu.Lock()
		current := gen == e.gen
		if current {
			// Under the lock: a run being replaced never filters at the
			// same time as its replacement.
			e.chain.Process(samples)
		}
		e.mu.Unlock()
		if !current {
			return nil
		}
		for i, s := range samples {
			v := int16(max(-32768, min(32767, math.Round(float64(s)*32767))))
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(v))
		}
		// A full pipe means nothing is recording the source: drop the
		// block rather than fall behind.
		if _, err := unix.Write(out, pcm); err != nil && !errors.Is(err, unix.EAGAIN) {
			return err
		}
	}
}

// openFIFO opens the source's FIFO for writing without blocking, and
// shrinks its buffer to a page (about 40 ms of sound), so that the sound
// that waits in it while nothing records is never more than that late.
//
// It returns a raw descriptor: an *os.File would wait for room in the pipe,
// where the engine wants to drop the block.
func openFIFO(path string) (int, error) {
	if fi, err := os.Stat(path); err != nil {
		return -1, err
	} else if fi.Mode()&os.ModeNamedPipe == 0 {
		return -1, errors.New(path + " is not a FIFO")
	}
	// Read-write, so opening never waits for the reader and writing never
	// fails when the source closes its end for a moment.
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETPIPE_SZ, 4096)
	return fd, nil
}
