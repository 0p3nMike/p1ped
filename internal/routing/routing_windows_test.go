//go:build windows

package routing

import (
	"errors"
	"os"
	"testing"
)

// The first test in this package. It exists because slotGetPersisted and
// slotSetPersisted are hand-counted indices into an UNDOCUMENTED interface, and
// a wrong index used to fail in total silence: get() maps E_INVALIDARG to
// ErrNoOverride, which is also the correct answer for a process with no stored
// preference, so routing would report "nothing set" forever and never move any
// audio. Nothing anywhere said the constant had gone stale.

func TestVerifySlotsPassesOnAWorkingMachine(t *testing.T) {
	c, err := New()
	if err != nil {
		t.Skipf("routing unavailable on this host: %v", err)
	}
	defer c.Close()
	t.Logf("factory variant = %q", c.Variant())
	if err := c.VerifySlots(); err != nil {
		t.Fatalf("VerifySlots failed where routing is expected to work -- either "+
			"the vtable moved or the check is too strict: %v", err)
	}
}

// Get on our own PID must be a clean answer or the documented ErrNoOverride --
// never a raw HRESULT. This is the property VerifySlots is built on, pinned
// separately so a change to Get's error mapping cannot quietly hollow it out.
func TestGetOwnPidIsCleanOrNoOverride(t *testing.T) {
	c, err := New()
	if err != nil {
		t.Skipf("routing unavailable on this host: %v", err)
	}
	defer c.Close()

	id, err := c.Get(uint32(os.Getpid()))
	switch {
	case err == nil:
		if id == "" {
			t.Error("Get returned success and an empty endpoint id")
		}
	case errors.Is(err, ErrNoOverride):
		// The normal answer for a process nobody has routed.
	default:
		t.Errorf("Get returned a raw failure rather than ErrNoOverride: %v", err)
	}
}

// Close must be safe twice: the apps watcher closes the client when
// VerifySlots rejects it, and Close is also deferred on the normal path.
func TestCloseIsIdempotent(t *testing.T) {
	c, err := New()
	if err != nil {
		t.Skipf("routing unavailable on this host: %v", err)
	}
	c.Close()
	c.Close()
}

// The bug that this file found on the day it was written: Close returned
// before serve had released the factory and called RoUninitialize, so the
// teardown landed on an OS thread a LATER client was already using and took
// that client's apartment down with it. The symptom was "both
// AudioPolicyConfig IIDs were rejected" from the SECOND New in a process --
// routing working once and never again, which in the GUI reads as the feature
// being flaky rather than as a lifecycle bug.
//
// It is a RACE, so one green run proves nothing: measured at 4 failures in 8
// runs with the wait removed, and 0 in 8 with it. If this ever has to be
// re-verified, run it in a loop, not once.
func TestNewAfterCloseStillWorks(t *testing.T) {
	first, err := New()
	if err != nil {
		t.Skipf("routing unavailable on this host: %v", err)
	}
	first.Close()

	for i := 0; i < 3; i++ {
		c, err := New()
		if err != nil {
			t.Fatalf("New() #%d after a Close failed: %v -- the previous "+
				"client's teardown is racing past Close and uninitialising "+
				"this client's apartment", i+2, err)
		}
		if err := c.VerifySlots(); err != nil {
			t.Fatalf("client #%d came up unusable: %v", i+2, err)
		}
		c.Close()
	}
}
