package mixer

import (
	"math"
	"sync/atomic"
)

// MicSettings is the microphone chain's controls, in the units the mic panel
// already shows (the Voicemeeter knob ranges in internal/vm/mic.go), so the
// panel drives either engine without translation.
type MicSettings struct {
	Gain     float64 // dB, -60..+12
	Mute     bool
	Gate     float64 // 0..10: 0 off, 10 cuts everything under about -25 dB
	Comp     float64 // 0..10: 0 off, 10 is 5:1 from -30 dB
	Denoiser float64 // 0..10: how far quiet noise between words is pushed down
	EQOn     bool
	EQBass   float64 // dB, low shelf at 120 Hz
	EQMid    float64 // dB, peak at 1.5 kHz
	EQHigh   float64 // dB, high shelf at 6 kHz
	Limit    float64 // dB ceiling, -40..+12; +12 is effectively off
	Channel  string  // "left", "right", "both": which input channel is the mic
}

// MicChain processes the microphone in place, one capture packet at a time,
// on the capture thread. Settings swap atomically; the filters re-design
// when they change.
type MicChain struct {
	rate     float64
	settings atomic.Pointer[MicSettings]
	applied  MicSettings

	gateEnv, gateGain float64
	gateHold          int
	compEnv           float64
	limGain           float64
	floor             float64 // the denoiser's running noise floor, linear RMS
	noiseEnv          float64
	eq                [3]biquad
	eqReady           bool
	gainCur           float64
}

// NewMicChain builds a chain at rate with the given settings.
func NewMicChain(rate int, s MicSettings) *MicChain {
	c := &MicChain{rate: float64(rate), limGain: 1, gateGain: 1, floor: 1e-4}
	c.Set(s)
	if !s.Mute {
		c.gainCur = float64(DBToLinear(s.Gain))
	}
	return c
}

// Set swaps in new settings; safe from any goroutine.
func (c *MicChain) Set(s MicSettings) { c.settings.Store(&s) }

// Settings returns the settings in force.
func (c *MicChain) Settings() MicSettings { return *c.settings.Load() }

type biquad struct{ b0, b1, b2, a1, a2, z1, z2 float64 }

func (q *biquad) run(x float64) float64 {
	y := q.b0*x + q.z1
	q.z1 = q.b1*x - q.a1*y + q.z2
	q.z2 = q.b2*x - q.a2*y
	return y
}

// RBJ Audio EQ Cookbook shelves and peak (S = 1 shelves, Q given for peak).
func shelf(rate, f, db float64, high bool) biquad {
	A := math.Pow(10, db/40)
	w := 2 * math.Pi * f / rate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / 2 * math.Sqrt2 // S = 1
	sq := 2 * math.Sqrt(A) * alpha
	var b0, b1, b2, a0, a1, a2 float64
	if !high {
		b0 = A * ((A + 1) - (A-1)*cw + sq)
		b1 = 2 * A * ((A - 1) - (A+1)*cw)
		b2 = A * ((A + 1) - (A-1)*cw - sq)
		a0 = (A + 1) + (A-1)*cw + sq
		a1 = -2 * ((A - 1) + (A+1)*cw)
		a2 = (A + 1) + (A-1)*cw - sq
	} else {
		b0 = A * ((A + 1) + (A-1)*cw + sq)
		b1 = -2 * A * ((A - 1) + (A+1)*cw)
		b2 = A * ((A + 1) + (A-1)*cw - sq)
		a0 = (A + 1) - (A-1)*cw + sq
		a1 = 2 * ((A - 1) - (A+1)*cw)
		a2 = (A + 1) - (A-1)*cw - sq
	}
	return biquad{b0: b0 / a0, b1: b1 / a0, b2: b2 / a0, a1: a1 / a0, a2: a2 / a0}
}

func peak(rate, f, db, q float64) biquad {
	A := math.Pow(10, db/40)
	w := 2 * math.Pi * f / rate
	cw, sw := math.Cos(w), math.Sin(w)
	alpha := sw / (2 * q)
	a0 := 1 + alpha/A
	return biquad{
		b0: (1 + alpha*A) / a0, b1: -2 * cw / a0, b2: (1 - alpha*A) / a0,
		a1: -2 * cw / a0, a2: (1 - alpha/A) / a0,
	}
}

func coef(rate, ms float64) float64 {
	if ms <= 0 {
		return 0
	}
	return math.Exp(-1 / (rate * ms / 1000))
}

// Process runs the chain over interleaved stereo frames in place: the mic is
// taken from the configured channel (or both, averaged) and written to both.
func (c *MicChain) Process(buf []float32) {
	s := *c.settings.Load()
	if s.EQBass != c.applied.EQBass || s.EQMid != c.applied.EQMid || s.EQHigh != c.applied.EQHigh || !c.eqReady {
		z := c.eq
		c.eq[0] = shelf(c.rate, 120, s.EQBass, false)
		c.eq[1] = peak(c.rate, 1500, s.EQMid, 0.8)
		c.eq[2] = shelf(c.rate, 6000, s.EQHigh, true)
		if c.eqReady { // keep filter state across a redesign: no click
			for i := range c.eq {
				c.eq[i].z1, c.eq[i].z2 = z[i].z1, z[i].z2
			}
		}
		c.eqReady = true
	}
	c.applied = s

	gainT := float64(DBToLinear(s.Gain))
	if s.Mute {
		gainT = 0
	}
	n := len(buf) / Channels
	gStep := (gainT - c.gainCur) / float64(max(n, 1))

	// Gate: threshold from the knob, 1 ms open, 200 ms hold, 150 ms close.
	gateOn := s.Gate > 0.05
	gateThr := math.Pow(10, (-70+4.5*s.Gate)/20)
	gAtk, gRel := coef(c.rate, 1), coef(c.rate, 150)
	holdN := int(c.rate * 0.2)
	envA, envR := coef(c.rate, 0.5), coef(c.rate, 50)

	// Compressor: ratio 1..5, threshold -10..-30 dB, half the reduction at
	// threshold given back as make-up.
	compOn := s.Comp > 0.05
	ratio := 1 + 0.4*s.Comp
	thrDB := -10 - 2*s.Comp
	makeUp := math.Pow(10, -thrDB*(1-1/ratio)*0.5/20)
	cAtk, cRel := coef(c.rate, 10), coef(c.rate, 150)

	// Denoiser: a downward expander under a learned noise floor - quiet
	// steady noise between words is pushed down by up to 2 dB per knob step.
	// It does not touch noise UNDER speech; that needs a spectral method this
	// build does not have.
	dnOn := s.Denoiser > 0.05
	dnRange := math.Pow(10, -2*s.Denoiser/20)
	nA, nR := coef(c.rate, 5), coef(c.rate, 80)

	ceiling := math.Pow(10, s.Limit/20) * 0.9999 // under, after float32 rounding
	lRel := coef(c.rate, 50)

	for i := 0; i < n; i++ {
		var x float64
		l, r := float64(buf[i*Channels]), float64(buf[i*Channels+1])
		switch s.Channel {
		case "right":
			x = r
		case "both":
			x = (l + r) * 0.5
		default:
			x = l
		}
		c.gainCur += gStep
		x *= c.gainCur

		ax := math.Abs(x)
		if gateOn {
			if ax > c.gateEnv {
				c.gateEnv = envA*c.gateEnv + (1-envA)*ax
			} else {
				c.gateEnv = envR*c.gateEnv + (1-envR)*ax
			}
			target := 0.0
			if c.gateEnv >= gateThr {
				target, c.gateHold = 1, holdN
			} else if c.gateHold > 0 {
				target = 1
				c.gateHold--
			}
			if target > c.gateGain {
				c.gateGain = gAtk*c.gateGain + (1-gAtk)*target
			} else {
				c.gateGain = gRel*c.gateGain + (1-gRel)*target
			}
			x *= c.gateGain
		}

		if dnOn {
			if ax > c.noiseEnv {
				c.noiseEnv = nA*c.noiseEnv + (1-nA)*ax
			} else {
				c.noiseEnv = nR*c.noiseEnv + (1-nR)*ax
			}
			// The floor creeps up slowly and falls fast: it follows the
			// quietest steady level, not speech.
			if c.noiseEnv < c.floor {
				c.floor = 0.999*c.floor + 0.001*c.noiseEnv
			} else {
				c.floor *= 1.00001
			}
			knee := c.floor * 2
			if c.noiseEnv < knee {
				t := c.noiseEnv / knee
				x *= dnRange + (1-dnRange)*t*t
			}
		}

		if compOn {
			ax := math.Abs(x)
			if ax > c.compEnv {
				c.compEnv = cAtk*c.compEnv + (1-cAtk)*ax
			} else {
				c.compEnv = cRel*c.compEnv + (1-cRel)*ax
			}
			g := 1.0
			if c.compEnv > 1e-9 {
				over := 20*math.Log10(c.compEnv) - thrDB
				if over > 0 {
					g = math.Pow(10, -over*(1-1/ratio)/20)
				}
			}
			x *= g * makeUp
		}

		if s.EQOn {
			for k := range c.eq {
				x = c.eq[k].run(x)
			}
		}

		// Limiter: instant attack, 50 ms release, never above the ceiling.
		// Release first, then clamp, so the released gain is never applied
		// to a sample it would push over the ceiling.
		c.limGain = lRel*c.limGain + (1 - lRel)
		if a := math.Abs(x) * c.limGain; a > ceiling {
			c.limGain = ceiling / math.Abs(x)
		}
		x *= c.limGain

		v := float32(x)
		buf[i*Channels], buf[i*Channels+1] = v, v
	}
	c.gainCur = gainT
}
