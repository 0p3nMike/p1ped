//go:build windows

package mixer

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	avrtDLL                         = syscall.NewLazyDLL("avrt.dll")
	avSetMmThreadCharacteristicsW   = avrtDLL.NewProc("AvSetMmThreadCharacteristicsW")
	avRevertMmThreadCharacteristics = avrtDLL.NewProc("AvRevertMmThreadCharacteristics")

	k32Clock               = syscall.NewLazyDLL("kernel32.dll")
	createWaitableTimerExW = k32Clock.NewProc("CreateWaitableTimerExW")
	setWaitableTimer       = k32Clock.NewProc("SetWaitableTimer")
	waitForSingleObjectClk = k32Clock.NewProc("WaitForSingleObject")
	closeHandleClk         = k32Clock.NewProc("CloseHandle")
)

const (
	createWaitableTimerHighResolution = 0x00000002
	timerAllAccess                    = 0x001F0003
	infiniteWait                      = 0xFFFFFFFF
)

// enterMixerThread pins the calling goroutine to an OS thread, enrols it in
// Windows' MMCSS "Pro Audio" scheduler class, and returns a high-resolution
// waitable-timer sleep so 5 ms mixer blocks wake steadily instead of jittering
// on the default 15.6 ms system tick or being starved by games.
func enterMixerThread() (leave func(), sleep func(time.Duration)) {
	runtime.LockOSThread()
	var mmcss uintptr
	if task, err := syscall.UTF16PtrFromString("Pro Audio"); err == nil {
		var idx uint32
		mmcss, _, _ = avSetMmThreadCharacteristicsW.Call(uintptr(unsafe.Pointer(task)), uintptr(unsafe.Pointer(&idx)))
	}
	var timer uintptr
	if createWaitableTimerExW.Find() == nil {
		timer, _, _ = createWaitableTimerExW.Call(0, 0, createWaitableTimerHighResolution, timerAllAccess)
	}
	sleep = time.Sleep
	if timer != 0 {
		sleep = func(d time.Duration) {
			if d <= 0 {
				return
			}
			due := -(d.Nanoseconds() / 100)
			if due == 0 {
				due = -1
			}
			r, _, _ := setWaitableTimer.Call(timer, uintptr(unsafe.Pointer(&due)), 0, 0, 0, 0)
			if r == 0 {
				time.Sleep(d)
				return
			}
			waitForSingleObjectClk.Call(timer, infiniteWait)
		}
	}
	leave = func() {
		if timer != 0 {
			closeHandleClk.Call(timer)
		}
		if mmcss != 0 {
			avRevertMmThreadCharacteristics.Call(mmcss)
		}
		runtime.UnlockOSThread()
	}
	return leave, sleep
}
