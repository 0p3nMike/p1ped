package coreaudio

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// The COM refcount contract, which had no test until 2026-09-08 -- this is the
// first test file in the package.
//
// CoInitializeEx must be balanced by exactly as many CoUninitialize calls as it
// made successful initialisations, and RPC_E_CHANGED_MODE is NOT one of them.
// It means the thread already belongs to a different apartment model: the call
// FAILED, nothing was incremented, and uninitialising would decrement a count
// this package never took -- tearing down an apartment its real owner is still
// using.
//
// comInit used to return nil for that case while all six of its call sites ran
// `defer comUninit()`, so every call in a mismatched apartment over-decremented.
// Under Fyne (an STA) the apps watcher reaches this code every 1.5s. The fix
// makes comInit return the undo function, so the do-nothing case cannot be got
// wrong by a caller. pkg/shellicon already had the same rule as a needUninit
// flag; these tests keep the two from drifting apart again.

// coENotInitialized is CO_E_NOTINITIALIZED: "CoInitialize has not been called
// on this thread." It is how a torn-down apartment announces itself.
const coENotInitialized = 0x800401F0

// TestComInitDoesNotUninitAnApartmentItDidNotEnter is the regression. Entering
// an MTA first makes comInit's APARTMENTTHREADED request return
// RPC_E_CHANGED_MODE -- the exact case that used to over-decrement.
func TestComInitDoesNotUninitAnApartmentItDidNotEnter(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
		t.Skipf("cannot establish an MTA on this thread: %v", err)
	}
	// Balances the line above, and only that.
	defer windows.CoUninitialize()

	uninit, err := comInit()
	if err != nil {
		t.Fatalf("comInit must proceed inside an existing apartment, not fail: %v", err)
	}
	if uninit == nil {
		t.Fatal("comInit returned a nil undo function")
	}

	// In the CHANGED_MODE case the undo must be inert. If it were comUninit,
	// this loop would drive the refcount to zero and the apartment established
	// above -- which this package does not own -- would be gone.
	for i := 0; i < 8; i++ {
		uninit()
	}

	enum, err := newDeviceEnumerator()
	if err != nil {
		t.Fatalf("the apartment was torn down by the undo function -- comInit "+
			"uninitialised a mode it did not set (the pre-2026-09-08 bug): %v", err)
	}
	release(enum)
}

// On a fresh thread comInit owns the apartment, so its undo must be real.
func TestComInitReturnsWorkingUninitOnAFreshThread(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	uninit, err := comInit()
	if err != nil {
		t.Fatalf("comInit on a fresh thread: %v", err)
	}

	// It works while initialised.
	enum, err := newDeviceEnumerator()
	if err != nil {
		t.Fatalf("COM was initialised but the enumerator failed: %v", err)
	}
	release(enum)

	uninit()

	// And is gone afterwards. A still-working enumerator here would mean the
	// undo did not undo -- the mirror of the bug above.
	if enum2, err := newDeviceEnumerator(); err == nil {
		release(enum2)
		t.Error("CoCreateInstance still succeeds after uninit -- the undo did nothing")
	}
}

// Nested init/undo must leave the thread exactly as it was found: S_FALSE also
// increments, so the inner undo must not strand the outer one.
func TestComInitNestsWithoutStranding(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	outer, err := comInit()
	if err != nil {
		t.Fatalf("outer comInit: %v", err)
	}
	inner, err := comInit()
	if err != nil {
		t.Fatalf("inner comInit: %v", err)
	}
	inner()

	// The outer initialisation must still stand.
	enum, err := newDeviceEnumerator()
	if err != nil {
		t.Fatalf("the inner undo released the outer apartment: %v", err)
	}
	release(enum)
	outer()
}
