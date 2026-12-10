package coreaudio

import (
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// Session is one app's audio on one device.
type Session struct {
	PID      uint32
	Exe      string  // "discord.exe", lowercased; "" for the system sounds session
	Label    string  // what to show: "Discord", "System sounds"
	Volume   float32 // 0..1
	Muted    bool
	Peak     float32 // live level, 0..1
	Active   bool    // playing right now
	Device   string  // friendly device name
	DeviceID string

	// Idle marks a session that has earned no row of its own: not playing,
	// not muted, not turned down. Callers drawing a mixer skip these; callers
	// deciding whether to MOVE an app must not, because the session that
	// proves Discord is already on the right endpoint is idle most of the
	// time - a voice session between words reads as silence. Dropping idle
	// sessions here (as Snapshot used to) made the watcher re-route apps that
	// were already where they belonged, every poll, forever.
	Idle bool

	// PIDs is every process merged into this row. PID is the first of them;
	// Chrome or Zoom can hold sessions on one device from several processes,
	// and routing asks about each process, not the row.
	PIDs []uint32
}

// Key identifies a session across polls: an app on a device. Deliberately not
// including the session instance, because an app can hold several sessions on
// one device (Chrome does) and the mixer shows it as one row.
func (s Session) Key() string { return s.Exe + "|" + s.DeviceID }

var (
	psapi                     = syscall.NewLazyDLL("kernel32.dll")
	openProcess               = psapi.NewProc("OpenProcess")
	closeHandle               = psapi.NewProc("CloseHandle")
	queryFullProcessImageName = psapi.NewProc("QueryFullProcessImageNameW")
)

// noise is Windows' own audio plumbing, not an app anyone mixes.
var noise = map[string]bool{"audiodg.exe": true}

// nameCache maps a pid to its executable name. Resolving one is several
// syscalls and pids are stable for a process's life, so this saves most of the
// work on a 10Hz poll. Cleared wholesale when it grows, since pids are reused.
var (
	nameMu    sync.Mutex
	nameCache = map[uint32]string{}

	// devNameCache maps a device id to its friendly name. Reading one is a full
	// property-store open; devices rarely change.
	devNameCache = map[string]string{}
)

// exeForPID returns the lowercased executable name for a process.
func exeForPID(pid uint32) string {
	if pid == 0 {
		return ""
	}
	nameMu.Lock()
	if n, ok := nameCache[pid]; ok {
		nameMu.Unlock()
		return n
	}
	nameMu.Unlock()

	const processQueryLimitedInformation = 0x1000
	h, _, _ := openProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer closeHandle.Call(h)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	ret, _, _ := queryFullProcessImageName.Call(h, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ret == 0 {
		return ""
	}
	name := strings.ToLower(filepath.Base(syscall.UTF16ToString(buf[:size])))

	nameMu.Lock()
	if len(nameCache) > 512 {
		nameCache = map[uint32]string{}
	}
	nameCache[pid] = name
	nameMu.Unlock()
	return name
}

// label turns an executable name into something to show a person.
func label(exe string) string {
	if exe == "" {
		return "System sounds"
	}
	name := strings.TrimSuffix(exe, ".exe")
	if name == "" {
		return exe
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// deviceLabel picks the identifying half of a Windows device name.
//
// Device names look like "Speakers (USB Headset)" or "CABLE Input (VB-Audio
// Virtual Cable)". Whichever half is generic, the other is the identity -
// jack-type prefixes collide ("Speakers" multiple times) while virtual drivers
// share one parenthetical.
func deviceLabel(full string) string {
	prefix, rest, found := strings.Cut(full, " (")
	prefix = strings.TrimSpace(prefix)
	inner := ""
	if found {
		inner = strings.TrimSpace(strings.TrimSuffix(rest, ")"))
	}
	generic := map[string]bool{
		"speakers": true, "headset earphone": true, "headphones": true,
		"line": true, "microphone": true, "headset microphone": true,
		"digital audio (s/pdif)": true,
	}
	if generic[strings.ToLower(prefix)] && inner != "" {
		return inner
	}
	if prefix != "" {
		return prefix
	}
	return full
}

// Snapshot walks every active render device and returns the app sessions on it.
//
// Enumerating every device rather than just the default is the point: apps are
// spread across Voicemeeter's virtual inputs, so the default device alone would
// show almost nothing.
//
// The caller's goroutine must be locked to its thread; Snapshot initialises COM
// on it. Errors walking one device are swallowed, since a device or session
// disappearing mid-walk is normal rather than exceptional.
func Snapshot() ([]Session, error) {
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

	coll, err := enumAudioEndpoints(enum, eRender, deviceStateActive)
	if err != nil {
		return nil, err
	}
	defer release(coll)

	n, err := collectionCount(coll)
	if err != nil {
		return nil, err
	}

	merged := map[string]*Session{}
	for i := uint32(0); i < n; i++ {
		dev, err := collectionItem(coll, i)
		if err != nil {
			continue
		}
		walkDevice(dev, merged)
		release(dev)
	}

	out := make([]Session, 0, len(merged))
	for _, s := range merged {
		// Apps hold idle sessions on every endpoint they have ever seen - a
		// game can leave one on each, which fills the list with rows of
		// silence. A row earns its place by playing now, or by having been
		// touched (muted, or turned down) so it must stay adjustable. The
		// idle ones are RETURNED but marked, because the watcher needs them:
		// see Session.Idle.
		if noise[s.Exe] {
			continue
		}
		s.Idle = !s.Active && !s.Muted && s.Volume >= 1.0
		out = append(out, *s)
	}

	sort.Slice(out, func(a, b int) bool {
		if out[a].Active != out[b].Active {
			return out[a].Active // playing first
		}
		return strings.ToLower(out[a].Label) < strings.ToLower(out[b].Label)
	})
	return out, nil
}

func walkDevice(dev uintptr, merged map[string]*Session) {
	id, err := deviceID(dev)
	if err != nil {
		return
	}

	nameMu.Lock()
	name, ok := devNameCache[id]
	nameMu.Unlock()
	if !ok {
		full, err := deviceFriendlyName(dev)
		if err != nil || full == "" {
			full = id
		}
		name = deviceLabel(full)
		nameMu.Lock()
		devNameCache[id] = name
		nameMu.Unlock()
	}

	mgr, err := deviceActivate(dev, &iidIAudioSessionManager2)
	if err != nil {
		return
	}
	defer release(mgr)

	senum, err := sessionEnumerator(mgr)
	if err != nil {
		return
	}
	defer release(senum)

	count, err := sessionCount(senum)
	if err != nil {
		return
	}
	for i := int32(0); i < count; i++ {
		ctl, err := sessionAt(senum, i)
		if err != nil {
			continue
		}
		collectSession(ctl, id, name, merged)
		release(ctl)
	}
}

func collectSession(ctl uintptr, devID, devName string, merged map[string]*Session) {
	state, err := sessionState(ctl)
	if err != nil || state == sessionStateExpired {
		return
	}

	ctl2, err := queryInterface(ctl, &iidIAudioSessionControl2)
	if err != nil {
		return
	}
	defer release(ctl2)

	pid, err := sessionProcessID(ctl2)
	if err != nil {
		return
	}
	exe := exeForPID(pid)
	if exe == "" && !isSystemSounds(ctl2) && pid != 0 {
		// A process we cannot name - it may have exited between enumeration
		// and here. Skip rather than show a row nobody can act on.
		return
	}

	vol, err := queryInterface(ctl, &iidISimpleAudioVolume)
	if err != nil {
		return
	}
	defer release(vol)

	meter, err := queryInterface(ctl, &iidIAudioMeterInformation)
	if err != nil {
		return
	}
	defer release(meter)

	volume, _ := getMasterVolume(vol)
	muted, _ := getMute(vol)
	peak, _ := getPeakValue(meter)

	s := &Session{
		PID:      pid,
		Exe:      exe,
		Label:    label(exe),
		Volume:   volume,
		Muted:    muted,
		Peak:     peak,
		Active:   state == sessionStateActive,
		Device:   devName,
		DeviceID: devID,
		PIDs:     []uint32{pid},
	}

	// An app can hold several sessions on one device. The mixer shows one row:
	// loudest peak wins, muted only if every session is, volume is the loudest
	// session's. SetVolume writes them all, so one touch converges them.
	key := s.Key()
	prev, ok := merged[key]
	if !ok {
		merged[key] = s
		return
	}
	if s.Peak > prev.Peak {
		prev.Peak = s.Peak
	}
	prev.Active = prev.Active || s.Active
	prev.Muted = prev.Muted && s.Muted
	if s.Volume > prev.Volume {
		prev.Volume = s.Volume
	}
	if !slices.Contains(prev.PIDs, pid) {
		prev.PIDs = append(prev.PIDs, pid)
	}
}

// DefaultRenderDevice returns the id and friendly name of the Windows default
// playback device.
//
// PIDsForExe returns the process ids of every audio session an executable holds.
//
// Rules are keyed on the executable name because pids die every launch - that
// is the entire problem this app exists to solve - but the routing API takes a
// pid. This is the bridge, and it is resolved live on every call rather than
// cached: a pid from a previous poll may belong to a process that has gone.
//
// One executable can hold several sessions. Chrome runs a process per tab, and
// Discord keeps more than one. All of them get routed, or the app half moves.
func PIDsForExe(exe string) ([]uint32, error) {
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

	coll, err := enumAudioEndpoints(enum, eRender, deviceStateActive)
	if err != nil {
		return nil, err
	}
	defer release(coll)

	n, err := collectionCount(coll)
	if err != nil {
		return nil, err
	}

	want := strings.ToLower(exe)
	seen := map[uint32]bool{}
	var out []uint32

	for i := uint32(0); i < n; i++ {
		dev, err := collectionItem(coll, i)
		if err != nil {
			continue
		}
		collectPIDs(dev, want, seen, &out)
		release(dev)
	}
	return out, nil
}

func collectPIDs(dev uintptr, want string, seen map[uint32]bool, out *[]uint32) {
	mgr, err := deviceActivate(dev, &iidIAudioSessionManager2)
	if err != nil {
		return
	}
	defer release(mgr)

	senum, err := sessionEnumerator(mgr)
	if err != nil {
		return
	}
	defer release(senum)

	count, err := sessionCount(senum)
	if err != nil {
		return
	}
	for i := int32(0); i < count; i++ {
		ctl, err := sessionAt(senum, i)
		if err != nil {
			continue
		}
		func() {
			defer release(ctl)
			if st, err := sessionState(ctl); err != nil || st == sessionStateExpired {
				return
			}
			ctl2, err := queryInterface(ctl, &iidIAudioSessionControl2)
			if err != nil {
				return
			}
			defer release(ctl2)

			pid, err := sessionProcessID(ctl2)
			if err != nil || pid == 0 || seen[pid] {
				return
			}
			if exeForPID(pid) != want {
				return
			}
			seen[pid] = true
			*out = append(*out, pid)
		}()
	}
}

// DefaultRenderDevice returns the id and friendly name of the Windows default
// playback device.
//
// The Game bucket is whatever this is (DESIGN.md §4), so the mixer needs to
// know it to tell an app that landed there by default from one that was routed.
func DefaultRenderDevice() (id, name string, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := comInit()
	if err != nil {
		return "", "", err
	}
	defer uninit()

	enum, err := newDeviceEnumerator()
	if err != nil {
		return "", "", err
	}
	defer release(enum)

	// eConsole is role 0 - the one "default device" means to a person.
	dev, err := defaultEndpoint(enum, eRender, 0)
	if err != nil {
		return "", "", err
	}
	defer release(dev)

	id, err = deviceID(dev)
	if err != nil {
		return "", "", err
	}
	full, err := deviceFriendlyName(dev)
	if err != nil || full == "" {
		full = id
	}
	return id, deviceLabel(full), nil
}

// SetVolume sets volume and/or mute on every session an app holds on a device.
//
// Resolved live on every call rather than caching session handles: a handle
// from a previous snapshot may belong to a session that has gone, and Core
// Audio is not forgiving about that.
func SetVolume(exe, wantDevice string, volume *float32, mute *bool) error {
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

	coll, err := enumAudioEndpoints(enum, eRender, deviceStateActive)
	if err != nil {
		return err
	}
	defer release(coll)

	n, err := collectionCount(coll)
	if err != nil {
		return err
	}
	for i := uint32(0); i < n; i++ {
		dev, err := collectionItem(coll, i)
		if err != nil {
			continue
		}
		if id, err := deviceID(dev); err != nil || id != wantDevice {
			release(dev)
			continue
		}
		applyToDevice(dev, exe, volume, mute)
		release(dev)
	}
	return nil
}

func applyToDevice(dev uintptr, exe string, volume *float32, mute *bool) {
	mgr, err := deviceActivate(dev, &iidIAudioSessionManager2)
	if err != nil {
		return
	}
	defer release(mgr)

	senum, err := sessionEnumerator(mgr)
	if err != nil {
		return
	}
	defer release(senum)

	count, err := sessionCount(senum)
	if err != nil {
		return
	}
	for i := int32(0); i < count; i++ {
		ctl, err := sessionAt(senum, i)
		if err != nil {
			continue
		}
		func() {
			defer release(ctl)
			if st, err := sessionState(ctl); err != nil || st == sessionStateExpired {
				return
			}
			ctl2, err := queryInterface(ctl, &iidIAudioSessionControl2)
			if err != nil {
				return
			}
			defer release(ctl2)

			pid, err := sessionProcessID(ctl2)
			if err != nil || exeForPID(pid) != exe {
				return
			}
			vol, err := queryInterface(ctl, &iidISimpleAudioVolume)
			if err != nil {
				return
			}
			defer release(vol)

			if volume != nil {
				_ = setMasterVolume(vol, *volume)
			}
			if mute != nil {
				_ = setMute(vol, *mute)
			}
		}()
	}
}
