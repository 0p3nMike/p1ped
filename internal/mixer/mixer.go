package mixer

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Rate is the mix's own sample rate. Every edge converts to and from it.
const Rate = 48000

// Params is everything a user can change, as one immutable value: the UI
// builds a new one and swaps it in, and the mix reads it once per block.
type Params struct {
	Buses []BusParams
}

// BusParams is one bus: a bucket, the mic, the board.
type BusParams struct {
	ID   string
	Gain float64 // dB, the bus fader
	Mute bool

	// Voice marks a bus allowed onto a voice-only output (what Discord hears
	// as the microphone). Only the mic and the board are; a bucket never is.
	// This is the native engine's form of Voicemeeter's ArmVoiceBusGuard,
	// and it is structural: the mix does not add a non-voice bus to a voice
	// output whatever the sends say.
	Voice bool

	// Sends is this bus's level at each output it reaches, dB, keyed by
	// output id. An output absent from the map gets nothing from this bus.
	Sends map[string]float64
}

// DBToLinear converts a fader in dB. -60 (the fader's floor) and below is
// silence, matching what a user means by "all the way down".
func DBToLinear(db float64) float32 {
	if db <= -60 {
		return 0
	}
	return float32(math.Pow(10, db/20))
}

// Meter is a peak, held until read. Written by the mix, read by the UI.
type Meter struct{ bits atomic.Uint32 }

func (m *Meter) put(v float32) {
	for {
		old := m.bits.Load()
		if math.Float32frombits(old) >= v {
			return
		}
		if m.bits.CompareAndSwap(old, math.Float32bits(v)) {
			return
		}
	}
}

// Take returns the peak since the last Take and resets it.
func (m *Meter) Take() float32 { return math.Float32frombits(m.bits.Swap(0)) }

// Peek returns the peak since the last Take without resetting it.
func (m *Meter) Peek() float32 { return math.Float32frombits(m.bits.Load()) }

type source struct {
	id    string
	edge  *Edge
	gen   func(out []float32) // instead of edge: a source the mix pulls directly (the board)
	bus   string
	gain  float32 // target, linear
	cur   float32 // ramping
	buf   []float32
	meter *Meter
}

type output struct {
	id        string
	edge      *Edge
	voiceOnly bool
	buf       []float32
	meter     *Meter
	cur       map[string]float32 // per-bus send gain, ramping
	limGain   float64            // safety limiter gain (ceiling 0.999)
}

type bus struct {
	id    string
	buf   []float32
	cur   float32
	meter *Meter
}

// Mixer is the running mix.
type Mixer struct {
	block  int
	params atomic.Pointer[Params]

	cmdMu sync.Mutex
	cmds  []func()

	// Owned by the mix goroutine.
	sources map[string]*source
	order   []string // source ids, stable order
	outputs map[string]*output
	outIDs  []string
	buses   map[string]*bus

	metersMu sync.Mutex
	meters   map[string]*Meter // "src:<id>", "bus:<id>", "out:<id>"

	procMu   sync.Mutex
	lastPump atomic.Int64 // Now() of the master output's last Pump

	blocks  atomic.Uint64
	late    atomic.Uint64
	running atomic.Bool
}

// New builds a mixer that processes block frames at a time.
func New(block int) *Mixer {
	m := &Mixer{
		block:   block,
		sources: map[string]*source{},
		outputs: map[string]*output{},
		buses:   map[string]*bus{},
		meters:  map[string]*Meter{},
	}
	m.params.Store(&Params{})
	return m
}

// SetParams swaps in a new set of user controls; the next block uses them.
// Gains ramp across one block, so a fader move never clicks.
func (m *Mixer) SetParams(p Params) { m.params.Store(&p) }

// Params returns the controls in force.
func (m *Mixer) Params() Params { return *m.params.Load() }

func (m *Mixer) do(f func()) {
	m.cmdMu.Lock()
	m.cmds = append(m.cmds, f)
	m.cmdMu.Unlock()
}

func (m *Mixer) meter(key string) *Meter {
	m.metersMu.Lock()
	defer m.metersMu.Unlock()
	mt, ok := m.meters[key]
	if !ok {
		mt = &Meter{}
		m.meters[key] = mt
	}
	return mt
}

// Meter returns the meter for "src:<id>", "bus:<id>" or "out:<id>". It
// exists from first ask, so a UI can hold it before the thing it measures.
func (m *Mixer) Meter(key string) *Meter { return m.meter(key) }

// AddSource adds a sound coming in at rate (a program, the mic) feeding bus.
// The caller's device thread writes into the returned edge with Push.
func (m *Mixer) AddSource(id, busID string, rate, targetFrames int) *Edge {
	e := NewEdge(rate, Rate, targetFrames)
	s := &source{id: id, edge: e, bus: busID, gain: 1, cur: 1, buf: make([]float32, m.block*Channels), meter: m.meter("src:" + id)}
	m.do(func() {
		if _, dup := m.sources[id]; !dup {
			m.order = append(m.order, id)
		}
		m.sources[id] = s
	})
	return e
}

// RemoveSource stops mixing a source.
func (m *Mixer) RemoveSource(id string) {
	m.do(func() {
		delete(m.sources, id)
		for i, o := range m.order {
			if o == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	})
}

// SetSourceBus moves a source to another bus.
func (m *Mixer) SetSourceBus(id, busID string) {
	m.do(func() {
		if s, ok := m.sources[id]; ok {
			s.bus = busID
		}
	})
}

// SetSourceGain sets one source's own level, dB.
func (m *Mixer) SetSourceGain(id string, db float64) {
	g := DBToLinear(db)
	m.do(func() {
		if s, ok := m.sources[id]; ok {
			s.gain = g
		}
	})
}

// AddOutput adds a place the mix goes: a headset, the stream feed, the
// voice feed. The caller's device thread reads the returned edge with Pull.
// A voiceOnly output carries Voice buses and nothing else.
func (m *Mixer) AddOutput(id string, rate, targetFrames int, voiceOnly bool) *Edge {
	e := NewEdge(Rate, rate, targetFrames)
	o := &output{id: id, edge: e, voiceOnly: voiceOnly, buf: make([]float32, m.block*Channels), meter: m.meter("out:" + id), cur: map[string]float32{}, limGain: 1}
	m.do(func() {
		if _, dup := m.outputs[id]; !dup {
			m.outIDs = append(m.outIDs, id)
		}
		m.outputs[id] = o
	})
	return e
}

// RemoveOutput stops feeding an output.
func (m *Mixer) RemoveOutput(id string) {
	m.do(func() {
		delete(m.outputs, id)
		for i, o := range m.outIDs {
			if o == id {
				m.outIDs = append(m.outIDs[:i], m.outIDs[i+1:]...)
				break
			}
		}
	})
}

// Process mixes one block of m.block frames at now (ns). Run calls it on
// the clock, Pump calls it for the master output; procMu keeps them from
// ever mixing at once. Tests call it directly.
func (m *Mixer) Process(now int64) {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	m.process(now)
}

// process is Process under procMu.
// the clock; tests call it directly.
func (m *Mixer) process(now int64) {
	m.cmdMu.Lock()
	cmds := m.cmds
	m.cmds = nil
	m.cmdMu.Unlock()
	for _, f := range cmds {
		f()
	}

	p := m.params.Load()
	n := m.block
	inv := 1 / float32(n)

	// Buses, in params order; a bus that left the params is dropped.
	busParams := make(map[string]*BusParams, len(p.Buses))
	for i := range p.Buses {
		bp := &p.Buses[i]
		busParams[bp.ID] = bp
		b, ok := m.buses[bp.ID]
		if !ok {
			b = &bus{id: bp.ID, buf: make([]float32, n*Channels), meter: m.meter("bus:" + bp.ID)}
			m.buses[bp.ID] = b
		}
		clear(b.buf)
	}
	for id := range m.buses {
		if busParams[id] == nil {
			delete(m.buses, id)
		}
	}

	// Sources into their buses.
	for _, id := range m.order {
		s := m.sources[id]
		if s.gen != nil {
			s.gen(s.buf)
		} else {
			s.edge.Pull(s.buf, now)
		}
		var peak float32
		for _, v := range s.buf {
			if v < 0 {
				v = -v
			}
			if v > peak {
				peak = v
			}
		}
		b := m.buses[s.bus]
		if b == nil {
			s.meter.put(peak * s.cur)
			s.cur = s.gain
			continue
		}
		g0, g1 := s.cur, s.gain
		s.meter.put(peak * max(g0, g1))
		for i := 0; i < n; i++ {
			g := g0 + (g1-g0)*float32(i+1)*inv
			b.buf[i*Channels] += s.buf[i*Channels] * g
			b.buf[i*Channels+1] += s.buf[i*Channels+1] * g
		}
		s.cur = g1
	}

	// Bus faders.
	for _, bp := range p.Buses {
		b := m.buses[bp.ID]
		target := DBToLinear(bp.Gain)
		if bp.Mute {
			target = 0
		}
		g0 := b.cur
		var peak float32
		for i := 0; i < n; i++ {
			g := g0 + (target-g0)*float32(i+1)*inv
			for c := 0; c < Channels; c++ {
				v := b.buf[i*Channels+c] * g
				b.buf[i*Channels+c] = v
				if v < 0 {
					v = -v
				}
				if v > peak {
					peak = v
				}
			}
		}
		b.cur = target
		b.meter.put(peak)
	}

	// Outputs: each bus at its send level.
	for _, id := range m.outIDs {
		o := m.outputs[id]
		clear(o.buf)
		for _, bp := range p.Buses {
			target := float32(0)
			if db, ok := bp.Sends[id]; ok && (bp.Voice || !o.voiceOnly) {
				target = DBToLinear(db)
			}
			g0 := o.cur[bp.ID]
			if g0 == 0 && target == 0 {
				continue
			}
			b := m.buses[bp.ID]
			for i := 0; i < n; i++ {
				g := g0 + (target-g0)*float32(i+1)*inv
				o.buf[i*Channels] += b.buf[i*Channels] * g
				o.buf[i*Channels+1] += b.buf[i*Channels+1] * g
			}
			o.cur[bp.ID] = target
		}
		// Safety limiter: keeps summed buses / positive gain from hard-clipping
		// in WASAPI shared mode. Instant attack, 50 ms release; unity for any
		// signal within [-0.999, +0.999].
		const outCeiling = 0.999
		limRel := coef(Rate, 50)
		var peak float32
		for i := 0; i < n; i++ {
			l := float64(o.buf[i*Channels])
			r := float64(o.buf[i*Channels+1])
			mAmp := math.Max(math.Abs(l), math.Abs(r))
			o.limGain = limRel*o.limGain + (1 - limRel)
			if mAmp*o.limGain > outCeiling {
				o.limGain = outCeiling / mAmp
			}
			fl := float32(l * o.limGain)
			fr := float32(r * o.limGain)
			o.buf[i*Channels], o.buf[i*Channels+1] = fl, fr
			if al := float32(math.Abs(float64(fl))); al > peak {
				peak = al
			}
			if ar := float32(math.Abs(float64(fr))); ar > peak {
				peak = ar
			}
		}
		o.meter.put(peak)
		o.edge.Push(o.buf, now)
	}
	m.blocks.Add(1)
}

// Blocks is how many blocks have been mixed; Late how many times the clock
// found the mix more than 100 ms behind and skipped ahead.
func (m *Mixer) Blocks() uint64 { return m.blocks.Load() }
func (m *Mixer) Late() uint64   { return m.late.Load() }

// Run mixes on the wall clock until stop closes: as many blocks as the time
// since start says are due, then a short sleep. Nothing here waits on a
// device, so a headset that stalls or vanishes cannot stop the others.
func (m *Mixer) Run(stop <-chan struct{}) {
	leave, sleep := enterMixerThread()
	defer leave()
	m.running.Store(true)
	defer m.running.Store(false)
	start := time.Now()
	var produced int64
	for {
		select {
		case <-stop:
			return
		default:
		}
		// A master output is clocking the mix (Pump): stand aside, and
		// when it stops, start counting again from now rather than
		// "catching up" on the time it was in charge.
		if Now()-m.lastPump.Load() < masterTimeout {
			sleep(5 * time.Millisecond)
			start, produced = time.Now(), 0
			continue
		}
		elapsed := time.Since(start)
		due := elapsed.Nanoseconds()*Rate/1e9 - produced
		if due > Rate/10 {
			// Asleep, suspended or starved: do not try to catch up on
			// audio nobody will hear in time.
			m.late.Add(1)
			produced += due - int64(m.block)
			due = int64(m.block)
		}
		for due >= int64(m.block) {
			// Stamped with the real time, not the block's scheduled time:
			// the outputs' edges spread each write over the time since it
			// landed, and a stamp in the past made them run 5 ms lean
			// (soak, 2026-10-19: one dropout per output per 5 minutes).
			m.Process(Now())
			produced += int64(m.block)
			due -= int64(m.block)
		}
		// Sleep until the next block is due rather than polling every
		// millisecond: the poll was most of the engine's 9% of a core.
		next := time.Duration((produced + int64(m.block)) * 1e9 / Rate)
		if wait := next - time.Since(start); wait > 0 {
			sleep(wait)
		}
	}
}

// Running reports whether Run is mixing.
func (m *Mixer) Running() bool { return m.running.Load() }

// epoch anchors Now. Monotonic: a wall-clock change mid-stream must not look
// like a stalled device.
var epoch = time.Now()

// Now is the clock every Push and Pull is stamped with, ns.
func Now() int64 { return int64(time.Since(epoch)) }

// AddGenerator adds a source the mix calls for each block instead of reading
// a device: gen fills block frames, on the mix goroutine, and must not block.
// The board's player is one; it has no clock of its own to drift.
func (m *Mixer) AddGenerator(id, busID string, gen func(out []float32)) {
	s := &source{id: id, gen: gen, bus: busID, gain: 1, cur: 1, buf: make([]float32, m.block*Channels), meter: m.meter("src:" + id)}
	m.do(func() {
		if _, dup := m.sources[id]; !dup {
			m.order = append(m.order, id)
		}
		m.sources[id] = s
	})
}

// masterTimeout is how long the mix waits on a master output that has gone
// quiet before its own clock takes over again.
const masterTimeout = int64(30e6)

// Pump is the master output's way of asking for sound: it mixes blocks until
// e (that output's own edge) holds at least frames, at the moment the device
// wants them. The output then reads its ring directly, with no resampling -
// the device IS the clock - and the mix's timer stands aside while pumps keep
// coming (Run). Two queues in series (ring, then device buffer) become one,
// which is most of the engine's added delay (latency test, 2026-10-19).
func (m *Mixer) Pump(e *Edge, frames int) {
	m.lastPump.Store(Now())
	// Bounded: an edge the mix no longer feeds (removed, or not yet
	// installed after many blocks) must not spin this device thread forever.
	for i := 0; e.Ring.Fill() < frames && i < frames/m.block+4; i++ {
		m.Process(Now())
	}
}
