// Package mixer is p1ped's own audio engine: the part of Voicemeeter it
// replaces. It sums sources (one per program, the mic, the soundboard) into
// buses (the buckets), and sends each bus at its own level to every output.
//
// It knows nothing about Windows. Sound arrives through Push and leaves
// through Pull, each called from a device thread the native engine owns; the
// mix itself runs on one goroutine at the system clock. Every device runs on
// its own crystal, so each edge between a device and the mix is a ring buffer
// read through an adaptive resampler that keeps the ring at a target fill:
// clock drift becomes a pitch change of a few parts per million instead of a
// click every few minutes. See PLAN-no-voicemeeter.md §Q3.
package mixer

import "sync/atomic"

// Channels is fixed: the mix is stereo, 32-bit float, at Rate.
const Channels = 2

// Ring is a single-producer, single-consumer queue of stereo frames. The
// producer only moves w and the consumer only moves r, so neither needs a
// lock; a device thread and the mixer can share one without ever blocking
// each other.
type Ring struct {
	buf  []float32
	mask uint64
	w    atomic.Uint64 // frames ever written
	r    atomic.Uint64 // frames ever read
}

// NewRing holds at least frames frames (rounded up to a power of two).
func NewRing(frames int) *Ring {
	n := uint64(1)
	for n < uint64(frames) {
		n <<= 1
	}
	return &Ring{buf: make([]float32, n*Channels), mask: n - 1}
}

// Cap is how many frames fit.
func (r *Ring) Cap() int { return int(r.mask + 1) }

// Fill is how many frames are waiting to be read.
func (r *Ring) Fill() int { return int(r.w.Load() - r.r.Load()) }

// Write queues interleaved frames and returns how many fitted. A full ring
// drops the newest frames, not the oldest: only the consumer may move r.
func (r *Ring) Write(src []float32) int {
	n := uint64(len(src) / Channels)
	w, rd := r.w.Load(), r.r.Load()
	space := uint64(r.Cap()) - (w - rd)
	if n > space {
		n = space
	}
	for i := uint64(0); i < n; i++ {
		j := ((w + i) & r.mask) * Channels
		r.buf[j] = src[i*Channels]
		r.buf[j+1] = src[i*Channels+1]
	}
	r.w.Store(w + n)
	return int(n)
}

// WriteSilence queues n silent frames.
func (r *Ring) WriteSilence(n int) int {
	w, rd := r.w.Load(), r.r.Load()
	space := uint64(r.Cap()) - (w - rd)
	if uint64(n) > space {
		n = int(space)
	}
	for i := 0; i < n; i++ {
		j := ((w + uint64(i)) & r.mask) * Channels
		r.buf[j], r.buf[j+1] = 0, 0
	}
	r.w.Store(w + uint64(n))
	return n
}

// Read takes up to len(dst)/Channels frames and returns how many it took.
func (r *Ring) Read(dst []float32) int {
	n := uint64(len(dst) / Channels)
	w, rd := r.w.Load(), r.r.Load()
	if avail := w - rd; n > avail {
		n = avail
	}
	for i := uint64(0); i < n; i++ {
		j := ((rd + i) & r.mask) * Channels
		dst[i*Channels] = r.buf[j]
		dst[i*Channels+1] = r.buf[j+1]
	}
	r.r.Store(rd + n)
	return int(n)
}

// Skip drops up to n frames from the read side.
func (r *Ring) Skip(n int) int {
	w, rd := r.w.Load(), r.r.Load()
	if avail := w - rd; uint64(n) > avail {
		n = int(avail)
	}
	r.r.Store(rd + uint64(n))
	return n
}
