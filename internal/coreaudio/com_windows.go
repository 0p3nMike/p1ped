// Package coreaudio is Windows per-app audio: which programs are making sound,
// on which device, how loud.
//
// This is the same Core Audio session API the Windows volume mixer sits on,
// which is the point: it does not care whether Voicemeeter, SteelSeries Sonar,
// or nothing at all owns the routing. To Windows those are all just render
// devices, and every app playing sound holds a session on one of them.
//
// The two behaviours that matter most are enumerating EVERY render device
// rather than only the default (apps can hold sessions across multiple
// devices) and filtering out phantom sessions.
//
// # Why the COM is hand-written
//
// The obvious dependency is moutend/go-wca, and DESIGN.md originally called for
// forking it. Both of the bugs that fork was meant to fix were confirmed
// present in the current source on 2026-08-11:
//
//   - ISimpleAudioVolume.GetMute passes a *bool - one byte - where COM writes a
//     four-byte BOOL, corrupting three adjacent bytes of Go stack on a call the
//     app list makes constantly.
//   - IAudioMeterInformationVtbl declares GetChannelsPeakValues before
//     GetMeteringChannelCount; the real MMDevAPI order is the reverse, so those
//     two call each other. QueryHardwareSupport dispatches through the
//     GetMeteringChannelCount slot as well, which is a third bug in the same
//     file.
//
// p1ped needs four interfaces out of that library's forty. Writing them here
// is smaller than maintaining a fork of an unmaintained library, keeps the hot
// path free of third-party bugs, and matches what internal/routing already does
// for the endpoint API. Every vtable index below is counted from the interface
// declaration in the Windows SDK headers and named in a comment, because a
// miscounted slot calls an arbitrary function pointer.
package coreaudio

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	ole32            = syscall.NewLazyDLL("ole32.dll")
	coInitializeEx   = ole32.NewProc("CoInitializeEx")
	coUninitialize   = ole32.NewProc("CoUninitialize")
	coCreateInstance = ole32.NewProc("CoCreateInstance")
	coTaskMemFree    = ole32.NewProc("CoTaskMemFree")

	// PropVariantClear is exported by ole32, not propsys - propsys re-exports
	// the PSxxx helpers but not this one, and asking it for the symbol panics
	// at first use rather than at load.
	propVariantClearProc = ole32.NewProc("PropVariantClear")
)

// GUID as Windows lays it out: the first three fields are little-endian.
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidMMDeviceEnumerator = GUID{0xbcde0395, 0xe52f, 0x467c,
		[8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	iidIMMDeviceEnumerator = GUID{0xa95664d2, 0x9614, 0x4f35,
		[8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	iidIAudioSessionManager2 = GUID{0x77aa99a0, 0x1bd6, 0x484f,
		[8]byte{0x8b, 0xc7, 0x2c, 0x65, 0x4c, 0x9a, 0x9b, 0x6f}}
	iidIAudioSessionControl2 = GUID{0xbfb7ff88, 0x7239, 0x4fc9,
		[8]byte{0x8f, 0xa2, 0x07, 0xc9, 0x50, 0xbe, 0x9c, 0x6d}}
	iidISimpleAudioVolume = GUID{0x87ce5498, 0x68d6, 0x44e5,
		[8]byte{0x92, 0x15, 0x6d, 0xa4, 0x7e, 0xf8, 0x83, 0xd8}}
	iidIAudioMeterInformation = GUID{0xc02216f6, 0x8c67, 0x4b5b,
		[8]byte{0x9d, 0x00, 0xd0, 0x08, 0xe7, 0x3e, 0x00, 0x64}}
)

const (
	clsctxAll = 0x17

	coinitApartmentThreaded = 0x2

	// EDataFlow
	eRender  = 0
	eCapture = 1

	// ERole. Windows keeps a separate default per role; Discord and its kin
	// follow the communications one.
	eRoleConsole        = 0
	eRoleCommunications = 2

	// DEVICE_STATE
	deviceStateActive = 0x1

	// AudioSessionState
	sessionStateInactive = 0
	sessionStateActive   = 1
	sessionStateExpired  = 2
)

// hresult turns a COM return code into an error.
func hresult(name string, hr uintptr) error {
	if int32(hr) >= 0 {
		return nil
	}
	return fmt.Errorf("%s failed: 0x%08x", name, uint32(hr))
}

// vtbl returns the function pointer at a vtable slot.
//
// Every caller names the interface and counts the slot in a comment. A wrong
// index here is not a compile error and not a panic - it calls whatever
// function happens to sit at that offset, with the wrong arguments.
func vtbl(obj uintptr, slot int) uintptr {
	table := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(table + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

// The three IUnknown slots every COM interface starts with.
const (
	slotQueryInterface = 0
	slotAddRef         = 1
	slotRelease        = 2
)

func release(obj uintptr) {
	if obj == 0 {
		return
	}
	syscall.SyscallN(vtbl(obj, slotRelease), obj)
}

func queryInterface(obj uintptr, iid *GUID) (uintptr, error) {
	var out uintptr
	hr, _, _ := syscall.SyscallN(vtbl(obj, slotQueryInterface),
		obj, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if err := hresult("QueryInterface", hr); err != nil {
		return 0, err
	}
	return out, nil
}

// comInit initialises COM on the calling goroutine's thread and returns the
// function that undoes it.
//
// The caller must already be pinned with runtime.LockOSThread: COM apartments
// are per-thread, and a goroutine that migrates to another thread mid-walk is
// calling into an apartment it never entered.
//
// THE REFCOUNT RULE, and why this returns a func instead of an error alone:
//
//	S_OK   -- this call entered the apartment. It owes a CoUninitialize.
//	S_FALSE -- the thread was ALREADY initialised; this call still incremented
//	           the count, so it also owes a CoUninitialize.
//	RPC_E_CHANGED_MODE -- the thread is in a DIFFERENT apartment model. The
//	           call FAILED and did NOT increment anything. Calling
//	           CoUninitialize here decrements a count this code never took,
//	           which can tear down an apartment somebody else is still using.
//
// Until 2026-09-08 comInit returned nil for all three and every one of its six
// call sites ran `defer comUninit()`, so the third case over-decremented on
// every call. Under Fyne (which runs an STA) the apps watcher polls this every
// 1.5s. pkg/shellicon already had this right with a needUninit flag; returning
// the undo function carries the same rule without asking six call sites to
// remember it.
func comInit() (uninit func(), err error) {
	const (
		sFalse          = 0x00000001
		rpcEChangedMode = 0x80010106
	)
	noop := func() {}
	hr, _, _ := coInitializeEx.Call(0, coinitApartmentThreaded)
	switch uint32(hr) {
	case 0, sFalse:
		return comUninit, nil
	case rpcEChangedMode:
		// Proceed -- the thread has a usable apartment -- but own nothing.
		return noop, nil
	}
	return noop, hresult("CoInitializeEx", hr)
}

func comUninit() { coUninitialize.Call() }

// --- IMMDeviceEnumerator ----------------------------------------------------
// IUnknown(3) + EnumAudioEndpoints, GetDefaultAudioEndpoint, GetDevice,
// RegisterEndpointNotificationCallback, UnregisterEndpointNotificationCallback

const (
	slotEnumAudioEndpoints      = 3
	slotGetDefaultAudioEndpoint = 4
)

func newDeviceEnumerator() (uintptr, error) {
	var out uintptr
	hr, _, _ := coCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&out)),
	)
	if err := hresult("CoCreateInstance(MMDeviceEnumerator)", hr); err != nil {
		return 0, err
	}
	return out, nil
}

func enumAudioEndpoints(enum uintptr, flow, stateMask int) (uintptr, error) {
	var coll uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotEnumAudioEndpoints),
		enum, uintptr(flow), uintptr(stateMask), uintptr(unsafe.Pointer(&coll)))
	if err := hresult("EnumAudioEndpoints", hr); err != nil {
		return 0, err
	}
	return coll, nil
}

func defaultEndpoint(enum uintptr, flow, role int) (uintptr, error) {
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(enum, slotGetDefaultAudioEndpoint),
		enum, uintptr(flow), uintptr(role), uintptr(unsafe.Pointer(&dev)))
	if err := hresult("GetDefaultAudioEndpoint", hr); err != nil {
		return 0, err
	}
	return dev, nil
}

// --- IMMDeviceCollection ----------------------------------------------------
// IUnknown(3) + GetCount, Item

const (
	slotCollGetCount = 3
	slotCollItem     = 4
)

func collectionCount(coll uintptr) (uint32, error) {
	var n uint32
	hr, _, _ := syscall.SyscallN(vtbl(coll, slotCollGetCount),
		coll, uintptr(unsafe.Pointer(&n)))
	if err := hresult("IMMDeviceCollection::GetCount", hr); err != nil {
		return 0, err
	}
	return n, nil
}

func collectionItem(coll uintptr, i uint32) (uintptr, error) {
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtbl(coll, slotCollItem),
		coll, uintptr(i), uintptr(unsafe.Pointer(&dev)))
	if err := hresult("IMMDeviceCollection::Item", hr); err != nil {
		return 0, err
	}
	return dev, nil
}

// --- IMMDevice --------------------------------------------------------------
// IUnknown(3) + Activate, OpenPropertyStore, GetId, GetState

const (
	slotDevActivate          = 3
	slotDevOpenPropertyStore = 4
	slotDevGetId             = 5
)

func deviceActivate(dev uintptr, iid *GUID) (uintptr, error) {
	var out uintptr
	hr, _, _ := syscall.SyscallN(vtbl(dev, slotDevActivate),
		dev, uintptr(unsafe.Pointer(iid)), clsctxAll, 0, uintptr(unsafe.Pointer(&out)))
	if err := hresult("IMMDevice::Activate", hr); err != nil {
		return 0, err
	}
	return out, nil
}

func deviceID(dev uintptr) (string, error) {
	var p uintptr
	hr, _, _ := syscall.SyscallN(vtbl(dev, slotDevGetId),
		dev, uintptr(unsafe.Pointer(&p)))
	if err := hresult("IMMDevice::GetId", hr); err != nil {
		return "", err
	}
	defer coTaskMemFree.Call(p)
	return utf16PtrToString(p), nil
}

// --- IPropertyStore ---------------------------------------------------------
// IUnknown(3) + GetCount, GetAt, GetValue, SetValue, Commit

const slotPropGetValue = 5

// PROPERTYKEY is a GUID plus an ordinal.
type propertyKey struct {
	fmtid GUID
	pid   uint32
}

// PKEY_Device_FriendlyName - the name Windows shows in the volume mixer.
var pkeyDeviceFriendlyName = propertyKey{
	fmtid: GUID{0xa45c254e, 0xdf1c, 0x4efd,
		[8]byte{0x80, 0x20, 0x67, 0xd1, 0x46, 0xa8, 0x50, 0xe0}},
	pid: 14,
}

// propVariant is only decoded for VT_LPWSTR (31), which is what a friendly name
// comes back as. The struct is padded to the real 24-byte PROPVARIANT so
// PropVariantClear sees what it expects.
type propVariant struct {
	vt        uint16
	reserved1 uint16
	reserved2 uint16
	reserved3 uint16
	val       uintptr
	_         uintptr
}

const vtLPWSTR = 31

func deviceFriendlyName(dev uintptr) (string, error) {
	var store uintptr
	const stgmRead = 0
	hr, _, _ := syscall.SyscallN(vtbl(dev, slotDevOpenPropertyStore),
		dev, stgmRead, uintptr(unsafe.Pointer(&store)))
	if err := hresult("IMMDevice::OpenPropertyStore", hr); err != nil {
		return "", err
	}
	defer release(store)

	var pv propVariant
	hr, _, _ = syscall.SyscallN(vtbl(store, slotPropGetValue),
		store, uintptr(unsafe.Pointer(&pkeyDeviceFriendlyName)), uintptr(unsafe.Pointer(&pv)))
	if err := hresult("IPropertyStore::GetValue", hr); err != nil {
		return "", err
	}
	defer propVariantClearProc.Call(uintptr(unsafe.Pointer(&pv)))

	if pv.vt != vtLPWSTR || pv.val == 0 {
		return "", nil
	}
	return utf16PtrToString(pv.val), nil
}

// --- IAudioSessionManager2 --------------------------------------------------
// IUnknown(3) + GetAudioSessionControl, GetSimpleAudioVolume,
// GetSessionEnumerator, RegisterSessionNotification, ...

const slotGetSessionEnumerator = 5

func sessionEnumerator(mgr uintptr) (uintptr, error) {
	var out uintptr
	hr, _, _ := syscall.SyscallN(vtbl(mgr, slotGetSessionEnumerator),
		mgr, uintptr(unsafe.Pointer(&out)))
	if err := hresult("GetSessionEnumerator", hr); err != nil {
		return 0, err
	}
	return out, nil
}

// --- IAudioSessionEnumerator ------------------------------------------------
// IUnknown(3) + GetCount, GetSession

const (
	slotSessGetCount   = 3
	slotSessGetSession = 4
)

func sessionCount(senum uintptr) (int32, error) {
	var n int32
	hr, _, _ := syscall.SyscallN(vtbl(senum, slotSessGetCount),
		senum, uintptr(unsafe.Pointer(&n)))
	if err := hresult("IAudioSessionEnumerator::GetCount", hr); err != nil {
		return 0, err
	}
	return n, nil
}

func sessionAt(senum uintptr, i int32) (uintptr, error) {
	var ctl uintptr
	hr, _, _ := syscall.SyscallN(vtbl(senum, slotSessGetSession),
		senum, uintptr(i), uintptr(unsafe.Pointer(&ctl)))
	if err := hresult("IAudioSessionEnumerator::GetSession", hr); err != nil {
		return 0, err
	}
	return ctl, nil
}

// --- IAudioSessionControl / Control2 ----------------------------------------
// IAudioSessionControl:  IUnknown(3) + GetState, GetDisplayName, SetDisplayName,
//                        GetIconPath, SetIconPath, GetGroupingParam,
//                        SetGroupingParam, RegisterAudioSessionNotification,
//                        UnregisterAudioSessionNotification            = 3..11
// IAudioSessionControl2: ...continues with GetSessionIdentifier,
//                        GetSessionInstanceIdentifier, GetProcessId,
//                        IsSystemSoundsSession, SetDuckingPreference  = 12..16

const (
	slotCtlGetState               = 3
	slotCtl2GetProcessId          = 14
	slotCtl2IsSystemSoundsSession = 15
)

func sessionState(ctl uintptr) (int32, error) {
	var st int32
	hr, _, _ := syscall.SyscallN(vtbl(ctl, slotCtlGetState),
		ctl, uintptr(unsafe.Pointer(&st)))
	if err := hresult("IAudioSessionControl::GetState", hr); err != nil {
		return 0, err
	}
	return st, nil
}

func sessionProcessID(ctl2 uintptr) (uint32, error) {
	var pid uint32
	hr, _, _ := syscall.SyscallN(vtbl(ctl2, slotCtl2GetProcessId),
		ctl2, uintptr(unsafe.Pointer(&pid)))
	if err := hresult("GetProcessId", hr); err != nil {
		return 0, err
	}
	return pid, nil
}

// isSystemSounds reports the Windows notification session, which has no process
// of its own. S_OK means yes, S_FALSE means no - both are success codes, so the
// return value is what matters rather than the error.
func isSystemSounds(ctl2 uintptr) bool {
	hr, _, _ := syscall.SyscallN(vtbl(ctl2, slotCtl2IsSystemSoundsSession), ctl2)
	return hr == 0
}

// --- ISimpleAudioVolume -----------------------------------------------------
// IUnknown(3) + SetMasterVolume, GetMasterVolume, SetMute, GetMute

const (
	slotSetMasterVolume = 3
	slotGetMasterVolume = 4
	slotSetMute         = 5
	slotGetMute         = 6
)

func getMasterVolume(vol uintptr) (float32, error) {
	var v float32
	hr, _, _ := syscall.SyscallN(vtbl(vol, slotGetMasterVolume),
		vol, uintptr(unsafe.Pointer(&v)))
	if err := hresult("GetMasterVolume", hr); err != nil {
		return 0, err
	}
	return v, nil
}

func setMasterVolume(vol uintptr, v float32) error {
	hr, _, _ := syscall.SyscallN(vtbl(vol, slotSetMasterVolume),
		vol, uintptr(*(*uint32)(unsafe.Pointer(&v))), 0)
	return hresult("SetMasterVolume", hr)
}

// getMute reads the session's mute flag.
//
// The BOOL is a four-byte int32, NOT a Go bool. go-wca passes a *bool here and
// COM writes four bytes into a one-byte variable, silently corrupting three
// adjacent bytes of stack; that bug (its PR #23, still open) is the main reason
// this package does its own COM.
func getMute(vol uintptr) (bool, error) {
	var muted int32
	hr, _, _ := syscall.SyscallN(vtbl(vol, slotGetMute),
		vol, uintptr(unsafe.Pointer(&muted)))
	if err := hresult("GetMute", hr); err != nil {
		return false, err
	}
	return muted != 0, nil
}

func setMute(vol uintptr, mute bool) error {
	var b int32
	if mute {
		b = 1
	}
	hr, _, _ := syscall.SyscallN(vtbl(vol, slotSetMute),
		vol, uintptr(b), 0)
	return hresult("SetMute", hr)
}

// --- IAudioMeterInformation -------------------------------------------------
// IUnknown(3) + GetPeakValue, GetMeteringChannelCount, GetChannelsPeakValues,
// QueryHardwareSupport
//
// That order is from mmdeviceapi.h. go-wca declares GetChannelsPeakValues
// second and GetMeteringChannelCount third (its issue #18 / PR #19), so those
// two dispatch to each other - the second reason this package is hand-written.

const slotGetPeakValue = 3

func getPeakValue(meter uintptr) (float32, error) {
	var peak float32
	hr, _, _ := syscall.SyscallN(vtbl(meter, slotGetPeakValue),
		meter, uintptr(unsafe.Pointer(&peak)))
	if err := hresult("GetPeakValue", hr); err != nil {
		return 0, err
	}
	return peak, nil
}

// utf16PtrToString reads a NUL-terminated UTF-16 string from COM memory.
func utf16PtrToString(p uintptr) string {
	if p == 0 {
		return ""
	}
	var out []uint16
	for i := 0; ; i++ {
		c := *(*uint16)(unsafe.Pointer(p + uintptr(i)*2))
		if c == 0 {
			break
		}
		out = append(out, c)
		if i > 8192 {
			break // a friendly name is never this long; do not walk off the end
		}
	}
	return syscall.UTF16ToString(out)
}
