package coreaudio

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var iidIAudioEndpointVolume = GUID{0x5cdf2c82, 0x841e, 0x4546,
	[8]byte{0x97, 0x22, 0x0c, 0xf7, 0x40, 0x78, 0x22, 0x9a}}

// --- IAudioEndpointVolume ---------------------------------------------------
// IUnknown(3) + RegisterControlChangeNotify, UnregisterControlChangeNotify,
// GetChannelCount, SetMasterVolumeLevel, SetMasterVolumeLevelScalar,
// GetMasterVolumeLevel, GetMasterVolumeLevelScalar, SetChannelVolumeLevel,
// SetChannelVolumeLevelScalar, GetChannelVolumeLevel,
// GetChannelVolumeLevelScalar, SetMute, GetMute, ...          = 3..15
// (mingw-w64 endpointvolume.h).
const (
	slotEVSetMute = 14
	slotEVGetMute = 15
)

// withEndpointVolume opens a device's IAudioEndpointVolume and runs fn on it.
func withEndpointVolume(deviceID string, fn func(ev uintptr) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return err
	}
	defer uninit()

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
	if err := hresult("IMMDeviceEnumerator::GetDevice", hr); err != nil {
		return err
	}
	defer release(dev)
	ev, err := deviceActivate(dev, &iidIAudioEndpointVolume)
	if err != nil {
		return err
	}
	defer release(ev)
	return fn(ev)
}

// EndpointMuted reports a device's own mute switch (the one in Windows' sound
// settings), not any app's.
func EndpointMuted(deviceID string) (bool, error) {
	var muted int32
	err := withEndpointVolume(deviceID, func(ev uintptr) error {
		hr, _, _ := syscall.SyscallN(vtbl(ev, slotEVGetMute), ev, uintptr(unsafe.Pointer(&muted)))
		return hresult("IAudioEndpointVolume::GetMute", hr)
	})
	return muted != 0, err
}

// SetEndpointMute flips a device's own mute switch.
func SetEndpointMute(deviceID string, mute bool) error {
	var b uintptr
	if mute {
		b = 1
	}
	return withEndpointVolume(deviceID, func(ev uintptr) error {
		hr, _, _ := syscall.SyscallN(vtbl(ev, slotEVSetMute), ev, b, 0)
		return hresult("IAudioEndpointVolume::SetMute", hr)
	})
}

// MixFormat is a device's shared-mode format: what the Windows engine runs it
// at, and what every stream on it is converted to.
type MixFormat struct {
	Rate     int
	Channels int
	Bits     int
	Tag      int // 1 PCM, 3 float, 0xFFFE extensible
}

const slotACGetMixFormat = 8

// DeviceMixFormat reads a device's shared-mode format.
func DeviceMixFormat(deviceID string) (MixFormat, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return MixFormat{}, err
	}
	defer uninit()
	enum, err := newDeviceEnumerator()
	if err != nil {
		return MixFormat{}, err
	}
	defer release(enum)
	id, err := syscall.UTF16PtrFromString(deviceID)
	if err != nil {
		return MixFormat{}, err
	}
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDevice), enum, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
	if err := hresult("IMMDeviceEnumerator::GetDevice", hr); err != nil {
		return MixFormat{}, err
	}
	defer release(dev)
	client, err := deviceActivate(dev, &iidIAudioClient)
	if err != nil {
		return MixFormat{}, err
	}
	defer release(client)
	var wf *waveFormatEx
	hr, _, _ = syscall.SyscallN(vtbl(client, slotACGetMixFormat), client, uintptr(unsafe.Pointer(&wf)))
	if err := hresult("IAudioClient::GetMixFormat", hr); err != nil {
		return MixFormat{}, err
	}
	defer coTaskMemFree.Call(uintptr(unsafe.Pointer(wf)))
	return MixFormat{Rate: int(wf.samplesPerSec), Channels: int(wf.channels), Bits: int(wf.bitsPerSample), Tag: int(wf.formatTag)}, nil
}

// extensibleFormat builds a WAVEFORMATEXTENSIBLE: the 18-byte WAVEFORMATEX
// (cbSize 22), then wValidBitsPerSample, dwChannelMask and the SubFormat GUID
// (mmreg.h; byte-packed, so it is assembled by hand - a Go struct would pad
// the GUID). 40 bytes.
func extensibleFormat(rate, channels, bits int, float bool) []byte {
	b := make([]byte, 40)
	le16 := func(o int, v uint16) { b[o], b[o+1] = byte(v), byte(v>>8) }
	le32 := func(o int, v uint32) {
		for i := 0; i < 4; i++ {
			b[o+i] = byte(v >> (8 * i))
		}
	}
	block := channels * bits / 8
	le16(0, 0xfffe)
	le16(2, uint16(channels))
	le32(4, uint32(rate))
	le32(8, uint32(rate*block))
	le16(12, uint16(block))
	le16(14, uint16(bits))
	le16(16, 22)
	le16(18, uint16(bits))
	mask := uint32(0x4) // SPEAKER_FRONT_CENTER
	if channels == 2 {
		mask = 0x3 // FRONT_LEFT | FRONT_RIGHT
	}
	le32(20, mask)
	// KSDATAFORMAT_SUBTYPE_PCM 00000001-0000-0010-8000-00aa00389b71, or
	// _IEEE_FLOAT 00000003-... (ksmedia.h).
	sub := uint32(1)
	if float {
		sub = 3
	}
	le32(24, sub)
	le16(28, 0x0000)
	le16(30, 0x0010)
	copy(b[32:], []byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71})
	return b
}

const (
	slotACIsFormatSupported   = 7
	audclntShareModeExclusive = 1
)

// ExclusiveSupported asks a device whether it takes this format in exclusive
// mode - the raw format reaches the driver unconverted.
func ExclusiveSupported(deviceID string, rate, channels, bits int, float bool) (bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return false, err
	}
	defer uninit()
	enum, err := newDeviceEnumerator()
	if err != nil {
		return false, err
	}
	defer release(enum)
	id, _ := syscall.UTF16PtrFromString(deviceID)
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDevice), enum, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
	if err := hresult("GetDevice", hr); err != nil {
		return false, err
	}
	defer release(dev)
	client, err := deviceActivate(dev, &iidIAudioClient)
	if err != nil {
		return false, err
	}
	defer release(client)
	f := extensibleFormat(rate, channels, bits, float)
	hr, _, _ = syscall.SyscallN(vtbl(client, slotACIsFormatSupported), client,
		audclntShareModeExclusive, uintptr(unsafe.Pointer(&f[0])), 0)
	runtime.KeepAlive(f)
	return hr == 0, nil
}

// PKEY_AudioEngine_DeviceFormat (mmdeviceapi.h): the format the driver itself
// runs at, behind the engine's float mix format. A VT_BLOB holding a
// WAVEFORMATEX (or EXTENSIBLE).
var pkeyDeviceFormat = propertyKey{
	fmtid: GUID{0xf19f064d, 0x082c, 0x4e27, [8]byte{0xbc, 0x73, 0x68, 0x82, 0xa1, 0xbb, 0x8e, 0x4c}},
	pid:   0,
}

// DeviceFormat reads the format a device's driver runs at.
func DeviceFormat(deviceID string) (f MixFormat, sub uint32, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return f, 0, err
	}
	defer uninit()
	enum, err := newDeviceEnumerator()
	if err != nil {
		return f, 0, err
	}
	defer release(enum)
	id, _ := syscall.UTF16PtrFromString(deviceID)
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDevice), enum, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
	if err := hresult("GetDevice", hr); err != nil {
		return f, 0, err
	}
	defer release(dev)
	var store uintptr
	hr, _, _ = syscall.SyscallN(vtbl(dev, slotDevOpenPropertyStore), dev, 0, uintptr(unsafe.Pointer(&store)))
	if err := hresult("OpenPropertyStore", hr); err != nil {
		return f, 0, err
	}
	defer release(store)
	var pv blobVariant
	hr, _, _ = syscall.SyscallN(vtbl(store, slotPropGetValue), store, uintptr(unsafe.Pointer(&pkeyDeviceFormat)), uintptr(unsafe.Pointer(&pv)))
	if err := hresult("GetValue(DeviceFormat)", hr); err != nil {
		return f, 0, err
	}
	defer propVariantClearProc.Call(uintptr(unsafe.Pointer(&pv)))
	if pv.vt != vtBlob || pv.cbSize < 16 || pv.blobData == 0 {
		return f, 0, fmt.Errorf("device format: vt %d, %d bytes", pv.vt, pv.cbSize)
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(pv.blobData)), pv.cbSize)
	u16 := func(o int) int { return int(b[o]) | int(b[o+1])<<8 }
	f = MixFormat{Tag: u16(0), Channels: u16(2), Rate: u16(4) | u16(6)<<16, Bits: u16(14)}
	if f.Tag == 0xfffe && len(b) >= 28 {
		sub = uint32(u16(24) | u16(26)<<16)
	}
	return f, sub, nil
}

// IPolicyConfig: what the Sound control panel uses to set the default device.
// Undocumented but stable since Windows 7; the slot layout is the one
// stream\fix-audio-default.py declares and has run in production since
// 2026-08 - IUnknown(3) + GetMixFormat, GetDeviceFormat, ResetDeviceFormat,
// SetDeviceFormat, GetProcessingPeriod, SetProcessingPeriod, GetShareMode,
// SetShareMode, GetPropertyValue, SetPropertyValue, SetDefaultEndpoint = 13.
var (
	clsidPolicyConfigClient = GUID{0x870af99c, 0x171d, 0x4f9e,
		[8]byte{0xaf, 0x0d, 0xe6, 0x3d, 0xf4, 0x0c, 0x2b, 0xc9}}
	iidIPolicyConfig = GUID{0xf8679f50, 0x850a, 0x41cf,
		[8]byte{0x9c, 0x72, 0x43, 0x0f, 0x29, 0x02, 0x90, 0xc8}}
)

const slotPCSetDefaultEndpoint = 13

// SetDefaultOutput makes a device Windows' default output for all three
// roles (console, multimedia, communications).
func SetDefaultOutput(deviceID string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return err
	}
	defer uninit()
	var pc uintptr
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidPolicyConfigClient)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIPolicyConfig)), uintptr(unsafe.Pointer(&pc)))
	if err := hresult("CoCreateInstance(PolicyConfigClient)", hr); err != nil {
		return err
	}
	defer release(pc)
	id, err := syscall.UTF16PtrFromString(deviceID)
	if err != nil {
		return err
	}
	for role := 0; role < 3; role++ {
		hr, _, _ := syscall.SyscallN(vtbl(pc, slotPCSetDefaultEndpoint), pc, uintptr(unsafe.Pointer(id)), uintptr(role))
		if err := hresult("IPolicyConfig::SetDefaultEndpoint", hr); err != nil {
			return err
		}
	}
	return nil
}
