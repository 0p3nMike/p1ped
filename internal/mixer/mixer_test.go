package mixer

import (
	"math"
	"testing"
)

// rig is a mixer with block 240 and helpers to feed sources a constant level
// and read an output's level, all on a simulated 5 ms clock.
type rig struct {
	t   *testing.T
	m   *Mixer
	now int64
	src map[string]*Edge
	out map[string]*Edge
	lvl map[string]float32
}

func newRig(t *testing.T) *rig {
	return &rig{t: t, m: New(240), src: map[string]*Edge{}, out: map[string]*Edge{}, lvl: map[string]float32{}}
}

func (r *rig) source(id, bus string, level float32) {
	r.src[id] = r.m.AddSource(id, bus, Rate, 240)
	r.lvl[id] = level
}

func (r *rig) output(id string, voiceOnly bool) {
	r.out[id] = r.m.AddOutput(id, Rate, 240, voiceOnly)
}

// run mixes blocks and returns each output's last-block peak.
func (r *rig) run(blocks int) map[string]float32 {
	peaks := map[string]float32{}
	buf := make([]float32, 240*Channels)
	for i := 0; i < blocks; i++ {
		for id, e := range r.src {
			for j := range buf {
				buf[j] = r.lvl[id]
			}
			e.Push(buf, r.now)
		}
		r.now += 5e6
		r.m.Process(r.now)
		for id, e := range r.out {
			e.Pull(buf, r.now)
			var p float32
			for _, v := range buf {
				p = max(p, float32(math.Abs(float64(v))))
			}
			peaks[id] = p
		}
	}
	return peaks
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 0.002 }

// A bucket is summed from its programs, scaled by its fader, and reaches each
// output at that output's own send level - Voicemeeter's gain layers.
func TestMixSendsEachBusAtItsOwnLevel(t *testing.T) {
	r := newRig(t)
	r.source("game:wow", "game", 0.2)
	r.source("game:steam", "game", 0.1)
	r.source("chat:discord", "chat", 0.4)
	r.output("A1", false)
	r.output("B1", false)
	r.m.SetParams(Params{Buses: []BusParams{
		{ID: "game", Gain: -6.0206, Sends: map[string]float64{"A1": 0, "B1": -6.0206}},
		{ID: "chat", Gain: 0, Sends: map[string]float64{"A1": 0}}, // kept off the stream
	}})
	p := r.run(40)
	// A1: game (0.3 * 0.5) + chat 0.4 = 0.55. B1: game only, 0.3*0.5*0.5.
	if !near(p["A1"], 0.55) {
		t.Errorf("A1 peak %.4f, want 0.55", p["A1"])
	}
	if !near(p["B1"], 0.075) {
		t.Errorf("B1 peak %.4f, want 0.075 (chat must not reach the stream)", p["B1"])
	}
}

// The voice feed is what Discord hears as the microphone. A bucket on it is
// the "blurts out my game" leak, so a voice-only output takes Voice buses
// and nothing else - even when a send says otherwise.
func TestVoiceOutputRefusesBuckets(t *testing.T) {
	r := newRig(t)
	r.source("mic", "mic", 0.3)
	r.source("game:wow", "game", 0.5)
	r.output("B2", true)
	r.m.SetParams(Params{Buses: []BusParams{
		{ID: "mic", Voice: true, Sends: map[string]float64{"B2": 0}},
		{ID: "game", Sends: map[string]float64{"B2": 0}}, // a bad send, refused
	}})
	p := r.run(40)
	if !near(p["B2"], 0.3) {
		t.Errorf("voice feed peak %.4f, want the mic's 0.3 alone", p["B2"])
	}
}

// Mute and the fader floor are silence; unmuting comes back.
func TestMuteAndFloor(t *testing.T) {
	r := newRig(t)
	r.source("x", "media", 0.5)
	r.output("A1", false)
	set := func(gain float64, mute bool) {
		r.m.SetParams(Params{Buses: []BusParams{{ID: "media", Gain: gain, Mute: mute, Sends: map[string]float64{"A1": 0}}}})
	}
	set(0, true)
	if p := r.run(40); p["A1"] != 0 {
		t.Errorf("muted bus peak %v", p["A1"])
	}
	set(-60, false)
	if p := r.run(40); p["A1"] != 0 {
		t.Errorf("fader at -60 peak %v, want silence", p["A1"])
	}
	set(0, false)
	if p := r.run(40); !near(p["A1"], 0.5) {
		t.Errorf("unmuted peak %v, want 0.5", p["A1"])
	}
}

// A fader jump ramps across one block: no sample-to-sample step bigger than
// the jump divided by the block. A step change in gain is an audible click.
func TestGainChangeRamps(t *testing.T) {
	r := newRig(t)
	r.source("x", "media", 1)
	r.output("A1", false)
	r.m.SetParams(Params{Buses: []BusParams{{ID: "media", Gain: -60, Sends: map[string]float64{"A1": 0}}}})
	r.run(20)
	r.m.SetParams(Params{Buses: []BusParams{{ID: "media", Gain: 0, Sends: map[string]float64{"A1": 0}}}})
	buf := make([]float32, 240*Channels)
	in := make([]float32, 240*Channels)
	for i := range in {
		in[i] = 1
	}
	var prev float32
	var worst float32
	for b := 0; b < 6; b++ {
		r.src["x"].Push(in, r.now)
		r.now += 5e6
		r.m.Process(r.now)
		r.out["A1"].Pull(buf, r.now)
		for i := 0; i < len(buf); i += Channels {
			worst = max(worst, buf[i]-prev)
			prev = buf[i]
		}
	}
	if prev < 0.99 {
		t.Fatalf("never reached full level: %v", prev)
	}
	if worst > 2.0/240 {
		t.Errorf("largest step %.4f, want under %.4f (one block's ramp)", worst, 2.0/240)
	}
}

// A source can move between buckets while running, which is what assigning
// a program to a bucket does in the native engine.
func TestSourceMovesBetweenBuses(t *testing.T) {
	r := newRig(t)
	r.source("zoom", "game", 0.4)
	r.output("A1", false)
	r.output("B1", false)
	r.m.SetParams(Params{Buses: []BusParams{
		{ID: "game", Sends: map[string]float64{"A1": 0, "B1": 0}},
		{ID: "chat", Sends: map[string]float64{"A1": 0}},
	}})
	if p := r.run(30); !near(p["B1"], 0.4) {
		t.Fatalf("in game, stream peak %v, want 0.4", p["B1"])
	}
	r.m.SetSourceBus("zoom", "chat")
	p := r.run(30)
	if p["B1"] != 0 || !near(p["A1"], 0.4) {
		t.Errorf("moved to chat: stream %v (want 0), headphones %v (want 0.4)", p["B1"], p["A1"])
	}
}

// A master output pumps the mix itself: each request gets at least what it
// asked for, the sound is the mix, and a pump against an output that is gone
// returns instead of spinning.
func TestPumpServesTheMasterOnDemand(t *testing.T) {
	m := New(240)
	src := m.AddSource("x", "media", Rate, 240)
	out := m.AddOutput("A1", Rate, 240, false)
	m.SetParams(Params{Buses: []BusParams{{ID: "media", Sends: map[string]float64{"A1": 0}}}})
	in := make([]float32, 480*Channels)
	for i := range in {
		in[i] = 0.5
	}
	buf := make([]float32, 480*Channels)
	var now int64
	for i := 0; i < 20; i++ {
		src.Push(in, now)
		now += 10e6
		m.Pump(out, 480)
		if got := out.Ring.Read(buf); got != 480 {
			t.Fatalf("pump %d: read %d frames, want 480", i, got)
		}
	}
	if buf[len(buf)-1] != 0.5 {
		t.Errorf("the pumped sound is %v, want the source's 0.5", buf[len(buf)-1])
	}
	m.RemoveOutput("A1")
	m.Process(now)
	m.Pump(out, 480) // must return
}

// Summing multiple hot sources must never clip past full scale on an output.
func TestOutputLimiterPreventsClipping(t *testing.T) {
	r := newRig(t)
	r.source("a", "game", 0.8)
	r.source("b", "media", 0.8)
	r.output("A1", false)
	r.m.SetParams(Params{Buses: []BusParams{
		{ID: "game", Gain: 0, Sends: map[string]float64{"A1": 0}},
		{ID: "media", Gain: 0, Sends: map[string]float64{"A1": 0}},
	}})
	p := r.run(40)
	if p["A1"] > 1.0 {
		t.Errorf("summed output clipped to %.4f, want <= 1.0", p["A1"])
	}
	if p["A1"] < 0.95 {
		t.Errorf("summed output over-attenuated to %.4f, want near 0.999", p["A1"])
	}
}
