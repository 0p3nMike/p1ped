package coreaudio

import (
	"runtime"
	"strings"
)

// Device is one active render endpoint.
type Device struct {
	ID   string
	Name string // the identifying half, per deviceLabel
	Full string // the whole friendly name, as Windows reports it
}

// Devices lists every active render endpoint.
func Devices() ([]Device, error) { return devices(eRender) }

// CaptureDevices lists every active capture endpoint - microphones, and
// Voicemeeter's "Out Bx" taps.
func CaptureDevices() ([]Device, error) { return devices(eCapture) }

func devices(flow int) ([]Device, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return nil, err
	}
	defer uninit()

	enum, err := newDeviceEnumerator()
	if err != nil {
		return nil, err
	}
	defer release(enum)

	coll, err := enumAudioEndpoints(enum, flow, deviceStateActive)
	if err != nil {
		return nil, err
	}
	defer release(coll)

	n, err := collectionCount(coll)
	if err != nil {
		return nil, err
	}

	out := make([]Device, 0, n)
	for i := uint32(0); i < n; i++ {
		dev, err := collectionItem(coll, i)
		if err != nil {
			continue
		}
		id, err := deviceID(dev)
		if err != nil {
			release(dev)
			continue
		}
		full, err := deviceFriendlyName(dev)
		if err != nil || full == "" {
			full = id
		}
		out = append(out, Device{ID: id, Name: deviceLabel(full), Full: full})
		release(dev)
	}
	return out, nil
}

// DefaultCapture returns the device Windows currently hands to voice apps as
// "Default" - the communications-role capture endpoint - plus the console-role
// one, which everything else gets.
//
// Read-only, and the reason it exists is the live beta failure: Voicemeeter's
// installer leaves this on "Voicemeeter Out B1", every bucket feeds B1, and a
// voice app on the default therefore captures the entire broadcast as the
// user's microphone. The wizard reads this to say so BEFORE it happens.
func DefaultCapture() (comms Device, console Device, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return Device{}, Device{}, err
	}
	defer uninit()

	enum, err := newDeviceEnumerator()
	if err != nil {
		return Device{}, Device{}, err
	}
	defer release(enum)

	read := func(role int) (Device, error) {
		dev, err := defaultEndpoint(enum, eCapture, role)
		if err != nil {
			return Device{}, err
		}
		defer release(dev)
		id, err := deviceID(dev)
		if err != nil {
			return Device{}, err
		}
		full, err := deviceFriendlyName(dev)
		if err != nil || full == "" {
			full = id
		}
		return Device{ID: id, Name: deviceLabel(full), Full: full}, nil
	}

	if comms, err = read(eRoleCommunications); err != nil {
		return Device{}, Device{}, err
	}
	if console, err = read(eRoleConsole); err != nil {
		// The communications answer alone is still useful.
		return comms, Device{}, nil
	}
	return comms, console, nil
}

// FindByPrefix returns the device whose friendly name starts with prefix.
//
// DESIGN.md §4 relies on this: Voicemeeter's endpoint names ("Voicemeeter
// Input", "Voicemeeter AUX Input", "Voicemeeter VAIO3 Input") are stable across
// installs, so a bucket stores the name rather than the machine-specific id.
//
// Matching is on the full name, not the shortened label, because the label
// heuristic deliberately drops the half that identifies a Voicemeeter bucket:
// every one of them shares the "(VB-Audio Voicemeeter VAIO)" parenthetical, so
// the prefix is the only part that tells them apart.
func FindByPrefix(devices []Device, prefix string) (Device, bool) {
	if prefix == "" {
		return Device{}, false
	}
	lower := strings.ToLower(prefix)
	for _, d := range devices {
		if strings.HasPrefix(strings.ToLower(d.Full), lower) {
			return d, true
		}
	}
	return Device{}, false
}
