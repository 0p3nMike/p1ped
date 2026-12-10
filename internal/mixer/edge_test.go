package mixer

import (
	"math"
	"testing"
)

// simulate runs a producer and a consumer on two clocks for seconds of
// simulated time. The producer writes packets of pkt frames at inRate*(1+ppm);
// the consumer pulls blocks of blk frames at outRate. Returns the edge and the
// fill (in frames) seen at each pull after warmup.
func simulate(t *testing.T, inRate, outRate int, ppm float64, pkt, blk, target int, seconds float64, sig func(i int) float32) (*Edge, []int, []float32) {
	t.Helper()
	e := NewEdge(inRate, outRate, target)
	prodPeriod := float64(pkt) / (float64(inRate) * (1 + ppm/1e6))
	consPeriod := float64(blk) / float64(outRate)
	var tp, tc float64
	produced := 0
	src := make([]float32, pkt*Channels)
	out := make([]float32, blk*Channels)
	var fills []int
	var got []float32
	for tc < seconds {
		if tp <= tc {
			for i := 0; i < pkt; i++ {
				v := sig(produced + i)
				src[i*Channels], src[i*Channels+1] = v, v
			}
			produced += pkt
			e.Push(src, int64(tp*1e9))
			tp += prodPeriod
			continue
		}
		e.Pull(out, int64(tc*1e9))
		if tc > 20 {
			fills = append(fills, e.Fill())
		}
		if tc > seconds-1 {
			for i := 0; i < blk; i++ {
				got = append(got, out[i*Channels])
			}
		}
		tc += consPeriod
	}
	return e, fills, got
}

func minMax(xs []int) (int, int) {
	lo, hi := math.MaxInt, math.MinInt
	for _, x := range xs {
		lo, hi = min(lo, x), max(hi, x)
	}
	return lo, hi
}

// The producer's clock runs 300 ppm fast - a bad USB crystal - for ten
// minutes. Without correction that is 8640 extra frames: 180 ms of delay and
// then an overflow. With it, the fill stays near the target and nothing is
// ever dropped or run dry once settled.
func TestEdgeHoldsFillAgainstFastProducer(t *testing.T) {
	for _, ppm := range []float64{300, -300, 50, 0} {
		e, fills, _ := simulate(t, 48000, 48000, ppm, 480, 240, 720, 600, func(int) float32 { return 0.1 })
		lo, hi := minMax(fills)
		if e.Underruns() != 0 || e.Resets() != 0 {
			t.Errorf("ppm %+.0f: %d underruns, %d resets over 10 min", ppm, e.Underruns(), e.Resets())
		}
		// Packets of 480 make the fill a sawtooth of that size; the
		// controller must keep its centre near 720, not let it walk.
		if lo < 720-480-240 || hi > 720+480+240 {
			t.Errorf("ppm %+.0f: fill wandered to [%d, %d], target 720", ppm, lo, hi)
		}
		// The integral is the learned drift; the proportional term rides on
		// top of it, chasing the packet sawtooth.
		if got := e.integ * 1e6; math.Abs(got-ppm) > 20 {
			t.Errorf("ppm %+.0f: settled correction %v ppm, want about %v", ppm, got, ppm)
		}
	}
}

// At the nominal ratio and a settled clock, a sine comes through as the same
// sine: right frequency, right level.
func TestEdgeKeepsTheSignal(t *testing.T) {
	cases := []struct {
		name            string
		inRate, outRate int
	}{
		{"same rate", 48000, 48000},
		{"48k to 44.1k", 48000, 44100},
		{"44.1k to 48k", 44100, 48000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			const f = 1000.0
			sig := func(i int) float32 { return float32(0.5 * math.Sin(2*math.Pi*f*float64(i)/float64(c.inRate))) }
			_, _, got := simulate(t, c.inRate, c.outRate, 120, 480, 240, 720, 30, sig)
			// Level: RMS of 0.5 sine = 0.3536.
			var ss float64
			cross := 0
			for i, v := range got {
				ss += float64(v) * float64(v)
				if i > 0 && got[i-1] < 0 && v >= 0 {
					cross++
				}
			}
			rms := math.Sqrt(ss / float64(len(got)))
			if math.Abs(rms-0.3536) > 0.005 {
				t.Errorf("rms %.4f, want 0.3536", rms)
			}
			freq := float64(cross) * float64(c.outRate) / float64(len(got))
			if math.Abs(freq-f) > 3 {
				t.Errorf("frequency %.1f Hz, want %v", freq, f)
			}
		})
	}
}

// A producer that stops (the program closed, the headset left) must not
// leave the consumer reading garbage: silence, one counted underrun, and a
// clean restart when frames arrive again.
func TestEdgeUnderrunThenRecovers(t *testing.T) {
	e := NewEdge(48000, 48000, 480)
	one := make([]float32, 480*Channels)
	for i := range one {
		one[i] = 0.25
	}
	out := make([]float32, 240*Channels)
	e.Ring.Write(one)
	e.Ring.Write(one)
	for i := 0; i < 4; i++ {
		e.Pull(out, 0)
	}
	for i := 0; i < 4; i++ {
		e.Pull(out, 0) // dry
	}
	if e.Underruns() == 0 {
		t.Fatal("a dry ring was not counted as an underrun")
	}
	for _, v := range out {
		if v != 0 {
			t.Fatalf("a dry ring played %v, want silence", v)
		}
	}
	e.Ring.Write(one)
	e.Ring.Write(one)
	e.Pull(out, 0)
	e.Pull(out, 0)
	if out[len(out)-1] == 0 {
		t.Error("did not resume after the producer came back")
	}
}

// A burst after a stall is cut back to the target, so the delay it would add
// is not carried forever.
func TestEdgeCutsBackAfterABurst(t *testing.T) {
	e := NewEdge(48000, 48000, 480)
	burst := make([]float32, 48000/2*Channels)
	out := make([]float32, 240*Channels)
	e.Ring.Write(burst[:480*Channels])
	e.Pull(out, 0)
	e.Ring.Write(burst)
	e.Pull(out, 0)
	if e.Resets() != 1 {
		t.Fatalf("resets = %d, want 1", e.Resets())
	}
	if f := e.Fill(); f > 480+240 {
		t.Errorf("fill after the cut %d, want near the 480 target", f)
	}
}

// A capture woken late drains two packets back to back. The edge must treat
// the pair as one delivery, or it thinks the ring is fuller than it is and
// runs it dry (the soak's mic: 4 dropouts in 5 minutes).
func TestEdgeBurstOfTwoPacketsIsOneDelivery(t *testing.T) {
	e := NewEdge(48000, 48000, 480)
	pkt := make([]float32, 480*Channels)
	out := make([]float32, 240*Channels)
	var now int64
	nextPkt := int64(0)
	lowest := 1 << 30
	for i := 0; now < 120e9; i++ {
		if now >= nextPkt {
			// Every 20 ms, two 10 ms packets 0.1 ms apart.
			e.Push(pkt, now)
			e.Push(pkt, now+1e5)
			nextPkt += 20e6
		}
		if now > 20e9 {
			lowest = min(lowest, e.Fill())
		}
		e.Pull(out, now)
		now += 5e6
	}
	if e.Underruns() > 1 {
		t.Errorf("%d underruns with paired packets; the pair was read as one packet's worth in flight", e.Underruns())
	}
	// Settled, the ring must never come within one pull of empty: that
	// margin is what a late wake-up spends.
	if lowest < 240+240 {
		t.Errorf("fill fell to %d frames before a 240-frame pull; want a pull of margin kept", lowest)
	}
}

// A transient underrun must NOT wipe the learned crystal drift (e.integ) and
// must fade back in smoothly instead of a hard step pop.
func TestEdgeUnderrunKeepsLearnedDriftAndFadesSmoothly(t *testing.T) {
	e, _, _ := simulate(t, 48000, 48000, 200, 480, 240, 720, 60, func(int) float32 { return 0.5 })
	learnedBefore := e.integ
	if math.Abs(learnedBefore*1e6-200) > 25 {
		t.Fatalf("did not learn +200 ppm drift before stall: got %.1f ppm", learnedBefore*1e6)
	}

	// Drain until underrun.
	out := make([]float32, 240*Channels)
	now := int64(60e9)
	for i := 0; i < 10 && e.Underruns() == 0; i++ {
		now += 5e6
		e.Pull(out, now)
	}
	if e.Underruns() == 0 {
		t.Fatal("expected underrun during producer stall")
	}

	// Refill and resume.
	pkt := make([]float32, 480*Channels)
	for i := range pkt {
		pkt[i] = 0.5
	}
	for i := 0; i < 3; i++ {
		now += 10e6
		e.Push(pkt, now)
	}
	e.Pull(out, now)
	if math.Abs(e.integ-learnedBefore) > 5e-5 {
		t.Errorf("learned drift wiped across underrun: before %.1f ppm, after %.1f ppm", learnedBefore*1e6, e.integ*1e6)
	}
	// First sample of the resume block must be faded in near zero, not a 0.5 step.
	if math.Abs(float64(out[0])) > 0.05 {
		t.Errorf("hard step on resume: first sample %.4f, want faded near 0", out[0])
	}
	// By the end of the 240-frame block, the 64-sample fade-in has completed.
	if math.Abs(float64(out[len(out)-1])-0.5) > 0.02 {
		t.Errorf("resume did not reach signal level: last sample %.4f, want ~0.5", out[len(out)-1])
	}
}
