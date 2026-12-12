package meter

import (
	"math"
	"testing"
)

func TestMeasure(t *testing.T) {
	if l := Measure(make([]int16, 800)); l.PeakDB != Floor || l.RMSDB != Floor {
		t.Errorf("silence: %+v", l)
	}
	// A full-scale square wave peaks and averages at 0 dBFS.
	sq := make([]int16, 800)
	for i := range sq {
		sq[i] = 32767
		if i%2 == 1 {
			sq[i] = -32768
		}
	}
	if l := Measure(sq); l.PeakDB < -0.01 || l.RMSDB < -0.01 {
		t.Errorf("full scale: %+v", l)
	}
	// A sine at half scale peaks at −6 dB, with an RMS 3 dB lower.
	sine := make([]int16, 1600)
	for i := range sine {
		sine[i] = int16(16384 * math.Sin(2*math.Pi*float64(i)/32))
	}
	l := Measure(sine)
	if math.Abs(l.PeakDB+6.02) > 0.1 || math.Abs(l.RMSDB+9.03) > 0.1 {
		t.Errorf("half-scale sine: %+v", l)
	}
}
