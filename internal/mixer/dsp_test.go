package mixer

import (
	"math"
	"testing"
)

// sine returns n stereo frames: amp on the left channel, the right silent,
// which is how a Scarlett Solo delivers its mic input.
func sine(n int, f, amp float64) []float32 {
	b := make([]float32, n*Channels)
	for i := 0; i < n; i++ {
		b[i*Channels] = float32(amp * math.Sin(2*math.Pi*f*float64(i)/Rate))
	}
	return b
}

func rmsDB(b []float32) float64 {
	var ss float64
	for i := 0; i < len(b); i += Channels {
		ss += float64(b[i]) * float64(b[i])
	}
	return 10 * math.Log10(ss/float64(len(b)/Channels)+1e-30)
}

func flat() MicSettings { return MicSettings{Limit: 12} }

// With every processor off the chain is a wire: the left channel's sine comes
// out on both channels at the same level.
func TestMicChainOffIsTransparent(t *testing.T) {
	c := NewMicChain(Rate, flat())
	b := sine(48000, 440, 0.3)
	in := rmsDB(b)
	c.Process(b)
	if got := rmsDB(b); math.Abs(got-in) > 0.05 {
		t.Errorf("level %.2f dB, want %.2f", got, in)
	}
	if b[1001*Channels] != b[1001*Channels+1] {
		t.Error("the mic was not copied to both channels")
	}
}

// The gate is what keeps keyboard and breath out of Discord: under the
// threshold it closes, over it opens.
func TestMicGate(t *testing.T) {
	s := flat()
	s.Gate = 5 // threshold -47.5 dB
	c := NewMicChain(Rate, s)
	quiet := sine(48000, 440, 0.001) // -63 dB RMS
	c.Process(quiet)
	if got := rmsDB(quiet[24000*Channels:]); got > -90 {
		t.Errorf("quiet noise came through the gate at %.1f dB", got)
	}
	loud := sine(48000, 440, 0.2)
	c.Process(loud)
	if got := rmsDB(loud[4800*Channels:]); math.Abs(got-(-17)) > 0.5 {
		t.Errorf("speech through the open gate at %.1f dB, want about -17", got)
	}
}

// The limiter's ceiling is a promise: no sample over it, whatever goes in.
func TestMicLimiterCeiling(t *testing.T) {
	s := flat()
	s.Limit = -6
	s.Gain = 12
	c := NewMicChain(Rate, s)
	b := sine(48000, 200, 0.9)
	c.Process(b)
	ceil := float32(math.Pow(10, -6.0/20)) + 1e-6
	for i, v := range b {
		if v > ceil || v < -ceil {
			t.Fatalf("sample %d is %.4f, over the -6 dB ceiling %.4f", i, v, ceil)
		}
	}
}

// Each EQ band moves its own part of the spectrum: +6 dB bass lifts 60 Hz by
// about 6 dB and leaves 3 kHz alone.
func TestMicEQBands(t *testing.T) {
	s := flat()
	s.EQOn = true
	s.EQBass = 6
	for _, c := range []struct {
		f    float64
		want float64
	}{{60, 6}, {3000, 0}} {
		ch := NewMicChain(Rate, s)
		b := sine(96000, c.f, 0.1)
		in := rmsDB(b[48000*Channels:])
		ch.Process(b)
		got := rmsDB(b[48000*Channels:]) - in
		if math.Abs(got-c.want) > 0.8 {
			t.Errorf("%v Hz moved %.2f dB, want about %v", c.f, got, c.want)
		}
	}
}

// The compressor brings loud speech down toward quiet speech.
func TestMicCompressorEvensOut(t *testing.T) {
	s := flat()
	s.Comp = 10
	gap := func(s MicSettings) float64 {
		lo, hi := sine(48000, 300, 0.03), sine(48000, 300, 0.6)
		c1, c2 := NewMicChain(Rate, s), NewMicChain(Rate, s)
		c1.Process(lo)
		c2.Process(hi)
		return rmsDB(hi[24000*Channels:]) - rmsDB(lo[24000*Channels:])
	}
	plain, comp := gap(flat()), gap(s)
	if comp > plain-8 {
		t.Errorf("loud-quiet gap %.1f dB compressed vs %.1f plain; want at least 8 dB tighter", comp, plain)
	}
}

// Mute is silence, ramped so it does not click.
func TestMicMute(t *testing.T) {
	s := flat()
	s.Mute = true
	c := NewMicChain(Rate, s)
	b := sine(4800, 440, 0.5)
	c.Process(b)
	c.Process(b)
	for _, v := range b {
		if v != 0 {
			t.Fatalf("muted mic produced %v", v)
		}
	}
}
