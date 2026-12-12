package dsp

import "math"

// The denoiser works on 1024-sample frames (21 ms at 48 kHz) every 512
// samples, with square-root Hann windows on both sides, which add up to
// exactly the input when no bin is changed.
const (
	frameSize = 1024
	hopSize   = frameSize / 2
	bins      = frameSize/2 + 1

	// Latency is the delay of the denoiser, in samples.
	Latency = frameSize
)

const (
	psdSmoothing  = 0.7  // smoothing of the power spectrum, for the noise tracker
	minWindow     = 48   // frames per half of the noise tracker's window (~0.5 s)
	noiseBias     = 2.0  // minima of a smoothed spectrum sit below the noise's mean
	ddAlpha       = 0.97 // weight of the last frame in the a priori SNR
	startupFrames = 20   // frames averaged as noise before the tracker has a window
)

// Denoiser lowers stationary background noise (fans, air conditioning,
// hiss, hum) with a Wiener filter whose noise estimate follows the
// minimum of each frequency's power over the last 1.5 s, as minimum
// statistics trackers do. Its gain never falls below a floor, so the
// noise is turned down rather than cut out: cutting it out is what makes
// suppressors sound watery and "digital".
type Denoiser struct {
	fft     *fft
	win     [frameSize]float64
	in      [frameSize]float64
	acc     [frameSize]float64
	ready   [hopSize]float64
	pending [hopSize]float64
	pos     int
	buf     []complex128

	psd, minCur, minPrev, noise, prevClean, gain, smoothed [bins]float64
	frames                                                 int

	floor  float64 // the lowest gain; 1 passes everything
	voice  bool    // the last frame held speech
	lo, hi int     // bins of the speech band, for voice detection
}

// NewDenoiser returns a denoiser for audio at rate Hz.
func NewDenoiser(rate int) *Denoiser {
	d := &Denoiser{fft: newFFT(frameSize), buf: make([]complex128, frameSize), floor: 1}
	for i := range d.win {
		d.win[i] = math.Sqrt(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/frameSize))
	}
	binHz := float64(rate) / frameSize
	d.lo, d.hi = int(300/binHz), min(bins-1, int(4000/binHz))
	return d
}

// SetReduction sets how far noise is turned down, in dB: 0 passes the
// input unchanged, 30 is very strong.
func (d *Denoiser) SetReduction(db float64) {
	d.floor = math.Pow(10, -max(0, db)/20)
}

// Voice reports whether the last frame held more than background noise.
func (d *Denoiser) Voice() bool { return d.voice }

// Process denoises x in place, delaying it by Latency samples.
func (d *Denoiser) Process(x []float64) {
	for i, v := range x {
		x[i] = d.ready[d.pos]
		d.pending[d.pos] = v
		d.pos++
		if d.pos == hopSize {
			d.frame()
			d.pos = 0
		}
	}
}

func (d *Denoiser) frame() {
	copy(d.in[:], d.in[hopSize:])
	copy(d.in[frameSize-hopSize:], d.pending[:])
	for i := range d.buf {
		d.buf[i] = complex(d.in[i]*d.win[i], 0)
	}
	d.fft.transform(d.buf, false)
	d.frames++

	var bandPower, bandNoise float64
	for k := 0; k < bins; k++ {
		c := d.buf[k]
		p := real(c)*real(c) + imag(c)*imag(c)
		if d.frames == 1 {
			d.psd[k], d.minCur[k], d.minPrev[k], d.noise[k] = p, p, p, p
		}
		d.psd[k] = psdSmoothing*d.psd[k] + (1-psdSmoothing)*p
		d.minCur[k] = min(d.minCur[k], d.psd[k])
		if d.frames <= startupFrames {
			// No window of minima yet: take the start as noise.
			d.noise[k] += (d.psd[k] - d.noise[k]) / float64(d.frames)
		} else {
			d.noise[k] = noiseBias * min(d.minCur[k], d.minPrev[k])
		}
		n := max(d.noise[k], 1e-14)

		gamma := p / n // a posteriori SNR
		xi := ddAlpha*d.prevClean[k]/n + (1-ddAlpha)*max(gamma-1, 0)
		d.gain[k] = max(xi/(1+xi), d.floor)
		if k >= d.lo && k <= d.hi {
			bandPower += p
			bandNoise += n
		}
	}
	if d.frames%minWindow == 0 {
		d.minPrev, d.minCur = d.minCur, d.psd
	}
	// A voice: the speech band 6 dB or more above its noise.
	d.voice = bandPower > 4*bandNoise

	// Smooth the gains across frequency: lone bins switching on and off
	// are the "musical noise" of spectral suppressors.
	for k := 0; k < bins; k++ {
		l, r := d.gain[max(k-1, 0)], d.gain[min(k+1, bins-1)]
		d.smoothed[k] = 0.25*l + 0.5*d.gain[k] + 0.25*r
	}
	for k := 0; k < bins; k++ {
		g := d.smoothed[k]
		c := d.buf[k]
		d.prevClean[k] = g * g * (real(c)*real(c) + imag(c)*imag(c))
		d.buf[k] = c * complex(g, 0)
		if k > 0 && k < frameSize/2 {
			d.buf[frameSize-k] *= complex(g, 0)
		}
	}

	d.fft.transform(d.buf, true)
	for i := range d.acc {
		d.acc[i] += real(d.buf[i]) * d.win[i]
	}
	copy(d.ready[:], d.acc[:hopSize])
	copy(d.acc[:], d.acc[hopSize:])
	clear(d.acc[frameSize-hopSize:])
}
