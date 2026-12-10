//go:build windows

// Package engine is p1ped's standalone native Windows audio engine.
//
// Each running audio application is captured via WASAPI per-process loopback,
// scaled by its per-app gain/mute, summed into its bucket, and routed at
// independent per-output levels to every bound playback device through a
// dedicated MMCSS high-resolution mixer thread.
package engine

import (
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/0p3nMike/p1ped/internal/apps"
	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/coreaudio"
	"github.com/0p3nMike/p1ped/internal/mixer"
	"github.com/0p3nMike/p1ped/internal/procs"
	"github.com/0p3nMike/p1ped/internal/routing"
)

// EdgeStat is live health telemetry for one capture or output ring.
type EdgeStat struct {
	ID          string
	Kind        string // "in" or "out"
	Device      string
	Connected   bool
	FillMs      float64
	DeviceMs    float64
	Underruns   uint64
	HWUnderruns uint64
	Resets      uint64
	PPM         int64
	Err         string
}

// AppView is one running audio application as shown in the Mixer.
type AppView struct {
	Exe      string
	Label    string
	Bucket   string
	Rule     string
	Guess    string
	GuessWhy string
	Gain     float64
	Mute     bool
	Peak     float64
	Device   string
	Direct   bool // audible on a real output outside the sink
}

// OutputView is one playback destination with live connection and meter state.
type OutputView struct {
	config.Output
	Connected bool
	LiveName  string
	Level     float64
	Err       string
}

// BucketView is one bucket with live meter peak.
type BucketView struct {
	config.Bucket
	Level float64
}

// Snapshot is an immutable UI view refreshed at 10 Hz.
type Snapshot struct {
	Buckets      []BucketView
	Outputs      []OutputView
	Apps         []AppView
	MicConnected bool
	MicLevel     float64
	MonConnected bool
	MonLevel     float64
	Blocks       uint64
	Late         uint64
	At           time.Time
}

// Engine owns the mixer, WASAPI streams, per-app captures, and app router.
type Engine struct {
	cfg      *config.Config
	mix      *mixer.Mixer
	micChain *mixer.MicChain
	route    *routing.Client

	mu       sync.Mutex
	outs     map[string]*outputRunner  // output ID -> runner
	caps     map[string]*captureRunner // source ID -> runner
	capBus   map[string]string         // source ID -> bucket ID
	capExe   map[string]string         // source ID -> lowercased exe
	pids     map[uint32]string         // pid -> source ID
	guesses  map[string][2]string      // exe -> {bucket, why}
	appViews []AppView

	mic *captureRunner
	mon *captureRunner

	lastHealth map[string][3]uint64
	lastLate   uint64

	snap     atomic.Pointer[Snapshot]
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	started  atomic.Bool
}

// New builds an Engine from cfg. Call Start to open devices and begin mixing.
func New(cfg *config.Config) *Engine {
	e := &Engine{
		cfg:        cfg,
		mix:        mixer.New(240),
		outs:       map[string]*outputRunner{},
		caps:       map[string]*captureRunner{},
		capBus:     map[string]string{},
		capExe:     map[string]string{},
		pids:       map[uint32]string{},
		guesses:    map[string][2]string{},
		lastHealth: map[string][3]uint64{},
		stop:       make(chan struct{}),
	}
	var ms config.MicSettings
	cfg.Mutate(func(c *config.Config) { ms = c.Mic.Settings })
	e.micChain = mixer.NewMicChain(mixer.Rate, toMixerMic(ms))

	if rc, err := routing.New(); err == nil {
		if err := rc.VerifySlots(); err == nil {
			e.route = rc
		} else {
			rc.Close()
		}
	}
	e.applyParams()
	e.publish()
	return e
}

func toMixerMic(m config.MicSettings) mixer.MicSettings {
	return mixer.MicSettings{
		Gain: m.Gain, Mute: m.Mute, Gate: m.Gate, Comp: m.Comp, Denoiser: m.Denoiser,
		EQOn: m.EQOn, EQBass: m.EQBass, EQMid: m.EQMid, EQHigh: m.EQHigh,
		Limit: m.Limit, Channel: m.Channel,
	}
}

// Start opens configured outputs/inputs and launches the mixer and poll loops.
func (e *Engine) Start() {
	if !e.started.CompareAndSwap(false, true) {
		return
	}
	e.syncOutputs()
	e.syncInputs()

	e.wg.Add(4)
	go func() { defer e.wg.Done(); e.mix.Run(e.stop) }()
	go func() { defer e.wg.Done(); e.loop(100*time.Millisecond, e.publish) }()
	go func() { defer e.wg.Done(); e.loop(time.Second, e.syncCaptures) }()
	go func() { defer e.wg.Done(); e.loop(5*time.Second, e.logHealth) }()
}

// Close stops the mixer and releases all audio devices cleanly.
func (e *Engine) Close() {
	e.stopOnce.Do(func() { close(e.stop) })
	e.wg.Wait()

	e.mu.Lock()
	outs, caps, mic, mon := e.outs, e.caps, e.mic, e.mon
	e.outs, e.caps, e.mic, e.mon = map[string]*outputRunner{}, map[string]*captureRunner{}, nil, nil
	e.mu.Unlock()

	for _, o := range outs {
		o.close()
	}
	for _, c := range caps {
		c.close()
	}
	if mic != nil {
		mic.close()
	}
	if mon != nil {
		mon.close()
	}
	if e.route != nil {
		e.route.Close()
	}
}

func (e *Engine) loop(d time.Duration, fn func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	fn()
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
			fn()
		}
	}
}

// Snapshot returns the latest UI snapshot.
func (e *Engine) Snapshot() *Snapshot { return e.snap.Load() }

// ReloadConfig reconciles outputs, inputs, and mixer params after config edits.
func (e *Engine) ReloadConfig() {
	var ms config.MicSettings
	e.cfg.Mutate(func(c *config.Config) { ms = c.Mic.Settings })
	e.micChain.Set(toMixerMic(ms))
	e.applyParams()
	if e.started.Load() {
		e.syncOutputs()
		e.syncInputs()
		e.syncSourceGains()
	}
	e.publish()
}

// ApplySinkAsDefault sets Windows' default output (all roles) to cfg.Sink.
func (e *Engine) ApplySinkAsDefault() error {
	_, _, sink, _ := e.cfg.Snapshot()
	if sink == "" {
		return fmt.Errorf("no sink device configured")
	}
	devs, err := coreaudio.Devices()
	if err != nil {
		return err
	}
	d, ok := resolveDevice(devs, sink)
	if !ok {
		return fmt.Errorf("sink device %q is not active", sink)
	}
	return coreaudio.SetDefaultOutput(d.ID)
}

// ReconnectOutput closes and re-opens one playback output on demand.
func (e *Engine) ReconnectOutput(id string) {
	e.mu.Lock()
	o := e.outs[id]
	e.mu.Unlock()
	if o != nil {
		o.reconnect()
	}
}

// ReconnectInput closes and re-opens "mic" or "monitor".
func (e *Engine) ReconnectInput(kind string) {
	e.mu.Lock()
	var c *captureRunner
	if kind == "mic" {
		c = e.mic
	} else if kind == "monitor" {
		c = e.mon
	}
	e.mu.Unlock()
	if c != nil {
		c.reconnect()
	}
}

// SetAppBucket saves a bucket rule for exe and moves its active captures live.
func (e *Engine) SetAppBucket(exe, bucketID string) error {
	if err := e.cfg.SetRule(exe, bucketID); err != nil {
		return err
	}
	e.cfg.SaveQuiet()
	e.mu.Lock()
	lower := strings.ToLower(exe)
	target := e.resolveBucketLocked(lower)
	for id, cExe := range e.capExe {
		if cExe == lower && e.capBus[id] != target {
			e.mix.SetSourceBus(id, target)
			e.capBus[id] = target
		}
	}
	e.mu.Unlock()
	return nil
}

// SetAppMix sets per-app volume (dB) and mute for exe and applies live.
func (e *Engine) SetAppMix(exe string, gain float64, mute bool) {
	e.cfg.SetAppMix(exe, gain, mute)
	e.cfg.SaveQuiet()
	e.syncSourceGains()
}

func (e *Engine) syncSourceGains() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, exe := range e.capExe {
		am := e.cfg.AppMixFor(exe)
		db := am.Gain
		if am.Mute {
			db = config.GainMin
		}
		e.mix.SetSourceGain(id, db)
	}
}

func (e *Engine) syncOutputs() {
	_, outputs, _, _ := e.cfg.Snapshot()
	want := map[string]config.Output{}
	for _, o := range outputs {
		want[o.ID] = o
	}
	e.mu.Lock()
	var toClose []*outputRunner
	for id, r := range e.outs {
		if _, ok := want[id]; !ok {
			toClose = append(toClose, r)
			delete(e.outs, id)
		}
	}
	for id, o := range want {
		if r, ok := e.outs[id]; ok {
			r.setDevice(o.Device, o.Stream)
		} else {
			e.outs[id] = newOutputRunner(e.mix, id, o.Device, o.Stream)
		}
	}
	e.mu.Unlock()
	for _, r := range toClose {
		r.close()
	}
}

func (e *Engine) syncInputs() {
	var micDev, monDev string
	e.cfg.Mutate(func(c *config.Config) {
		micDev = c.Mic.Device
		monDev = c.Monitor.Device
	})
	e.mu.Lock()
	var oldMic, oldMon *captureRunner
	if e.mic == nil && micDev != "" {
		e.mic = newDeviceCapture(e.mix, "mic", micDev, "mic", e.micChain.Process)
	} else if e.mic != nil && e.mic.dev != micDev {
		oldMic = e.mic
		if micDev != "" {
			e.mic = newDeviceCapture(e.mix, "mic", micDev, "mic", e.micChain.Process)
		} else {
			e.mic = nil
		}
	}
	if e.mon == nil && monDev != "" {
		e.mon = newDeviceCapture(e.mix, "monitor", monDev, "monitor", nil)
	} else if e.mon != nil && e.mon.dev != monDev {
		oldMon = e.mon
		if monDev != "" {
			e.mon = newDeviceCapture(e.mix, "monitor", monDev, "monitor", nil)
		} else {
			e.mon = nil
		}
	}
	e.mu.Unlock()
	if oldMic != nil {
		oldMic.close()
	}
	if oldMon != nil {
		oldMon.close()
	}
}

func (e *Engine) applyParams() {
	buckets, outputs, _, _ := e.cfg.Snapshot()
	outByID := map[string]config.Output{}
	for _, o := range outputs {
		outByID[o.ID] = o
	}
	var micRoutes, monRoutes map[string]bool
	var monGain float64
	var monMute bool
	e.cfg.Mutate(func(c *config.Config) {
		micRoutes = copyMapBool(c.Mic.Routes)
		monRoutes = copyMapBool(c.Monitor.Routes)
		monGain = c.Monitor.Gain
		monMute = c.Monitor.Mute
	})

	var p mixer.Params
	for _, b := range buckets {
		sends := map[string]float64{}
		for _, o := range outputs {
			if o.Mute {
				continue
			}
			st := b.Sends[o.ID]
			if st != nil && !st.On {
				continue
			}
			layer := 0.0
			if !b.Linked && st != nil {
				layer = st.Gain
			}
			sends[o.ID] = layer + o.Gain
		}
		gain := b.Gain
		if !b.Linked {
			gain = 0
		}
		p.Buses = append(p.Buses, mixer.BusParams{
			ID: b.ID, Gain: gain, Mute: b.Mute, Sends: sends,
		})
	}

	micSends := map[string]float64{}
	for oid, on := range micRoutes {
		if o, ok := outByID[oid]; ok && on && !o.Mute {
			micSends[oid] = o.Gain
		}
	}
	p.Buses = append(p.Buses, mixer.BusParams{ID: "mic", Voice: true, Sends: micSends})

	monSends := map[string]float64{}
	for oid, on := range monRoutes {
		if o, ok := outByID[oid]; ok && on && !o.Mute {
			monSends[oid] = o.Gain
		}
	}
	p.Buses = append(p.Buses, mixer.BusParams{ID: "monitor", Gain: monGain, Mute: monMute, Sends: monSends})

	e.mix.SetParams(p)
}

func (e *Engine) syncCaptures() {
	sessions, err := coreaudio.Snapshot()
	if err != nil {
		return
	}
	buckets, outputs, sink, _ := e.cfg.Snapshot()
	sinkID := ""
	if sink != "" {
		if devs, err := coreaudio.Devices(); err == nil {
			if d, ok := resolveDevice(devs, sink); ok {
				sinkID = d.ID
			}
		}
	}

	self := uint32(os.Getpid())
	type exeInfo struct {
		exe    string
		label  string
		pids   []uint32
		peak   float32
		device string
		direct bool
	}
	byExe := map[string]*exeInfo{}
	for _, s := range sessions {
		if s.Exe == "" || !config.Routable(s.Exe) || e.cfg.IsPlumbing(s.Exe) {
			continue
		}
		lower := strings.ToLower(s.Exe)
		info := byExe[lower]
		if info == nil {
			info = &exeInfo{exe: lower, label: s.Label}
			byExe[lower] = info
		}
		for _, pid := range s.PIDs {
			if pid != 0 && pid != self && !containsPID(info.pids, pid) {
				info.pids = append(info.pids, pid)
			}
		}
		if s.Peak >= info.peak || info.device == "" {
			info.peak = s.Peak
			info.device = s.Device
		}
		if s.Peak >= 0.05 && !s.Muted && isRealOutput(s.Device, sink, outputs) {
			info.direct = true
		}
	}

	// Best-effort pin non-plumbing apps to the silent sink if routing is available.
	if e.route != nil && sinkID != "" {
		for _, info := range byExe {
			for _, pid := range info.pids {
				got, gerr := e.route.Get(pid)
				if gerr == nil && strings.EqualFold(routing.DeviceIDFromPath(got), sinkID) {
					continue
				}
				_ = e.route.Set(pid, sinkID)
			}
		}
	}

	parents := parentPIDs()
	allExe := map[uint32]string{}
	type want struct {
		pid uint32
		exe string
	}
	var wants []want
	for _, info := range byExe {
		if info.direct {
			continue
		}
		for _, pid := range info.pids {
			allExe[pid] = info.exe
			wants = append(wants, want{pid, info.exe})
		}
	}
	keep := map[uint32]want{}
	for _, w := range wants {
		if !hasRecordedAncestor(w.pid, w.exe, parents, allExe) {
			keep[w.pid] = w
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	for pid, id := range e.pids {
		if _, ok := keep[pid]; !ok {
			if c := e.caps[id]; c != nil {
				go c.close()
			}
			delete(e.caps, id)
			delete(e.capBus, id)
			delete(e.capExe, id)
			delete(e.pids, pid)
		}
	}
	for pid, w := range keep {
		bus := e.resolveBucketLocked(w.exe)
		am := e.cfg.AppMixFor(w.exe)
		db := am.Gain
		if am.Mute {
			db = config.GainMin
		}
		if id, ok := e.pids[pid]; ok {
			if e.capBus[id] != bus {
				e.mix.SetSourceBus(id, bus)
				e.capBus[id] = bus
			}
			e.mix.SetSourceGain(id, db)
			continue
		}
		id := fmt.Sprintf("app:%s:%d", w.exe, pid)
		e.caps[id] = newProcessCapture(e.mix, id, pid, bus)
		e.mix.SetSourceGain(id, db)
		e.capBus[id] = bus
		e.capExe[id] = w.exe
		e.pids[pid] = id
	}

	views := make([]AppView, 0, len(byExe))
	for _, info := range byExe {
		rule, _ := e.cfg.RuleFor(info.exe)
		g := e.guessForLocked(info.exe, buckets)
		bucket := e.resolveBucketLocked(info.exe)
		am := e.cfg.AppMixFor(info.exe)
		views = append(views, AppView{
			Exe:      info.exe,
			Label:    info.label,
			Bucket:   bucket,
			Rule:     rule,
			Guess:    g[0],
			GuessWhy: g[1],
			Gain:     am.Gain,
			Mute:     am.Mute,
			Peak:     float64(info.peak),
			Device:   info.device,
			Direct:   info.direct,
		})
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Label < views[j].Label })
	e.appViews = views
}

func (e *Engine) resolveBucketLocked(exe string) string {
	if id, ok := e.cfg.RuleFor(exe); ok {
		return id
	}
	buckets, _, _, autoSort := e.cfg.Snapshot()
	if autoSort {
		if g := e.guessForLocked(exe, buckets); g[0] != "" {
			return g[0]
		}
	}
	return e.cfg.DefaultBucketID()
}

func (e *Engine) guessForLocked(exe string, buckets []config.Bucket) [2]string {
	if g, ok := e.guesses[exe]; ok {
		for _, b := range buckets {
			if b.ID == g[0] {
				return g
			}
		}
		return [2]string{}
	}
	path := ""
	for _, p := range procs.Instances(exe) {
		if p.Path != "" {
			path = p.Path
			break
		}
	}
	id, why := apps.GuessBucket(exe, path, buckets)
	g := [2]string{id, why}
	e.guesses[exe] = g
	return g
}

func isRealOutput(device, sink string, outputs []config.Output) bool {
	n := normName(device)
	if n == "" {
		return false
	}
	for _, virt := range []string{"steam streaming", "voicemod", "cable", "voicemeeter", "sonar"} {
		if strings.Contains(n, virt) {
			return false
		}
	}
	if sink != "" && strings.Contains(normName(sink), n) {
		return false
	}
	for _, o := range outputs {
		if o.Stream && o.Device != "" && strings.Contains(normName(o.Device), n) {
			return false
		}
	}
	return true
}

func containsPID(ps []uint32, p uint32) bool {
	for _, x := range ps {
		if x == p {
			return true
		}
	}
	return false
}

// hasRecordedAncestor deduplicates parent/child processes within the same
// executable only, so launchers (like steam.exe) never swallow distinct child
// executables (like steamwebhelper.exe or launched games).
func hasRecordedAncestor(pid uint32, exe string, parents map[uint32]uint32, recorded map[uint32]string) bool {
	seen := map[uint32]bool{pid: true}
	for p := parents[pid]; p != 0 && !seen[p]; p = parents[p] {
		if anc, ok := recorded[p]; ok && strings.EqualFold(anc, exe) {
			return true
		}
		seen[p] = true
	}
	return false
}

func parentPIDs() map[uint32]uint32 {
	out := map[uint32]uint32{}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		out[pe.ProcessID] = pe.ParentProcessID
	}
	return out
}

func (e *Engine) publish() {
	buckets, outputs, _, _ := e.cfg.Snapshot()
	snap := &Snapshot{
		Buckets: make([]BucketView, len(buckets)),
		Outputs: make([]OutputView, len(outputs)),
		Blocks:  e.mix.Blocks(),
		Late:    e.mix.Late(),
		At:      time.Now(),
	}
	for i, b := range buckets {
		snap.Buckets[i] = BucketView{
			Bucket: b,
			Level:  float64(e.mix.Meter("bus:" + b.ID).Take()),
		}
	}
	e.mu.Lock()
	for i, o := range outputs {
		ov := OutputView{
			Output: o,
			Level:  float64(e.mix.Meter("out:" + o.ID).Take()),
		}
		if r := e.outs[o.ID]; r != nil {
			ov.Connected = r.connected.Load()
			if p := r.device.Load(); p != nil {
				ov.LiveName = *p
			}
			if pe := r.lastErr.Load(); pe != nil {
				ov.Err = *pe
			}
		}
		snap.Outputs[i] = ov
	}
	if e.mic != nil {
		snap.MicConnected = e.mic.connected.Load()
	}
	if e.mon != nil {
		snap.MonConnected = e.mon.connected.Load()
	}
	snap.MicLevel = float64(e.mix.Meter("bus:mic").Take())
	snap.MonLevel = float64(e.mix.Meter("bus:monitor").Take())
	snap.Apps = append([]AppView(nil), e.appViews...)
	e.mu.Unlock()
	e.snap.Store(snap)
}

// Stats returns live diagnostics for every capture and output edge.
func (e *Engine) Stats() (stats []EdgeStat, blocks, late uint64) {
	ms := func(frames int) float64 { return float64(frames) * 1000 / mixer.Rate }
	e.mu.Lock()
	for id, c := range e.caps {
		st := EdgeStat{ID: id, Kind: "in", Connected: c.connected.Load()}
		if ed := c.edge.Load(); ed != nil {
			st.FillMs, st.Underruns, st.Resets, st.PPM = ms(ed.Fill()), ed.Underruns(), ed.Resets(), ed.RatioPPM()
		}
		if pe := c.lastErr.Load(); pe != nil {
			st.Err = *pe
		}
		stats = append(stats, st)
	}
	if e.mic != nil {
		st := EdgeStat{ID: "mic", Kind: "in", Device: e.mic.dev, Connected: e.mic.connected.Load()}
		if ed := e.mic.edge.Load(); ed != nil {
			st.FillMs, st.Underruns, st.Resets, st.PPM = ms(ed.Fill()), ed.Underruns(), ed.Resets(), ed.RatioPPM()
		}
		if pe := e.mic.lastErr.Load(); pe != nil {
			st.Err = *pe
		}
		stats = append(stats, st)
	}
	if e.mon != nil {
		st := EdgeStat{ID: "monitor", Kind: "in", Device: e.mon.dev, Connected: e.mon.connected.Load()}
		if ed := e.mon.edge.Load(); ed != nil {
			st.FillMs, st.Underruns, st.Resets, st.PPM = ms(ed.Fill()), ed.Underruns(), ed.Resets(), ed.RatioPPM()
		}
		if pe := e.mon.lastErr.Load(); pe != nil {
			st.Err = *pe
		}
		stats = append(stats, st)
	}
	for id, o := range e.outs {
		dev, _ := o.target()
		if p := o.device.Load(); p != nil {
			dev = *p
		}
		st := EdgeStat{
			ID: id, Kind: "out", Device: dev,
			Connected:   o.connected.Load(),
			DeviceMs:    ms(int(o.bufFrames.Load())),
			HWUnderruns: o.hwUnderruns.Load(),
		}
		if ed := o.edge.Load(); ed != nil {
			st.FillMs, st.Underruns, st.Resets, st.PPM = ms(ed.Fill()), ed.Underruns(), ed.Resets(), ed.RatioPPM()
		}
		if pe := o.lastErr.Load(); pe != nil {
			st.Err = *pe
		}
		stats = append(stats, st)
	}
	e.mu.Unlock()
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].Kind != stats[j].Kind {
			return stats[i].Kind == "out"
		}
		return stats[i].ID < stats[j].ID
	})
	return stats, e.mix.Blocks(), e.mix.Late()
}

func (e *Engine) logHealth() {
	stats, _, late := e.Stats()
	e.mu.Lock()
	defer e.mu.Unlock()
	if late > e.lastLate {
		log.Printf("engine: health: mixer skipped %d late block(s) (total %d)", late-e.lastLate, late)
		e.lastLate = late
	}
	for _, s := range stats {
		key := s.Kind + ":" + s.ID
		cur := [3]uint64{s.Underruns, s.HWUnderruns, s.Resets}
		prev := e.lastHealth[key]
		if cur != prev {
			e.lastHealth[key] = cur
			log.Printf("engine: health: %s %s (+%d under, +%d hw_under, +%d resets; fill %.1f ms, %+d ppm)",
				s.Kind, s.ID, cur[0]-prev[0], cur[1]-prev[1], cur[2]-prev[2], s.FillMs, s.PPM)
		}
	}
}

func copyMapBool(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
