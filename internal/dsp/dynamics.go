package dsp

import "math"

// biquad is a second-order IIR filter, from the Audio EQ Cookbook.
type biquad struct {
	b0, b1, b2, a1, a2 float64
	z1, z2             float64
}

func newBiquad(highPass bool, rate, freq, q float64) biquad {
	w0 := 2 * math.Pi * freq / rate
	sin, cos := math.Sincos(w0)
	alpha := sin / (2 * q)
	a0 := 1 + alpha
	var b0, b1 float64
	if highPass {
		b0, b1 = (1+cos)/2, -(1 + cos)
	} else {
		b0, b1 = (1-cos)/2, 1-cos
	}
	return biquad{b0: b0 / a0, b1: b1 / a0, b2: b0 / a0, a1: -2 * cos / a0, a2: (1 - alpha) / a0}
}

func (b *biquad) process(x float64) float64 {
	y := b.b0*x + b.z1
	b.z1 = b.b1*x - b.a1*y + b.z2
	b.z2 = b.b2*x - b.a2*y
	return y
}

// butterworth4 is a fourth-order Butterworth filter (24 dB per octave),
// two biquads with the Q of its pole pairs.
type butterworth4 [2]biquad

func newButterworth4(highPass bool, rate, freq float64) butterworth4 {
	return butterworth4{
		newBiquad(highPass, rate, freq, 0.54119610),
		newBiquad(highPass, rate, freq, 1.30656296),
	}
}

func (f *butterworth4) process(x float64) float64 { return f[1].process(f[0].process(x)) }

// leveler brings speech to a steady loudness: while the denoiser hears a
// voice, it moves its gain slowly towards what brings the voice to the
// target, and between words it holds it, so pauses don't pump the noise up.
type leveler struct {
	gainDB  float64 // the gain it aims for
	current float64 // the gain applied, linear, eased towards gainDB
	ease    float64 // per-sample easing of current
}

const (
	levelerUpDBPerSec   = 3
	levelerDownDBPerSec = 10
	levelerMaxGainDB    = 24
	levelerMinGainDB    = -12
)

func newLeveler(rate float64) leveler {
	return leveler{current: 1, ease: 1 - math.Exp(-1/(0.05*rate))}
}

// update adjusts the gain after a block of seconds whose loudness, before
// the gain, was rmsDB.
func (l *leveler) update(rmsDB, targetDB, seconds float64, voice bool) {
	if !voice {
		return
	}
	want := max(levelerMinGainDB, min(levelerMaxGainDB, targetDB-rmsDB))
	if want > l.gainDB {
		l.gainDB = min(want, l.gainDB+levelerUpDBPerSec*seconds)
	} else {
		l.gainDB = max(want, l.gainDB-levelerDownDBPerSec*seconds)
	}
}

func (l *leveler) process(x float64, on bool) float64 {
	target := 1.0
	if on {
		target = math.Pow(10, l.gainDB/20)
	}
	l.current += (target - l.current) * l.ease
	return x * l.current
}

// limiter keeps peaks under a ceiling: it looks 1.5 ms ahead, so it turns
// the gain down before a peak instead of clipping it.
type limiter struct {
	ceiling float64
	delay   []float64 // the look-ahead line
	need    []float64 // gain each delayed sample needs
	pos     int
	gain    float64
	attack  float64
	release float64
}

func newLimiter(rate, ceilingDB float64) limiter {
	n := int(0.0015 * rate)
	return limiter{
		ceiling: math.Pow(10, ceilingDB/20),
		delay:   make([]float64, n),
		need:    make([]float64, n),
		gain:    1,
		attack:  1 - math.Exp(-1/(0.0003*rate)),
		release: 1 - math.Exp(-1/(0.08*rate)),
	}
}

func (l *limiter) process(x float64) float64 {
	out := l.delay[l.pos]
	l.delay[l.pos] = x
	l.need[l.pos] = 1
	if a := math.Abs(x); a > l.ceiling {
		l.need[l.pos] = l.ceiling / a
	}
	l.pos = (l.pos + 1) % len(l.delay)
	target := 1.0
	for _, g := range l.need {
		target = min(target, g)
	}
	if target < l.gain {
		l.gain += (target - l.gain) * l.attack
	} else {
		l.gain += (target - l.gain) * l.release
	}
	y := out * l.gain
	return max(-l.ceiling, min(l.ceiling, y))
}
