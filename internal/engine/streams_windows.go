//go:build windows

package engine

import (
	"fmt"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/0p3nMike/p1ped/internal/coreaudio"
	"github.com/0p3nMike/p1ped/internal/mixer"
)

const (
	retryEvery     = 2 * time.Second
	renderBufferMs = 30  // 3 WASAPI periods (~1440 frames at 48 kHz)
	outSlackFrames = 480 // 10 ms extra output ring cushion
	srcTarget      = 960 // 20 ms capture ring cushion (two 10 ms periods)
)

type outputRunner struct {
	id  string
	mix *mixer.Mixer

	mu     sync.Mutex
	want   string
	stream bool // mute endpoint so OBS captures it silently

	connected   atomic.Bool
	edge        atomic.Pointer[mixer.Edge]
	bufFrames   atomic.Int64
	device      atomic.Pointer[string]
	lastErr     atomic.Pointer[string]
	hwUnderruns atomic.Uint64

	reopen chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

func newOutputRunner(m *mixer.Mixer, id, device string, stream bool) *outputRunner {
	o := &outputRunner{
		id:     id,
		mix:    m,
		want:   device,
		stream: stream,
		reopen: make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *outputRunner) setDevice(name string, stream bool) {
	o.mu.Lock()
	changed := o.want != name || o.stream != stream
	o.want, o.stream = name, stream
	o.mu.Unlock()
	if changed {
		o.reconnect()
	}
}

func (o *outputRunner) reconnect() {
	select {
	case o.reopen <- struct{}{}:
	default:
	}
}

func (o *outputRunner) target() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.want, o.stream
}

func (o *outputRunner) close() {
	close(o.stop)
	<-o.done
}

func (o *outputRunner) note(err error) {
	s := err.Error()
	if p := o.lastErr.Load(); p == nil || *p != s {
		log.Printf("engine: output %s: %v", o.id, err)
	}
	o.lastErr.Store(&s)
}

func (o *outputRunner) run() {
	defer close(o.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for {
		err := o.serve()
		o.connected.Store(false)
		o.device.Store(nil)
		o.mix.RemoveOutput(o.id)
		if err != nil {
			o.note(err)
		}
		select {
		case <-o.stop:
			return
		case <-o.reopen:
		case <-time.After(retryEvery):
		}
	}
}

func (o *outputRunner) serve() error {
	want, isStream := o.target()
	if want == "" {
		return nil
	}
	devs, err := coreaudio.Devices()
	if err != nil {
		return err
	}
	dev, ok := resolveDevice(devs, want)
	if !ok {
		return nil
	}
	if isStream {
		_ = coreaudio.SetEndpointMute(dev.ID, true)
	}
	s, err := coreaudio.OpenRender(dev.ID, mixer.Rate, mixer.Channels, renderBufferMs)
	if err != nil {
		return fmt.Errorf("open %s: %w", dev.Full, err)
	}
	defer s.Close()

	target := s.BufferFrames()*mixer.Rate/s.Rate + outSlackFrames
	edge := o.mix.AddOutput(o.id, s.Rate, target, false)
	o.edge.Store(edge)
	o.bufFrames.Store(int64(s.BufferFrames()))
	defer o.edge.Store(nil)

	stereo := make([]float32, s.BufferFrames()*mixer.Channels)
	fill := func(out []float32) {
		n := len(out) / s.Channels
		buf := stereo[:n*mixer.Channels]
		edge.Pull(buf, mixer.Now())
		copy(out, buf)
	}
	if err := s.Write(s.BufferFrames(), func(out []float32) { clear(out) }); err != nil {
		return err
	}
	if err := s.Start(); err != nil {
		return err
	}
	o.device.Store(&s.Name)
	o.connected.Store(true)
	o.lastErr.Store(nil)
	log.Printf("engine: %s playing to %s (%d Hz, %d ch, buffer %d)", o.id, s.Name, s.Rate, s.Channels, s.BufferFrames())

	for {
		select {
		case <-o.stop:
			return nil
		case <-o.reopen:
			return nil
		default:
		}
		if !s.Wait(250) {
			continue
		}
		pad, err := s.Padding()
		if err != nil {
			return err
		}
		if pad == 0 {
			o.hwUnderruns.Add(1)
		}
		if n := s.BufferFrames() - pad; n > 0 {
			if err := s.Write(n, fill); err != nil {
				return err
			}
		}
	}
}

type captureRunner struct {
	id   string
	pid  uint32 // non-zero for process loopback
	dev  string // non-empty for hardware capture
	mix  *mixer.Mixer
	bus  string
	proc func([]float32)

	connected atomic.Bool
	edge      atomic.Pointer[mixer.Edge]
	lastErr   atomic.Pointer[string]

	reopen chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

func newProcessCapture(m *mixer.Mixer, id string, pid uint32, bus string) *captureRunner {
	c := &captureRunner{
		id: id, pid: pid, mix: m, bus: bus,
		reopen: make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go c.run()
	return c
}

func newDeviceCapture(m *mixer.Mixer, id, dev, bus string, proc func([]float32)) *captureRunner {
	c := &captureRunner{
		id: id, dev: dev, mix: m, bus: bus, proc: proc,
		reopen: make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go c.run()
	return c
}

func (c *captureRunner) reconnect() {
	select {
	case c.reopen <- struct{}{}:
	default:
	}
}

func (c *captureRunner) close() {
	close(c.stop)
	<-c.done
}

func (c *captureRunner) run() {
	defer close(c.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for {
		err := c.serve()
		c.connected.Store(false)
		c.mix.RemoveSource(c.id)
		if err != nil {
			s := err.Error()
			if p := c.lastErr.Load(); p == nil || *p != s {
				log.Printf("engine: capture %s: %v", c.id, err)
			}
			c.lastErr.Store(&s)
		}
		if c.pid != 0 {
			select {
			case <-c.stop:
			case <-c.reopen:
				continue
			}
			return
		}
		select {
		case <-c.stop:
			return
		case <-c.reopen:
		case <-time.After(retryEvery):
		}
	}
}

func (c *captureRunner) serve() error {
	var (
		s   *coreaudio.Stream
		err error
	)
	if c.pid != 0 {
		s, err = coreaudio.OpenProcess(c.pid, mixer.Rate, mixer.Channels, 20)
	} else {
		if c.dev == "" {
			return nil
		}
		caps, derr := coreaudio.CaptureDevices()
		if derr != nil {
			return derr
		}
		d, ok := resolveDevice(caps, c.dev)
		if !ok {
			return nil
		}
		s, err = coreaudio.OpenCapture(d.ID, mixer.Rate, mixer.Channels, 20)
	}
	if err != nil {
		return err
	}
	defer s.Close()

	edge := c.mix.AddSource(c.id, c.bus, mixer.Rate, srcTarget)
	c.edge.Store(edge)
	defer c.edge.Store(nil)
	if err := s.Start(); err != nil {
		return err
	}
	c.connected.Store(true)
	c.lastErr.Store(nil)
	var buf []float32
	for {
		select {
		case <-c.stop:
			return nil
		case <-c.reopen:
			return nil
		default:
		}
		if !s.Wait(200) {
			continue
		}
		err := s.Read(func(in []float32, frames int) {
			now := mixer.Now()
			if in == nil && c.proc == nil {
				edge.PushSilence(frames, now)
				return
			}
			if cap(buf) < frames*mixer.Channels {
				buf = make([]float32, frames*mixer.Channels)
			}
			b := buf[:frames*mixer.Channels]
			if in == nil {
				clear(b)
			} else {
				copy(b, in)
			}
			if c.proc != nil {
				c.proc(b)
			}
			edge.Push(b, now)
		})
		if err != nil {
			return err
		}
	}
}
