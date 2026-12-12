package dsp

import (
	"math"
	"math/cmplx"
	"math/rand/v2"
	"testing"
)

const rate = 48000

func db(v float64) float64 { return 10 * math.Log10(max(v, 1e-30)) }

func power(x []float64) float64 {
	s := 0.0
	for _, v := range x {
		s += v * v
	}
	return s / float64(len(x))
}

// tonePower measures the power of x at freq Hz, by correlation.
func tonePower(x []float64, freq float64) float64 {
	var re, im float64
	for i, v := range x {
		s, c := math.Sincos(2 * math.Pi * freq * float64(i) / rate)
		re += v * c
		im += v * s
	}
	n := float64(len(x))
	return 2 * (re*re + im*im) / (n * n)
}

func TestFFT(t *testing.T) {
	f := newFFT(64)
	x := make([]complex128, 64)
	orig := make([]complex128, 64)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range x {
		x[i] = complex(r.NormFloat64(), r.NormFloat64())
		orig[i] = x[i]
	}
	// Against the definition.
	want := make([]complex128, 64)
	for k := range want {
		for n, v := range orig {
			want[k] += v * cmplx.Exp(complex(0, -2*math.Pi*float64(k*n)/64))
		}
	}
	f.transform(x, false)
	for k := range x {
		if cmplx.Abs(x[k]-want[k]) > 1e-9 {
			t.Fatalf("bin %d: %v, want %v", k, x[k], want[k])
		}
	}
	f.transform(x, true)
	for i := range x {
		if cmplx.Abs(x[i]-orig[i]) > 1e-12 {
			t.Fatalf("round trip %d: %v, want %v", i, x[i], orig[i])
		}
	}
}

// With no reduction, the denoiser gives back its input, Latency late.
func TestDenoiserTransparent(t *testing.T) {
	d := NewDenoiser(rate)
	d.SetReduction(0)
	r := rand.New(rand.NewPCG(3, 4))
	in := make([]float64, rate)
	for i := range in {
		in[i] = r.NormFloat64() * 0.1
	}
	out := append([]float64(nil), in...)
	for i := 0; i < len(out); i += 480 {
		d.Process(out[i:min(i+480, len(out))])
	}
	for i := Latency + frameSize; i < len(out); i++ {
		if math.Abs(out[i]-in[i-Latency]) > 1e-9 {
			t.Fatalf("sample %d: %v, want %v", i, out[i], in[i-Latency])
		}
	}
}

// Noise goes down by about the reduction asked for, while a tone well
// above it, standing for a voice, keeps its level.
func TestDenoiserReducesNoise(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	const seconds = 6
	noise := make([]float64, seconds*rate)
	for i := range noise {
		noise[i] = r.NormFloat64() * 0.01 // −40 dBFS
	}
	run := func(reduction float64, withTone bool) []float64 {
		d := NewDenoiser(rate)
		d.SetReduction(reduction)
		x := append([]float64(nil), noise...)
		if withTone {
			for i := range x {
				// A 440 Hz tone at −20 dBFS, there half the time, as speech is.
				if (i/(rate/2))%2 == 1 {
					x[i] += 0.1 * math.Sin(2*math.Pi*440*float64(i)/rate)
				}
			}
		}
		for i := 0; i < len(x); i += 480 {
			d.Process(x[i:min(i+480, len(x))])
		}
		return x[2*rate:] // after the tracker settled
	}
	before := db(power(noise[2*rate-Latency : len(noise)-Latency]))
	after := db(power(run(18, false)))
	if got := before - after; got < 12 || got > 22 {
		t.Errorf("noise alone reduced by %.1f dB, want about 18", got)
	}

	out := run(18, true)
	// The tone's level where it plays (its second halves of each second).
	var on []float64
	for i := 0; i+rate/2 <= len(out); i += rate {
		start := i + rate/2 + Latency + 4800 // skip its onset
		if start+rate/4 <= len(out) {
			on = append(on, out[start:start+rate/4]...)
		}
	}
	if loss := db(0.01/2) - db(tonePower(on, 440)); math.Abs(loss) > 1.5 {
		t.Errorf("tone level changed by %.1f dB", -loss)
	}
}

func TestRumbleCut(t *testing.T) {
	measure := func(freq float64) float64 {
		f := newButterworth4(true, rate, 100)
		x := make([]float64, rate)
		for i := range x {
			x[i] = f.process(math.Sin(2 * math.Pi * freq * float64(i) / rate))
		}
		return db(power(x[rate/2:]) / 0.5)
	}
	if g := measure(40); g > -30 {
		t.Errorf("40 Hz at %.1f dB, want under −30", g)
	}
	if g := measure(1000); math.Abs(g) > 0.1 {
		t.Errorf("1 kHz at %.2f dB, want 0", g)
	}
	if g := measure(200); g < -0.5 {
		t.Errorf("200 Hz (a voice's fundamental) at %.2f dB", g)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(rate, -1)
	ceiling := math.Pow(10, -1.0/20)
	peak := 0.0
	for i := 0; i < rate; i++ {
		y := l.process(2 * math.Sin(2*math.Pi*300*float64(i)/rate))
		peak = max(peak, math.Abs(y))
	}
	if peak > ceiling+1e-9 {
		t.Errorf("peak %.3f over the ceiling %.3f", peak, ceiling)
	}
	if peak < 0.85 {
		t.Errorf("peak %.3f: limited far more than needed", peak)
	}
}

// A quiet voice comes up to the target; silence doesn't move the gain.
func TestChainLevelsSpeech(t *testing.T) {
	c := NewChain(rate)
	r := rand.New(rand.NewPCG(7, 8))
	block := make([]float32, 480)
	// Speech-like: 300 ms of a tone, 200 ms of silence, as syllables.
	speaking := func(n int) bool { return n%(rate/2) < rate*3/10 }
	var voiced []float64 // the output while the tone plays
	feed := func(seconds float64, amp float64) {
		voiced = voiced[:0]
		for n := 0; n < int(seconds*rate); n += len(block) {
			for i := range block {
				v := r.NormFloat64() * 0.001 // −60 dBFS noise
				if speaking(n + i) {
					v += amp * math.Sin(2*math.Pi*300*float64(n+i)/rate)
				}
				block[i] = float32(v)
			}
			c.Process(block)
			for i, v := range block {
				// The output is Latency late; skip each syllable's edges.
				at := n + i - Latency - 2400
				if at >= 0 && speaking(at) && speaking(at+4800) {
					voiced = append(voiced, float64(v))
				}
			}
		}
	}
	feed(1, 0) // noise only: the gain must stay put
	if g := c.GainDB(); g != 0 {
		t.Errorf("gain moved to %.1f dB on noise alone", g)
	}
	feed(15, 0.014) // a −40 dBFS RMS voice
	if level := db(power(voiced[len(voiced)-rate/2:])); math.Abs(level-(-20)) > 2.5 {
		t.Errorf("speech leveled to %.1f dBFS, want −20", level)
	}
	g := c.GainDB()
	feed(2, 0)
	if c.GainDB() != g {
		t.Errorf("gain moved from %.1f to %.1f dB in a pause", g, c.GainDB())
	}
}

func BenchmarkChain(b *testing.B) {
	c := NewChain(rate)
	block := make([]float32, 480)
	for i := range block {
		block[i] = float32(0.1 * math.Sin(float64(i)))
	}
	b.SetBytes(int64(len(block) * 4))
	for b.Loop() {
		c.Process(block)
	}
}

// Without noise reduction the chain skips the denoiser, and its delay, and
// still levels speech without pumping up the noise between words.
func TestChainWithoutNoiseReduction(t *testing.T) {
	c := NewChain(rate)
	p := DefaultParams()
	p.NoiseReduction = 0
	c.SetParams(p)
	if c.Latency() > 100 {
		t.Errorf("latency %d samples without the denoiser", c.Latency())
	}
	r := rand.New(rand.NewPCG(9, 10))
	block := make([]float32, 480)
	n := 0
	feed := func(seconds, amp float64) {
		for end := n + int(seconds*rate); n < end; n += len(block) {
			for i := range block {
				v := r.NormFloat64() * 0.003 // −50 dBFS noise
				if (n+i)%(rate/2) < rate*3/10 {
					v += amp * math.Sin(2*math.Pi*300*float64(n+i)/rate)
				}
				block[i] = float32(v)
			}
			c.Process(block)
		}
	}
	feed(3, 0)
	if g := c.GainDB(); g > 1 {
		t.Errorf("gain rose to %.1f dB on noise alone", g)
	}
	feed(15, 0.014) // −40 dBFS voice
	if g := c.GainDB(); math.Abs(g-20) > 3 {
		t.Errorf("gain %.1f dB for a −40 dBFS voice, want about +20", g)
	}
}
