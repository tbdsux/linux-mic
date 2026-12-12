package dsp

import (
	"math"
	"sync/atomic"
)

// Params are the voice filter's settings.
type Params struct {
	// NoiseReduction is how far background noise is turned down, in dB:
	// 0 is off, 10 gentle, 18 medium, 30 strong.
	NoiseReduction float64
	// RumbleCut removes everything under 100 Hz: fans, air conditioning,
	// desk and handling noise. Voices have nearly nothing down there.
	RumbleCut bool
	// AutoLoudness levels speech to TargetDB.
	AutoLoudness bool
	// TargetDB is the speech loudness the leveler aims for, in dBFS RMS.
	TargetDB float64
}

// DefaultParams are a filter suited to most microphones.
func DefaultParams() Params {
	return Params{NoiseReduction: 18, RumbleCut: true, AutoLoudness: true, TargetDB: -20}
}

// Chain is the whole voice filter, mono at one sample rate: rumble cut,
// ultrasonic cut, noise reduction, leveler and limiter. Process runs on
// one goroutine; SetParams may be called from any.
type Chain struct {
	rate     float64
	params   atomic.Pointer[Params]
	rumble   butterworth4
	ultra    butterworth4
	denoiser *Denoiser
	leveler  leveler
	limiter  limiter
	buf      []float64

	denoising bool    // the denoiser ran on the last block
	floorDB   float64 // the noise floor, for voice detection without the denoiser
}

// NewChain returns a filter for audio at rate Hz.
func NewChain(rate int) *Chain {
	r := float64(rate)
	c := &Chain{
		rate:     r,
		rumble:   newButterworth4(true, r, 100),
		ultra:    newButterworth4(false, r, min(16000, 0.45*r)),
		denoiser: NewDenoiser(rate),
		leveler:  newLeveler(r),
		limiter:  newLimiter(r, -1),
		floorDB:  -60,
	}
	p := DefaultParams()
	c.params.Store(&p)
	return c
}

// SetParams changes the filter's settings; the next block uses them.
func (c *Chain) SetParams(p Params) { c.params.Store(&p) }

// Params returns the filter's settings.
func (c *Chain) Params() Params { return *c.params.Load() }

// GainDB is the leveler's current gain.
func (c *Chain) GainDB() float64 { return c.leveler.gainDB }

// Latency is the filter's delay at its current settings, in samples.
func (c *Chain) Latency() int {
	if c.params.Load().NoiseReduction > 0 {
		return Latency + len(c.limiter.delay)
	}
	return len(c.limiter.delay)
}

// Process filters samples in place. Blocks of about 10 ms suit it best.
func (c *Chain) Process(samples []float32) {
	p := c.params.Load()
	if cap(c.buf) < len(samples) {
		c.buf = make([]float64, len(samples))
	}
	buf := c.buf[:len(samples)]
	for i, s := range samples {
		x := float64(s)
		if p.RumbleCut {
			x = c.rumble.process(x)
		}
		buf[i] = c.ultra.process(x)
	}

	// Without noise reduction the denoiser is skipped altogether, which
	// saves its latency: with RNNoise before this filter, say.
	denoise := p.NoiseReduction > 0
	if denoise && !c.denoising {
		c.denoiser = NewDenoiser(int(c.rate)) // drop sound from before it was off
	}
	c.denoising = denoise
	if denoise {
		c.denoiser.SetReduction(p.NoiseReduction)
		c.denoiser.Process(buf)
	}

	var sum float64
	for _, x := range buf {
		sum += x * x
	}
	if len(buf) > 0 {
		seconds := float64(len(buf)) / c.rate
		rmsDB := 10 * math.Log10(max(sum/float64(len(buf)), 1e-12))
		voice := c.denoiser.Voice()
		if !denoise {
			// Follow the quietest level, rising slowly, and take what is
			// 10 dB above it for a voice.
			c.floorDB = min(rmsDB, c.floorDB+1*seconds)
			voice = rmsDB > max(c.floorDB+10, -70)
		}
		c.leveler.update(rmsDB, p.TargetDB, seconds, voice)
	}
	for i, x := range buf {
		x = c.leveler.process(x, p.AutoLoudness)
		samples[i] = float32(c.limiter.process(x))
	}
}
