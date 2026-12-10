package mixer

import (
	"math"
	"sync/atomic"
)

// Edge joins two clocks: a producer writes frames into Ring at its rate, a
// consumer pulls them at its own through Pull, which resamples by whatever
// tiny ratio keeps the ring at Target frames.
//
// That ratio is the whole drift story. Two devices that both say 48 kHz
// disagree by tens to hundreds of parts per million; left alone, the ring
// between them fills until it overflows (a click, then a growing delay) or
// empties until it runs dry (a click every few minutes). Windows offers
// RATEADJUST for the same job on render streams; doing it here covers
// capture and process streams as well, and is testable without a device.
type Edge struct {
	Ring *Ring

	nominal float64 // input frames per output frame when both clocks are true
	inRate  float64
	target  float64 // frames

	// Consumer-side state: only Pull touches these.
	started bool
	pos     float64       // fraction of the way from h[1] to h[2]
	h       [4][2]float32 // x[-1], x0, x1, x2
	pend    []float32     // frames read from Ring, not yet consumed
	pendN   atomic.Int64  // len(pend)/Channels, mirrored atomically for Fill()
	avg     float64       // smoothed fill, frames
	integ   float64
	step    float64
	fadeIn  int // remaining samples in resume fade-in ramp (prevents click)

	underruns atomic.Uint64
	resets    atomic.Uint64
	ratioPPM  atomic.Int64

	// Producer-side stamps: when the last packet landed and how big it was.
	// They let the consumer see the fill a steady producer WOULD have left,
	// not a sawtooth. Without them, a 10 ms packet read by a 5 ms block is
	// sampled at two points per tooth, and as the two clocks slide past each
	// other the average of those two points wanders by a quarter of a packet
	// over half a minute - measured in the first run of
	// TestEdgeHoldsFillAgainstFastProducer, where the learned drift settled
	// 70 ppm wrong.
	lastWrite atomic.Int64 // ns, the producer's clock
	lastPkt   atomic.Int64 // frames
}

// Push is the producer's write: queue interleaved frames at now (ns, any
// monotonic clock both sides share). Returns how many fitted.
func (e *Edge) Push(src []float32, now int64) int {
	n := e.Ring.Write(src)
	e.stamp(n, now)
	return n
}

// PushSilence queues n silent frames at now.
func (e *Edge) PushSilence(n int, now int64) int {
	n = e.Ring.WriteSilence(n)
	e.stamp(n, now)
	return n
}

// burstNs is how close two writes must land to count as one delivery. A
// capture woken late drains two 10 ms packets back to back; counting only
// the second as "in flight" overstated the fill by a whole packet and the
// controller ran the ring too lean - the soak of 2026-10-19 measured the mic
// ring at 6.5 ms against a 10 ms target, with 4 dropouts in 5 minutes.
const burstNs = 2e6

func (e *Edge) stamp(n int, now int64) {
	if now-e.lastWrite.Load() < burstNs {
		e.lastPkt.Add(int64(n))
	} else {
		e.lastPkt.Store(int64(n))
	}
	e.lastWrite.Store(now)
}

// smoothFill is the fill with the latest packet spread over the time it
// covers: a packet of P frames that landed d seconds ago counts as
// min(d*rate, P) frames, the rest still "in flight".
func (e *Edge) smoothFill(now int64) float64 {
	fill := float64(e.Fill())
	pkt := float64(e.lastPkt.Load())
	since := float64(now-e.lastWrite.Load()) / 1e9 * e.inRate
	return fill - pkt + clampF(since, 0, pkt)
}

// NewEdge builds an edge from a producer at inRate to a consumer at outRate,
// holding targetFrames (in producer frames) in its ring.
func NewEdge(inRate, outRate, targetFrames int) *Edge {
	ringFrames := targetFrames*8 + inRate/5 // room for a long stall, and 200 ms
	return &Edge{
		Ring:    NewRing(ringFrames),
		nominal: float64(inRate) / float64(outRate),
		inRate:  float64(inRate),
		target:  float64(targetFrames),
		step:    float64(inRate) / float64(outRate),
	}
}

// Underruns counts the times the consumer found the ring empty and fell back
// to refilling: each one is an audible gap.
func (e *Edge) Underruns() uint64 { return e.underruns.Load() }

// Resets counts the times the ring held far too much and was cut back to the
// target: each one is a skip, after a stall.
func (e *Edge) Resets() uint64 { return e.resets.Load() }

// RatioPPM is the current correction, parts per million off nominal.
func (e *Edge) RatioPPM() int64 { return e.ratioPPM.Load() }

// Fill is the frames waiting, counting what Pull has already taken from the
// ring but not yet played. Safe to call from any goroutine (e.g. Stats).
func (e *Edge) Fill() int { return e.Ring.Fill() + int(e.pendN.Load()) }

// fadeSamples is the short ramp (~1.3 ms at 48 kHz) applied when recovering
// from or entering an underrun so a transient stall never produces a hard
// step-change pop.
const fadeSamples = 64

// Controller constants. A 10 ms error moves the ratio by 10/tp ms per second;
// the integral learns the devices' steady drift so the proportional term can
// return to zero. Clamped so a correction is never a pitch anyone hears
// (0.5% is under a tenth of a semitone).
const (
	tpSeconds = 4.0
	tiSeconds = 20.0
	maxCorr   = 0.005
	maxInteg  = 0.002
	smoothSec = 0.5
)

// Pull fills out (interleaved stereo) with exactly len(out)/Channels frames.
// While the ring is filling to its target it plays silence; if it runs dry
// it plays silence and refills - an underrun, counted.
func (e *Edge) Pull(out []float32, now int64) {
	n := len(out) / Channels
	fill := float64(e.Fill())

	if !e.started {
		// Wait until the ring holds target plus one 10 ms packet of cushion
		// before starting (or resuming after an underrun), so the first
		// 10 ms pull cannot immediately drain it back into underrun. Keeping
		// e.integ preserves the learned device clock drift across stalls.
		if fill < e.target+e.inRate/100 {
			clear(out)
			return
		}
		e.started = true
		e.pos, e.h, e.avg = 0, [4][2]float32{}, e.smoothFill(now)
		e.fadeIn = fadeSamples
	}

	// A stall (the producer delivered a burst after a pause, or the consumer
	// was starved) leaves far more than the target waiting: drop back to the
	// target rather than carry the delay forever.
	if fill > e.target*3+e.inRate*0.05 {
		drop := int(fill - e.target)
		e.dropFrames(drop)
		fill = float64(e.Fill())
		e.avg = fill
		e.resets.Add(1)
	}

	dt := float64(n) / (e.inRate / e.nominal) // seconds this pull covers
	a := dt / smoothSec
	if a > 1 {
		a = 1
	}
	e.avg += a * (e.smoothFill(now) - e.avg)
	errSec := (e.avg - e.target) / e.inRate
	e.integ += errSec * dt / (tpSeconds * tiSeconds)
	e.integ = clampF(e.integ, -maxInteg, maxInteg)
	corr := clampF(errSec/tpSeconds+e.integ, -maxCorr, maxCorr)
	e.step = e.nominal * (1 + corr)
	e.ratioPPM.Store(int64(corr * 1e6))

	need := int(math.Floor(e.pos+float64(n)*e.step)) + 1
	if have := len(e.pend) / Channels; need > have {
		e.pend = growFrames(e.pend, need)
		got := e.Ring.Read(e.pend[have*Channels : need*Channels])
		e.pend = e.pend[:(have+got)*Channels]
		e.pendN.Store(int64(len(e.pend) / Channels))
	}
	underran := false
	if len(e.pend)/Channels < need-1 {
		// Not enough to finish this pull: play what there is with a smooth
		// fade-out, then silence, and start refilling.
		e.underruns.Add(1)
		e.started = false
		underran = true
	}

	idx := 0
	avail := len(e.pend) / Channels
	h := e.h
	pos := e.pos
	fadeOutLeft := 0
	if underran {
		fadeOutLeft = fadeSamples
	}
	for i := 0; i < n; i++ {
		t := float32(pos)
		gain := float32(1)
		if e.fadeIn > 0 {
			gain = float32(fadeSamples-e.fadeIn+1) / float32(fadeSamples)
			e.fadeIn--
		}
		if underran && idx >= avail {
			if fadeOutLeft > 0 {
				gain *= float32(fadeOutLeft-1) / float32(fadeSamples)
				fadeOutLeft--
			} else {
				gain = 0
			}
		}
		for c := 0; c < Channels; c++ {
			xm1, x0, x1, x2 := h[0][c], h[1][c], h[2][c], h[3][c]
			c1 := 0.5 * (x1 - xm1)
			c2 := xm1 - 2.5*x0 + 2*x1 - 0.5*x2
			c3 := 0.5*(x2-xm1) + 1.5*(x0-x1)
			out[i*Channels+c] = (((c3*t+c2)*t+c1)*t + x0) * gain
		}
		pos += e.step
		for pos >= 1 {
			pos--
			h[0], h[1], h[2] = h[1], h[2], h[3]
			if idx < avail {
				h[3] = [2]float32{e.pend[idx*Channels], e.pend[idx*Channels+1]}
				idx++
			} else {
				h[3] = [2]float32{}
			}
		}
	}
	e.h, e.pos = h, pos
	e.pend = append(e.pend[:0], e.pend[idx*Channels:]...)
	e.pendN.Store(int64(len(e.pend) / Channels))
}

func (e *Edge) dropFrames(n int) {
	have := len(e.pend) / Channels
	if n <= have {
		e.pend = append(e.pend[:0], e.pend[n*Channels:]...)
		e.pendN.Store(int64(len(e.pend) / Channels))
		return
	}
	e.pend = e.pend[:0]
	e.pendN.Store(0)
	e.Ring.Skip(n - have)
}

func growFrames(b []float32, frames int) []float32 {
	if cap(b) >= frames*Channels {
		return b[:frames*Channels]
	}
	nb := make([]float32, frames*Channels, frames*Channels*2)
	copy(nb, b)
	return nb
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
