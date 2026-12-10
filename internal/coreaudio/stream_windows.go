package coreaudio

// Audio streams: reading sound out of Windows and writing it back in.
//
// Everything else in this package watches; this file moves samples. It is the
// floor the native engine (internal/mixer, internal/native) stands on, and the
// reason p1ped can run without Voicemeeter: three kinds of stream, all
// shared-mode WASAPI, all documented.
//
//   - OpenRender    - play into one output device (a headset, the Focusrite).
//   - OpenCapture   - record one input device (the Focusrite's mic channels).
//   - OpenProcess   - record ONE PROGRAM's sound, whatever device it plays to
//     ("process loopback", Windows 10 build 20348 and later).
//
// Every stream is float32, interleaved, at the rate and channel count the
// caller asks for. AUTOCONVERTPCM makes the Windows engine do the conversion
// (its channel matrixer and resampler), so a stereo mix can be written to a
// headset locked in 7.1 virtual surround.
//
// Vtable slots are counted from the mingw-w64 SDK headers on Windows 11
// (audioclient.h, mmdeviceapi.h - WinLibs UCRT, read 2026-10-19). The process
// loopback declarations are not in those headers; they come from Microsoft's
// audioclientactivationparams.h pages and from miniaudio 0.11.25, which
// defines the device path as L"VAD\\Process_Loopback".

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	kernel32ev          = syscall.NewLazyDLL("kernel32.dll")
	createEventW        = kernel32ev.NewProc("CreateEventW")
	waitForSingleObject = kernel32ev.NewProc("WaitForSingleObject")
	setEvent            = kernel32ev.NewProc("SetEvent")

	avrt                            = syscall.NewLazyDLL("avrt.dll")
	avSetMmThreadCharacteristicsW   = avrt.NewProc("AvSetMmThreadCharacteristicsW")
	avRevertMmThreadCharacteristics = avrt.NewProc("AvRevertMmThreadCharacteristics")

	mmdevapi                    = syscall.NewLazyDLL("mmdevapi.dll")
	activateAudioInterfaceAsync = mmdevapi.NewProc("ActivateAudioInterfaceAsync")
)

var (
	iidIAudioClient = GUID{0x1cb9ad4c, 0xdbfa, 0x4c32,
		[8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidIAudioRenderClient = GUID{0xf294acfc, 0x3146, 0x4483,
		[8]byte{0xa7, 0xbf, 0xad, 0xdc, 0xa7, 0xc2, 0x60, 0xe2}}
	iidIAudioCaptureClient = GUID{0xc8adbd64, 0xe71e, 0x48a0,
		[8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
	iidIAudioClock = GUID{0xcd63314f, 0x3fba, 0x4a1b,
		[8]byte{0x81, 0x2c, 0xef, 0x96, 0x35, 0x87, 0x28, 0xe7}}
	iidIUnknown = GUID{0x00000000, 0x0000, 0x0000,
		[8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIAgileObject = GUID{0x94ea2b94, 0xe9cc, 0x49e0,
		[8]byte{0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90}}
	iidIActivateAudioInterfaceCompletionHandler = GUID{0x41d949ab, 0x9862, 0x444a,
		[8]byte{0x80, 0xf6, 0xc2, 0x61, 0x33, 0x4d, 0xa5, 0xeb}}
)

const (
	audclntShareModeShared = 0

	streamFlagsLoopback         = 0x00020000
	streamFlagsEventCallback    = 0x00040000
	streamFlagsNoPersist        = 0x00080000
	streamFlagsSrcDefaultQualty = 0x08000000
	streamFlagsAutoConvertPCM   = 0x80000000

	bufferFlagsSilent = 0x2

	waveFormatIEEEFloat = 3

	// AUDCLNT_E_DEVICE_INVALIDATED: the device went away (unplugged, the
	// Bluetooth headset left). The stream is dead; reopen it later.
	audclntEDeviceInvalidated = 0x88890004

	waitObject0  = 0
	waitTimeout  = 0x102
	coinitMulti  = 0x0
	vtBlob       = 65
	eNoInterface = 0x80004002
)

// ErrDeviceGone is returned by a stream whose device disappeared. The engine
// treats it as "close and retry later", never as fatal.
var ErrDeviceGone = errors.New("audio device went away")

// waveFormatEx is WAVEFORMATEX. 18 bytes in C; Go pads this to 20, which is
// harmless because Windows reads cbSize (0) and stops.
type waveFormatEx struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	cbSize         uint16
}

func floatFormat(rate, channels int) waveFormatEx {
	return waveFormatEx{
		formatTag:      waveFormatIEEEFloat,
		channels:       uint16(channels),
		samplesPerSec:  uint32(rate),
		avgBytesPerSec: uint32(rate * channels * 4),
		blockAlign:     uint16(channels * 4),
		bitsPerSample:  32,
	}
}

// --- IAudioClient -----------------------------------------------------------
// IUnknown(3) + Initialize, GetBufferSize, GetStreamLatency, GetCurrentPadding,
// IsFormatSupported, GetMixFormat, GetDevicePeriod, Start, Stop, Reset,
// SetEventHandle, GetService                                       = 3..14
const (
	slotACInitialize        = 3
	slotACGetBufferSize     = 4
	slotACGetStreamLatency  = 5
	slotACGetCurrentPadding = 6
	slotACStart             = 10
	slotACStop              = 11
	slotACSetEventHandle    = 13
	slotACGetService        = 14
)

// IAudioRenderClient:  IUnknown(3) + GetBuffer, ReleaseBuffer = 3, 4
// IAudioCaptureClient: IUnknown(3) + GetBuffer, ReleaseBuffer, GetNextPacketSize = 3..5
// IAudioClock:         IUnknown(3) + GetFrequency, GetPosition, GetCharacteristics = 3..5
const (
	slotGetBuffer         = 3
	slotReleaseBuffer     = 4
	slotGetNextPacketSize = 5
	slotClockGetFrequency = 3
	slotClockGetPosition  = 4
)

// IMMDeviceEnumerator::GetDevice is slot 5 (after EnumAudioEndpoints 3 and
// GetDefaultAudioEndpoint 4, declared in com_windows.go).
const slotGetDevice = 5

// IActivateAudioInterfaceAsyncOperation: IUnknown(3) + GetActivateResult = 3
const slotGetActivateResult = 3

// Stream is one open WASAPI stream. Use it from ONE goroutine that has called
// runtime.LockOSThread - the same one that opened it - because the COM
// objects live in that thread's apartment.
type Stream struct {
	client  uintptr // IAudioClient
	service uintptr // IAudioRenderClient or IAudioCaptureClient
	clock   uintptr // IAudioClock, 0 for process loopback (it has none)
	event   uintptr

	isCapture bool
	frames    uint32 // the buffer's size in frames

	Rate     int
	Channels int
	Name     string // for logs and errors

	uninit func()
	mmcss  uintptr

	// Exclusive is true for a stream that owns its device: no engine, no
	// conversion. Its samples are 32-bit integers, written through scratch.
	Exclusive bool
	scratch   []float32
}

// BufferFrames is the size of the shared buffer Windows gave this stream.
func (s *Stream) BufferFrames() int { return int(s.frames) }

func streamErr(name string, hr uintptr) error {
	if uint32(hr) == audclntEDeviceInvalidated {
		return ErrDeviceGone
	}
	return hresult(name, hr)
}

// enterAudioThread prepares the calling (locked) thread for a stream: an MTA,
// so the activation callback and the stream need no marshalling, and the
// MMCSS "Pro Audio" class, so a busy game does not starve the mix.
func enterAudioThread() (uninit func(), mmcss uintptr, err error) {
	hr, _, _ := coInitializeEx.Call(0, coinitMulti)
	switch uint32(hr) {
	case 0, 1: // S_OK, S_FALSE: owe a CoUninitialize
		uninit = comUninit
	case 0x80010106: // RPC_E_CHANGED_MODE: usable, owe nothing
		uninit = func() {}
	default:
		return nil, 0, hresult("CoInitializeEx(MTA)", hr)
	}
	task, _ := syscall.UTF16PtrFromString("Pro Audio")
	var idx uint32
	mmcss, _, _ = avSetMmThreadCharacteristicsW.Call(uintptr(unsafe.Pointer(task)), uintptr(unsafe.Pointer(&idx)))
	return uninit, mmcss, nil
}

// OpenRender opens a shared-mode render stream on the device with this id.
// bufferMs is the shared buffer to ask for; Windows may round it up.
// The caller's goroutine must be locked to its OS thread.
func OpenRender(deviceID string, rate, channels, bufferMs int) (*Stream, error) {
	return openDevice(deviceID, rate, channels, bufferMs, false)
}

// OpenCapture opens a shared-mode capture stream on an input device.
func OpenCapture(deviceID string, rate, channels, bufferMs int) (*Stream, error) {
	return openDevice(deviceID, rate, channels, bufferMs, true)
}

// OpenRenderExclusive opens a device alone, at exactly this format, as 32-bit
// integer PCM - nothing between the samples and the driver.
//
// It exists for one device: Steam's "Streaming Microphone" pair, which copies
// raw bytes from its speaker side to its microphone side WITHOUT converting
// between the two sides' formats (measured on Windows 11 2026-10-19: speaker side
// 48 kHz 2 ch, microphone side 44.1 kHz 1 ch, both 32-bit; a 1 kHz tone
// came out at 460 Hz). Rendering in exclusive mode at the microphone side's
// own format makes the bytes mean the same thing on both sides.
func OpenRenderExclusive(deviceID string, rate, channels int) (s *Stream, err error) {
	uninit, mmcss, err := enterAudioThread()
	if err != nil {
		return nil, err
	}
	s = &Stream{Rate: rate, Channels: channels, Name: deviceID, uninit: uninit, mmcss: mmcss, Exclusive: true}
	defer func() {
		if err != nil {
			s.Close()
			s = nil
		}
	}()
	activate := func() error {
		enum, err := newDeviceEnumerator()
		if err != nil {
			return err
		}
		defer release(enum)
		id, err := syscall.UTF16PtrFromString(deviceID)
		if err != nil {
			return err
		}
		var dev uintptr
		hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDevice), enum, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
		if err := streamErr("IMMDeviceEnumerator::GetDevice", hr); err != nil {
			return err
		}
		defer release(dev)
		if name, err := deviceFriendlyName(dev); err == nil && name != "" {
			s.Name = name
		}
		s.client, err = deviceActivate(dev, &iidIAudioClient)
		return err
	}
	if err := activate(); err != nil {
		return s, err
	}

	// Exclusive event mode wants buffer duration == periodicity; start from
	// the device's default period.
	const slotACGetDevicePeriod = 9
	var defPeriod, minPeriod int64
	syscall.SyscallN(vtbl(s.client, slotACGetDevicePeriod), s.client,
		uintptr(unsafe.Pointer(&defPeriod)), uintptr(unsafe.Pointer(&minPeriod)))
	if defPeriod <= 0 {
		defPeriod = 100000 // 10 ms
	}
	f := extensibleFormat(rate, channels, 32, false)
	initWith := func(period int64) uintptr {
		hr, _, _ := syscall.SyscallN(vtbl(s.client, slotACInitialize), s.client,
			audclntShareModeExclusive, streamFlagsEventCallback, uintptr(period), uintptr(period),
			uintptr(unsafe.Pointer(&f[0])), 0)
		return hr
	}
	hr := initWith(defPeriod)
	const audclntEBufferSizeNotAligned = 0x88890019
	if uint32(hr) == audclntEBufferSizeNotAligned {
		// The documented recovery: read the aligned size, start over.
		var frames uint32
		syscall.SyscallN(vtbl(s.client, slotACGetBufferSize), s.client, uintptr(unsafe.Pointer(&frames)))
		release(s.client)
		s.client = 0
		if err := activate(); err != nil {
			return s, err
		}
		hr = initWith(int64(float64(10000000)*float64(frames)/float64(rate) + 0.5))
	}
	runtime.KeepAlive(f)
	if err := streamErr("IAudioClient::Initialize(exclusive)", hr); err != nil {
		return s, err
	}
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACGetBufferSize), s.client, uintptr(unsafe.Pointer(&s.frames)))
	if err := streamErr("IAudioClient::GetBufferSize", hr); err != nil {
		return s, err
	}
	ev, _, e := createEventW.Call(0, 0, 0, 0)
	if ev == 0 {
		return s, fmt.Errorf("CreateEvent: %v", e)
	}
	s.event = ev
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACSetEventHandle), s.client, s.event)
	if err := streamErr("IAudioClient::SetEventHandle", hr); err != nil {
		return s, err
	}
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACGetService), s.client, uintptr(unsafe.Pointer(&iidIAudioRenderClient)), uintptr(unsafe.Pointer(&s.service)))
	if err := streamErr("IAudioClient::GetService", hr); err != nil {
		return s, err
	}
	syscall.SyscallN(vtbl(s.client, slotACGetService), s.client, uintptr(unsafe.Pointer(&iidIAudioClock)), uintptr(unsafe.Pointer(&s.clock)))
	return s, nil
}

// OpenLoopback records what is being played to an OUTPUT device - the mix of
// every stream on it, the way OBS's "Audio Output Capture" does.
func OpenLoopback(deviceID string, rate, channels, bufferMs int) (*Stream, error) {
	return openDeviceFlags(deviceID, rate, channels, bufferMs, true, streamFlagsLoopback)
}

func openDevice(deviceID string, rate, channels, bufferMs int, capture bool) (s *Stream, err error) {
	return openDeviceFlags(deviceID, rate, channels, bufferMs, capture, 0)
}

func openDeviceFlags(deviceID string, rate, channels, bufferMs int, capture bool, extra uint32) (s *Stream, err error) {
	uninit, mmcss, err := enterAudioThread()
	if err != nil {
		return nil, err
	}
	s = &Stream{Rate: rate, Channels: channels, isCapture: capture, Name: deviceID, uninit: uninit, mmcss: mmcss}
	defer func() {
		if err != nil {
			s.Close()
			s = nil
		}
	}()

	enum, err := newDeviceEnumerator()
	if err != nil {
		return s, err
	}
	defer release(enum)

	id, err := syscall.UTF16PtrFromString(deviceID)
	if err != nil {
		return s, err
	}
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDevice), enum, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
	if err := streamErr("IMMDeviceEnumerator::GetDevice", hr); err != nil {
		return s, err
	}
	defer release(dev)
	if name, err := deviceFriendlyName(dev); err == nil && name != "" {
		s.Name = name
	}

	s.client, err = deviceActivate(dev, &iidIAudioClient)
	if err != nil {
		return s, err
	}
	return s, s.init(extra, bufferMs)
}

// OpenProcess opens a capture of one program's sound: pid and, with tree,
// every process it started. Which device the program plays to does not
// matter - Windows hands over the program's own streams.
func OpenProcess(pid uint32, rate, channels, bufferMs int) (s *Stream, err error) {
	uninit, mmcss, err := enterAudioThread()
	if err != nil {
		return nil, err
	}
	s = &Stream{Rate: rate, Channels: channels, isCapture: true, Name: fmt.Sprintf("pid %d", pid), uninit: uninit, mmcss: mmcss}
	defer func() {
		if err != nil {
			s.Close()
			s = nil
		}
	}()

	s.client, err = activateProcessLoopback(pid)
	if err != nil {
		return s, err
	}
	return s, s.init(streamFlagsLoopback, bufferMs)
}

func (s *Stream) init(extraFlags uint32, bufferMs int) error {
	format := floatFormat(s.Rate, s.Channels)
	flags := uint32(streamFlagsEventCallback|streamFlagsAutoConvertPCM) | extraFlags
	if extraFlags&streamFlagsLoopback == 0 {
		// A process capture refuses these with AUDCLNT_E_INVALID_STREAM_FLAG
		// (0x88890021, measured on Windows 11); Microsoft's sample passes exactly
		// LOOPBACK|EVENTCALLBACK|AUTOCONVERTPCM. Device streams take them:
		// better resampling, and no per-app volume Windows would remember.
		flags |= streamFlagsSrcDefaultQualty | streamFlagsNoPersist
	}
	hns := int64(bufferMs) * 10000
	hr, _, _ := syscall.SyscallN(vtbl(s.client, slotACInitialize), s.client,
		audclntShareModeShared, uintptr(flags), uintptr(hns), 0,
		uintptr(unsafe.Pointer(&format)), 0)
	if err := streamErr("IAudioClient::Initialize", hr); err != nil {
		return err
	}
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACGetBufferSize), s.client, uintptr(unsafe.Pointer(&s.frames)))
	if err := streamErr("IAudioClient::GetBufferSize", hr); err != nil {
		return err
	}

	ev, _, e := createEventW.Call(0, 0, 0, 0)
	if ev == 0 {
		return fmt.Errorf("CreateEvent: %v", e)
	}
	s.event = ev
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACSetEventHandle), s.client, s.event)
	if err := streamErr("IAudioClient::SetEventHandle", hr); err != nil {
		return err
	}

	iid := &iidIAudioRenderClient
	if s.isCapture {
		iid = &iidIAudioCaptureClient
	}
	hr, _, _ = syscall.SyscallN(vtbl(s.client, slotACGetService), s.client, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&s.service)))
	if err := streamErr("IAudioClient::GetService", hr); err != nil {
		return err
	}
	// The clock is optional: process loopback has none, and nothing here
	// depends on it beyond drift diagnostics.
	syscall.SyscallN(vtbl(s.client, slotACGetService), s.client, uintptr(unsafe.Pointer(&iidIAudioClock)), uintptr(unsafe.Pointer(&s.clock)))
	return nil
}

// Start starts the stream. A render stream should be pre-filled first, or the
// device's first period is a click.
func (s *Stream) Start() error {
	hr, _, _ := syscall.SyscallN(vtbl(s.client, slotACStart), s.client)
	return streamErr("IAudioClient::Start", hr)
}

// Wait blocks until Windows signals the stream (a period passed) or timeoutMs.
// It returns false on timeout - for a process capture that usually just means
// the program is silent, since Windows sends it no packets at all.
func (s *Stream) Wait(timeoutMs int) bool {
	r, _, _ := waitForSingleObject.Call(s.event, uintptr(timeoutMs))
	return r == waitObject0
}

// Padding is how many frames are queued in a render buffer and not yet played.
func (s *Stream) Padding() (int, error) {
	var n uint32
	hr, _, _ := syscall.SyscallN(vtbl(s.client, slotACGetCurrentPadding), s.client, uintptr(unsafe.Pointer(&n)))
	if err := streamErr("IAudioClient::GetCurrentPadding", hr); err != nil {
		return 0, err
	}
	return int(n), nil
}

// Write hands fill a slice of n frames (n*Channels samples) to write into, and
// queues it. n must not exceed BufferFrames()-Padding().
func (s *Stream) Write(n int, fill func(out []float32)) error {
	if n <= 0 {
		return nil
	}
	var data uintptr
	hr, _, _ := syscall.SyscallN(vtbl(s.service, slotGetBuffer), s.service, uintptr(n), uintptr(unsafe.Pointer(&data)))
	if err := streamErr("IAudioRenderClient::GetBuffer", hr); err != nil {
		return err
	}
	if s.Exclusive {
		if cap(s.scratch) < n*s.Channels {
			s.scratch = make([]float32, n*s.Channels)
		}
		buf := s.scratch[:n*s.Channels]
		fill(buf)
		out := unsafe.Slice((*int32)(unsafe.Pointer(data)), n*s.Channels)
		for i, v := range buf {
			switch {
			case v >= 1:
				out[i] = math.MaxInt32
			case v <= -1:
				out[i] = math.MinInt32
			default:
				out[i] = int32(v * 2147483648)
			}
		}
	} else {
		fill(unsafe.Slice((*float32)(unsafe.Pointer(data)), n*s.Channels))
	}
	hr, _, _ = syscall.SyscallN(vtbl(s.service, slotReleaseBuffer), s.service, uintptr(n), 0)
	return streamErr("IAudioRenderClient::ReleaseBuffer", hr)
}

// Read drains every packet waiting on a capture stream, handing each to take.
// A packet Windows marks silent arrives as nil with its frame count, so the
// caller keeps time without reading garbage.
func (s *Stream) Read(take func(in []float32, frames int)) error {
	return s.ReadTimed(func(in []float32, frames int, _ uint64) { take(in, frames) })
}

// ReadTimed is Read with each packet's timestamp: qpc is when its first
// frame was recorded, in 100 ns units of the performance counter (the
// u64QPCPosition of IAudioCaptureClient::GetBuffer). Two streams' stamps are
// on one clock, which is how the engine's added delay is measured.
func (s *Stream) ReadTimed(take func(in []float32, frames int, qpc uint64)) error {
	for {
		var n uint32
		hr, _, _ := syscall.SyscallN(vtbl(s.service, slotGetNextPacketSize), s.service, uintptr(unsafe.Pointer(&n)))
		if err := streamErr("IAudioCaptureClient::GetNextPacketSize", hr); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		var (
			data   uintptr
			frames uint32
			flags  uint32
			devPos uint64
			qpc    uint64
		)
		hr, _, _ = syscall.SyscallN(vtbl(s.service, slotGetBuffer), s.service,
			uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)),
			uintptr(unsafe.Pointer(&devPos)), uintptr(unsafe.Pointer(&qpc)))
		if err := streamErr("IAudioCaptureClient::GetBuffer", hr); err != nil {
			return err
		}
		if frames > 0 {
			if flags&bufferFlagsSilent != 0 || data == 0 {
				take(nil, int(frames), qpc)
			} else {
				take(unsafe.Slice((*float32)(unsafe.Pointer(data)), int(frames)*s.Channels), int(frames), qpc)
			}
		}
		hr, _, _ = syscall.SyscallN(vtbl(s.service, slotReleaseBuffer), s.service, uintptr(frames))
		if err := streamErr("IAudioCaptureClient::ReleaseBuffer", hr); err != nil {
			return err
		}
	}
}

// Position reads the device clock: frames played (render) or recorded so far,
// in the stream's own rate. ok is false when the stream has no clock.
func (s *Stream) Position() (frames float64, ok bool) {
	if s.clock == 0 {
		return 0, false
	}
	var freq, pos, qpc uint64
	syscall.SyscallN(vtbl(s.clock, slotClockGetFrequency), s.clock, uintptr(unsafe.Pointer(&freq)))
	hr, _, _ := syscall.SyscallN(vtbl(s.clock, slotClockGetPosition), s.clock, uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&qpc)))
	if int32(hr) < 0 || freq == 0 {
		return 0, false
	}
	return float64(pos) / float64(freq) * float64(s.Rate), true
}

// Close stops and releases everything, on the thread that opened it.
func (s *Stream) Close() {
	if s == nil {
		return
	}
	if s.client != 0 {
		syscall.SyscallN(vtbl(s.client, slotACStop), s.client)
	}
	release(s.clock)
	release(s.service)
	release(s.client)
	s.clock, s.service, s.client = 0, 0, 0
	if s.event != 0 {
		closeHandle.Call(s.event)
		s.event = 0
	}
	if s.mmcss != 0 {
		avRevertMmThreadCharacteristics.Call(s.mmcss)
		s.mmcss = 0
	}
	if s.uninit != nil {
		s.uninit()
		s.uninit = nil
	}
}

// --- process loopback activation ---------------------------------------------

// processLoopbackPath is VIRTUAL_AUDIO_DEVICE_PROCESS_LOOPBACK. miniaudio
// 0.11.25 spells it L"VAD\\Process_Loopback" in C, which is one backslash.
const processLoopbackPath = `VAD\Process_Loopback`

// activationParams is AUDIOCLIENT_ACTIVATION_PARAMS with its one union member,
// AUDIOCLIENT_PROCESS_LOOPBACK_PARAMS, laid out inline: three 4-byte fields.
// The enums are C's implicit 0, 1: ActivationType PROCESS_LOOPBACK = 1,
// ProcessLoopbackMode INCLUDE_TARGET_PROCESS_TREE = 0.
type activationParams struct {
	activationType uint32
	targetPID      uint32
	loopbackMode   uint32
}

// blobVariant is a PROPVARIANT holding VT_BLOB: vt at 0, BLOB{cbSize ULONG,
// pBlobData BYTE*} at 8, the pointer aligned to 16. 24 bytes, as PROPVARIANT is.
type blobVariant struct {
	vt       uint16
	_        [3]uint16
	cbSize   uint32
	_        uint32
	blobData uintptr
}

// completionHandler is a COM object Windows calls back into: a vtable pointer
// first, as COM requires, then our state. It answers IUnknown,
// IActivateAudioInterfaceCompletionHandler and IAgileObject - the last is how
// the sample's FtmBase and miniaudio both say "call me from any thread".
type completionHandler struct {
	vtbl *[4]uintptr
	refs int32
	// done is a Windows event, not a Go channel: the callback arrives on a
	// thread Go did not start, and a goroutine parked on a channel that only
	// such a thread can close is, to Go's deadlock detector, stuck forever
	// (it killed the first run with "all goroutines are asleep").
	done uintptr
}

var (
	handlerOnce sync.Once
	handlerVtbl [4]uintptr

	// live keeps every handler Windows may still call reachable, so the GC
	// never frees one under it. Removed when Windows releases its last ref.
	liveMu sync.Mutex
	live   = map[uintptr]*completionHandler{}
)

func guidAt(p uintptr) GUID { return *(*GUID)(unsafe.Pointer(p)) }

func initHandlerVtbl() {
	handlerVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		g := guidAt(riid)
		if g != iidIUnknown && g != iidIActivateAudioInterfaceCompletionHandler && g != iidIAgileObject {
			*(*uintptr)(unsafe.Pointer(ppv)) = 0
			return eNoInterface
		}
		*(*uintptr)(unsafe.Pointer(ppv)) = this
		h := handlerFor(this)
		if h != nil {
			atomic.AddInt32(&h.refs, 1)
		}
		return 0
	})
	handlerVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr {
		h := handlerFor(this)
		if h == nil {
			return 1
		}
		return uintptr(atomic.AddInt32(&h.refs, 1))
	})
	handlerVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr {
		h := handlerFor(this)
		if h == nil {
			return 0
		}
		n := atomic.AddInt32(&h.refs, -1)
		if n == 0 {
			liveMu.Lock()
			delete(live, this)
			liveMu.Unlock()
		}
		return uintptr(n)
	})
	handlerVtbl[3] = syscall.NewCallback(func(this, op uintptr) uintptr {
		if h := handlerFor(this); h != nil {
			setEvent.Call(h.done)
		}
		return 0
	})
}

func handlerFor(this uintptr) *completionHandler {
	liveMu.Lock()
	defer liveMu.Unlock()
	return live[this]
}

func activateProcessLoopback(pid uint32) (uintptr, error) {
	if err := activateAudioInterfaceAsync.Find(); err != nil {
		return 0, fmt.Errorf("process capture needs Windows 10 build 20348 or later: %w", err)
	}
	handlerOnce.Do(initHandlerVtbl)

	ev, _, e := createEventW.Call(0, 1, 0, 0) // manual reset, unsignalled
	if ev == 0 {
		return 0, fmt.Errorf("CreateEvent: %v", e)
	}
	defer closeHandle.Call(ev)
	h := &completionHandler{vtbl: &handlerVtbl, refs: 1, done: ev}
	this := uintptr(unsafe.Pointer(h))
	liveMu.Lock()
	live[this] = h
	liveMu.Unlock()
	defer syscall.SyscallN(handlerVtbl[2], this) // our own reference

	params := activationParams{activationType: 1, targetPID: pid, loopbackMode: 0}
	pv := blobVariant{vt: vtBlob, cbSize: uint32(unsafe.Sizeof(params)), blobData: uintptr(unsafe.Pointer(&params))}
	path, _ := syscall.UTF16PtrFromString(processLoopbackPath)

	var op uintptr
	hr, _, _ := activateAudioInterfaceAsync.Call(
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&iidIAudioClient)),
		uintptr(unsafe.Pointer(&pv)),
		this,
		uintptr(unsafe.Pointer(&op)))
	runtime.KeepAlive(&params)
	if err := hresult("ActivateAudioInterfaceAsync", hr); err != nil {
		return 0, err
	}
	defer release(op)

	if r, _, _ := waitForSingleObject.Call(ev, 5000); r != waitObject0 {
		return 0, fmt.Errorf("process capture of pid %d: Windows never answered the activation", pid)
	}
	runtime.KeepAlive(&pv)

	var (
		activateHR uintptr
		unk        uintptr
	)
	hr, _, _ = syscall.SyscallN(vtbl(op, slotGetActivateResult), op,
		uintptr(unsafe.Pointer(&activateHR)), uintptr(unsafe.Pointer(&unk)))
	if err := hresult("GetActivateResult", hr); err != nil {
		return 0, err
	}
	if err := hresult(fmt.Sprintf("process capture of pid %d", pid), uintptr(uint32(activateHR))); err != nil {
		release(unk)
		return 0, err
	}
	defer release(unk)
	return queryInterface(unk, &iidIAudioClient)
}
