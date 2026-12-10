// Package routing moves a running application to a specific audio output.
//
// This is the undocumented half of p1ped. Windows has no public API for
// "send this app to that device" - the Settings app does it through
// IAudioPolicyConfigFactory, a WinRT interface that ships no headers, no
// documentation, and no type library. Every implementation reaches it by
// hand-indexing the vtable, and the index differs by Windows build.
//
// This is a port of spike/policyconfig, which was written only after the layout
// was confirmed against four independent implementations:
//
//	stream\set-app-buckets.py    Python  SLOT_SET_PERSISTED = 25
//	EarTrumpet ...For21H2.cs     C#      19 __incomplete__ before the method
//	nodio crates/.../custom.rs   Rust    IInspectableVtbl + 19 incomplete fns
//	spike/policyconfig/main.go   Go      returned real data at 25/26
//
// 6 IInspectable slots + 19 padding = 25 (Set), 26 (Get).
//
// # The thing this package exists to work around
//
// Despite its name, SetPersistedDefaultAudioEndpoint does NOT persist. Measured
// 2026-08-08: it moves a running process immediately, but the stored preference
// is not honoured when that executable launches again - a relaunch lands back
// on the Windows default. That measurement is why internal/buckets has a
// watcher: the routing has to be reapplied every time an app starts making
// sound. See DESIGN.md §5.
package routing

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	combase                   = syscall.NewLazyDLL("combase.dll")
	roInitialize              = combase.NewProc("RoInitialize")
	roUninitialize            = combase.NewProc("RoUninitialize")
	roGetActivationFactory    = combase.NewProc("RoGetActivationFactory")
	windowsCreateString       = combase.NewProc("WindowsCreateString")
	windowsGetStringRawBuffer = combase.NewProc("WindowsGetStringRawBuffer")
	windowsDeleteString       = combase.NewProc("WindowsDeleteString")
)

// GUID as Windows lays it out; the first three fields are little-endian.
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// The two known factory IIDs. Windows 11 21H2 and later use the first.
//
// The downlevel path is implemented from published sources but has never been
// run: no pre-21H2 machine was available. Do not claim Windows 10 support on
// the strength of this code alone.
var (
	iidVariant21H2 = GUID{0xab3d4648, 0xe242, 0x459f,
		[8]byte{0xb0, 0x2f, 0x54, 0x1c, 0x70, 0x30, 0x63, 0x24}}
	iidDownlevel = GUID{0x2a59116d, 0x6c4f, 0x45e0,
		[8]byte{0xa7, 0x4f, 0x70, 0x7e, 0x3f, 0xef, 0x92, 0x58}}
)

const (
	activationID = "Windows.Media.Internal.AudioPolicyConfig"

	// 6 IInspectable slots + 19 padding methods. See the package comment; this
	// number is the single most dangerous constant in p1ped, because a wrong
	// value calls an arbitrary function pointer rather than failing cleanly.
	slotSetPersisted = 25
	slotGetPersisted = 26

	roInitMultithreaded = 1

	eRender = 0 // EDataFlow

	// The three roles. Windows keeps a separate preference for each, and
	// AUDIO.md is explicit that setting fewer than all three splits an app
	// across devices.
	roleConsole        = 0
	roleMultimedia     = 1
	roleCommunications = 2
)

// eInvalidArg is what the Get path returns for a process with no stored
// override, which is most processes.
//
// This is NOT an error, and treating it as one cost 15 minutes during the spike
// and would produce constant false alarms in the watcher: the first thing you
// see when testing is three of these in a row, looking exactly like a broken
// slot index.
const eInvalidArg = 0x80070057

// ErrNoOverride means the process has no stored routing - it follows the
// Windows default.
var ErrNoOverride = errors.New("no routing override set for this process")

// Client holds the activated factory.
//
// COM apartments are per-thread, so a Client is pinned to the thread that
// created it and every call runs on that thread. Rather than demand the caller
// manage that, the client owns a goroutine locked to its own OS thread and
// funnels calls to it.
type Client struct {
	variant string

	mu      sync.Mutex
	calls   chan func()
	stop    chan struct{}
	done    chan struct{} // closed by serve after the factory and apartment are released
	started bool
	initErr error
	factory uintptr
}

// New activates the audio policy factory.
func New() (*Client, error) {
	c := &Client{
		calls: make(chan func()),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	ready := make(chan struct{})
	go c.serve(ready)
	<-ready
	if c.initErr != nil {
		return nil, c.initErr
	}
	c.started = true
	return c, nil
}

// serve owns the COM apartment. Every factory call happens on this goroutine.
func (c *Client) serve(ready chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Signalled LAST, after the deferred releases below have run, so Close can
	// wait for the apartment to be genuinely gone. Deferred first = runs last.
	defer close(c.done)

	var uninit func()
	c.factory, c.variant, uninit, c.initErr = activate()
	close(ready)
	if c.initErr != nil {
		return
	}

	// Released HERE, on the goroutine that owns the apartment -- a COM object
	// must be released from the thread it was created on, and this is the only
	// thread that ever touches the factory.
	//
	// RoGetActivationFactory returns an AddRef'd pointer and RoInitialize takes
	// an apartment; until 2026-09-08 neither was ever given back. Close() only
	// closed the stop channel, so every Client leaked a factory reference and
	// an apartment for the life of the process. One Client is built today
	// (apps.go), which bounded the damage -- but the daemon's reconnect loop is
	// adjacent to the pattern that would make it recur per reconnect.
	defer uninit()
	defer func() {
		if c.factory != 0 {
			release(c.factory)
			c.factory = 0
		}
	}()

	for {
		select {
		case <-c.stop:
			return
		case fn := <-c.calls:
			fn()
		}
	}
}

// do runs fn on the apartment thread.
func (c *Client) do(fn func()) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		return errors.New("routing client is closed")
	}
	done := make(chan struct{})
	select {
	case c.calls <- func() { fn(); close(done) }:
		<-done
		return nil
	case <-c.stop:
		return errors.New("routing client is closed")
	}
}

// Close shuts down the apartment thread and WAITS for it to finish.
//
// The wait is load-bearing. serve releases the factory and calls
// RoUninitialize on its own locked thread; without the wait, Close returns
// while that teardown is still pending, runtime.UnlockOSThread hands the OS
// thread back to the scheduler, and the RoUninitialize can land on a thread a
// LATER client is already using -- taking that client's apartment down under
// it. Measured 2026-09-08: two sequential New/Close cycles in one process, and
// the second New failed with "both AudioPolicyConfig IIDs were rejected"
// because its apartment had been uninitialised by the previous client's
// trailing teardown. Idempotent: started guards the second call.
func (c *Client) Close() {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return
	}
	c.started = false
	close(c.stop)
	c.mu.Unlock()

	// Outside the lock: serve may still be finishing a call that wants it.
	<-c.done
}

// Variant reports which factory IID was accepted, for diagnostics.
func (c *Client) Variant() string { return c.variant }

// activate returns the factory, the IID label it accepted, an undo for the
// apartment, and an error.
//
// The undo follows the same rule as coreaudio.comInit: RPC_E_CHANGED_MODE means
// the thread was ALREADY in an apartment of the other kind, so this call
// initialised nothing and must uninitialise nothing. S_OK and S_FALSE both
// increment and both owe a RoUninitialize.
func activate() (uintptr, string, func(), error) {
	noop := func() {}
	// Three return codes mean "carry on":
	//
	//	S_OK              initialised by this call
	//	S_FALSE           already initialised on this thread
	//	RPC_E_CHANGED_MODE  already in an apartment of the OTHER kind
	//
	// The last one is not an error to us and treating it as one broke routing
	// inside the GUI while leaving it working in every standalone test: Fyne
	// puts its threads in a single-threaded apartment, so asking for a
	// multi-threaded one here returns 0x80010106. The app quietly reported
	// "routing unavailable" for the entire feature it exists to provide.
	//
	// Proceeding is safe because this client owns a goroutine pinned with
	// LockOSThread and makes every factory call on it; which apartment kind
	// that thread joined does not change the vtable arithmetic.
	const (
		sFalse          = 0x00000001
		rpcEChangedMode = 0x80010106
	)
	uninit := noop
	hr, _, _ := roInitialize.Call(roInitMultithreaded)
	switch uint32(hr) {
	case 0, sFalse:
		uninit = func() { roUninitialize.Call() }
	case rpcEChangedMode:
		// Carry on, but own nothing: this call incremented no refcount.
	default:
		return 0, "", noop, fmt.Errorf("RoInitialize failed: 0x%08x", uint32(hr))
	}

	name, err := hstring(activationID)
	if err != nil {
		uninit()
		return 0, "", noop, err
	}
	defer windowsDeleteString.Call(name)

	for _, c := range []struct {
		iid   GUID
		label string
	}{{iidVariant21H2, "21H2+"}, {iidDownlevel, "downlevel"}} {
		var factory uintptr
		iid := c.iid
		hr, _, _ := roGetActivationFactory.Call(
			name,
			uintptr(unsafe.Pointer(&iid)),
			uintptr(unsafe.Pointer(&factory)),
		)
		if hr == 0 && factory != 0 {
			return factory, c.label, uninit, nil
		}
	}
	uninit()
	return 0, "", noop, errors.New("both AudioPolicyConfig IIDs were rejected")
}

// VerifySlots checks that the vtable indices still point at the functions this
// package thinks they do.
//
// WHY THIS EXISTS. slotGetPersisted/slotSetPersisted are hand-counted offsets
// into an UNDOCUMENTED interface (Windows.Media.Internal.AudioPolicyConfig).
// The package comment already calls them the most dangerous constants here,
// because a wrong index calls an arbitrary function pointer. What makes it
// worse is that being wrong is SILENT: get() maps E_INVALIDARG to
// ErrNoOverride, because that is the honest answer for a process with no
// stored preference -- so a slot pointing at the wrong method returns "no
// override set" forever and routing simply never does anything, with no error
// anywhere. A Windows update that reorders that vtable would present as the
// feature quietly not working.
//
// The probe: ask for THIS process's routing. Whatever the answer, the call
// must land somewhere that behaves like GetPersistedDefaultAudioEndpoint --
// either a real HSTRING or E_INVALIDARG.
//
// WHAT IT DOES AND DOES NOT CATCH, measured 2026-09-08 on this machine by
// shifting the constant and running it (21H2+ factory):
//
//	slot 20 -> detected      slot 30 -> detected      slot 40 -> detected
//	slot 27 -> NOT detected
//
// So it catches a vtable that has MOVED, which is the realistic failure after a
// Windows update, and it does not catch an off-by-one into a neighbouring
// method whose signature is compatible enough to return an acceptable HRESULT
// (27 is almost certainly a sibling Get/Set overload). Do not read a pass here
// as proof the constant is right; read a FAILURE as proof it is wrong. That is
// still the whole gain: the previous behaviour was that every wrong value,
// near or far, produced ErrNoOverride forever and looked exactly like a
// correctly-working system with nothing to route.
//
// Making it stricter would take a round-trip -- Set our own PID to a known
// endpoint, Get it back, compare, restore -- which mutates real audio routing
// at startup for a diagnostic. Not worth it; the cheap check catches the case
// that actually happens.
func (c *Client) VerifySlots() error {
	if _, err := c.Get(uint32(os.Getpid())); err != nil && !errors.Is(err, ErrNoOverride) {
		return fmt.Errorf("AudioPolicyConfig slot check failed (slotGetPersisted=%d, "+
			"factory variant %q): %w -- the vtable index no longer addresses "+
			"GetPersistedDefaultAudioEndpoint, so routing would silently do nothing",
			slotGetPersisted, c.variant, err)
	}
	return nil
}

// Get returns the endpoint a process is routed to, for the console role.
//
// Returns ErrNoOverride when the process has no stored preference, which is the
// normal case and not a failure.
func (c *Client) Get(pid uint32) (string, error) {
	var out string
	var err error
	if derr := c.do(func() { out, err = c.get(pid, roleConsole) }); derr != nil {
		return "", derr
	}
	return out, err
}

func (c *Client) get(pid uint32, role int) (string, error) {
	var h uintptr
	fn := vtableSlot(c.factory, slotGetPersisted)
	hr, _, _ := syscall.SyscallN(fn,
		c.factory,
		uintptr(pid),
		uintptr(eRender),
		uintptr(role),
		uintptr(unsafe.Pointer(&h)),
	)
	if uint32(hr) == eInvalidArg {
		return "", ErrNoOverride
	}
	if hr != 0 {
		return "", fmt.Errorf("GetPersistedDefaultAudioEndpoint: 0x%08x", uint32(hr))
	}
	defer windowsDeleteString.Call(h)
	// S_OK with an empty string is the other way "no override" comes back:
	// measured 2026-10-19 on this machine's 21H2+ factory, every unrouted
	// process answered that way and none with E_INVALIDARG. One meaning, one
	// value for the caller.
	v := hstringValue(h)
	if v == "" {
		return "", ErrNoOverride
	}
	return v, nil
}

// Clear removes a process's override for all three roles, so it follows the
// Windows default again.
//
// A NULL HSTRING is the reset. That is how EarTrumpet implements its
// "Default" choice (AudioPolicyConfigService.cs, SetDefaultEndPoint: hstring
// stays IntPtr.Zero when the device id is empty, and that is what it passes).
func (c *Client) Clear(pid uint32) error {
	var err error
	if derr := c.do(func() {
		fn := vtableSlot(c.factory, slotSetPersisted)
		for _, role := range []int{roleConsole, roleMultimedia, roleCommunications} {
			hr, _, _ := syscall.SyscallN(fn, c.factory, uintptr(pid), uintptr(eRender), uintptr(role), 0)
			if hr != 0 && err == nil {
				err = fmt.Errorf("SetPersistedDefaultAudioEndpoint(role %d, reset): 0x%08x", role, uint32(hr))
			}
		}
	}); derr != nil {
		return derr
	}
	return err
}

// Set routes a running process to an endpoint, for all three roles.
//
// deviceID is an MMDevice endpoint id as IMMDevice::GetId returns it, e.g.
// "{0.0.0.00000000}.{b5c78efa-...}". It is wrapped in the SWD container path
// the API expects.
//
// All three roles are set together. AUDIO.md records what happens otherwise:
// an app splits across devices, with its media on one and its voice on another.
func (c *Client) Set(pid uint32, deviceID string) error {
	var err error
	if derr := c.do(func() { err = c.set(pid, deviceID) }); derr != nil {
		return derr
	}
	return err
}

func (c *Client) set(pid uint32, deviceID string) error {
	swd := endpointPath(deviceID)
	fn := vtableSlot(c.factory, slotSetPersisted)

	for _, role := range []int{roleConsole, roleMultimedia, roleCommunications} {
		h, err := hstring(swd)
		if err != nil {
			return err
		}
		hr, _, _ := syscall.SyscallN(fn,
			c.factory,
			uintptr(pid),
			uintptr(eRender),
			uintptr(role),
			h,
		)
		windowsDeleteString.Call(h)
		if hr != 0 {
			return fmt.Errorf("SetPersistedDefaultAudioEndpoint(role %d): 0x%08x", role, uint32(hr))
		}
	}
	return nil
}

// endpointPath wraps an MMDevice id in the software-device container path the
// policy API expects. The trailing GUID is the audio endpoint interface class
// and is a constant, not a per-machine value.
func endpointPath(deviceID string) string {
	const endpointClass = "{E6327CAD-DCEC-4949-AE8A-991E976A79D2}"
	return `\\?\SWD#MMDEVAPI#` + deviceID + `#` + endpointClass
}

// DeviceIDFromPath extracts the MMDevice id from an endpoint path, so a value
// read back from Get can be compared with one from coreaudio.
func DeviceIDFromPath(path string) string {
	const prefix = `\\?\SWD#MMDEVAPI#`
	if len(path) <= len(prefix) || path[:len(prefix)] != prefix {
		return path
	}
	rest := path[len(prefix):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '#' {
			return rest[:i]
		}
	}
	return rest
}

// slotRelease is IUnknown::Release -- QueryInterface(0), AddRef(1), Release(2)
// in every COM vtable, so unlike the AudioPolicyConfig slots below this index
// is fixed by the ABI and cannot drift with a Windows version.
const slotRelease = 2

// release drops one reference. Must be called on the apartment's own thread.
func release(obj uintptr) {
	if obj == 0 {
		return
	}
	syscall.SyscallN(vtableSlot(obj, slotRelease), obj)
}

// vtableSlot returns the function pointer at a vtable index.
func vtableSlot(obj uintptr, index int) uintptr {
	table := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(table + uintptr(index)*unsafe.Sizeof(uintptr(0))))
}

func hstring(s string) (uintptr, error) {
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	// UTF16FromString appends a NUL; the length must exclude it.
	var h uintptr
	hr, _, _ := windowsCreateString.Call(
		uintptr(unsafe.Pointer(&u16[0])),
		uintptr(len(u16)-1),
		uintptr(unsafe.Pointer(&h)),
	)
	if hr != 0 {
		return 0, fmt.Errorf("WindowsCreateString failed: 0x%08x", uint32(hr))
	}
	return h, nil
}

func hstringValue(h uintptr) string {
	if h == 0 {
		return ""
	}
	var n uint32
	p, _, _ := windowsGetStringRawBuffer.Call(h, uintptr(unsafe.Pointer(&n)))
	if p == 0 || n == 0 {
		return ""
	}
	return syscall.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(p)), n))
}
