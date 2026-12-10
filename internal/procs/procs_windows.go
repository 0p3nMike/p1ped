// Package procs answers the questions the installer and the report tool ask
// about running programs: is this exe up, where is it running from, and can
// it be stopped.
//
// Toolhelp rather than WMI or tasklist: no subprocess, no console flash from
// a -H=windowsgui binary, and the answer is the process list itself rather
// than a parse of localised output.
package procs

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	th32csSnapProcess = 0x00000002
	maxPath           = 260

	processQueryLimitedInformation = 0x1000
)

type processEntry32 struct {
	Size              uint32
	Usage             uint32
	ProcessID         uint32
	DefaultHeapID     uintptr
	ModuleID          uint32
	Threads           uint32
	ParentProcessID   uint32
	PriorityClassBase int32
	Flags             uint32
	ExeFile           [maxPath]uint16
}

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	createSnapshot             = kernel32.NewProc("CreateToolhelp32Snapshot")
	process32First             = kernel32.NewProc("Process32FirstW")
	process32Next              = kernel32.NewProc("Process32NextW")
	closeHandleProc            = kernel32.NewProc("CloseHandle")
	openProcess                = kernel32.NewProc("OpenProcess")
	queryFullProcessImageNameW = kernel32.NewProc("QueryFullProcessImageNameW")
)

// Instance is one running process.
type Instance struct {
	PID  uint32
	Name string // the executable name as the system reports it
	Path string // full image path, "" when it could not be read
}

// List returns every running process.
func List() []Instance {
	snap, _, _ := createSnapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == uintptr(syscall.InvalidHandle) {
		return nil
	}
	defer closeHandleProc.Call(snap)

	var e processEntry32
	e.Size = uint32(unsafe.Sizeof(e))

	var out []Instance
	ok, _, _ := process32First.Call(snap, uintptr(unsafe.Pointer(&e)))
	for ok != 0 {
		out = append(out, Instance{PID: e.ProcessID, Name: syscall.UTF16ToString(e.ExeFile[:])})
		ok, _, _ = process32Next.Call(snap, uintptr(unsafe.Pointer(&e)))
	}
	return out
}

// Instances returns the running copies of an executable name
// (case-insensitive), each with its image path where readable.
func Instances(exe string) []Instance {
	want := strings.ToLower(exe)
	var out []Instance
	for _, p := range List() {
		if strings.ToLower(p.Name) != want {
			continue
		}
		p.Path = imagePath(p.PID)
		out = append(out, p)
	}
	return out
}

// Running reports whether a process with exactly this executable name is up.
func Running(exe string) bool { return len(Instances(exe)) > 0 }

// Matching returns the distinct running executable names containing any of
// the fragments (case-insensitive). The report uses it to spot SteelSeries
// Sonar by its process rather than by its devices, which vanish when it is
// merely switched off.
func Matching(fragments ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range List() {
		low := strings.ToLower(p.Name)
		for _, f := range fragments {
			if strings.Contains(low, strings.ToLower(f)) && !seen[low] {
				seen[low] = true
				out = append(out, p.Name)
			}
		}
	}
	return out
}

// imagePath reads a process's full executable path. Limited-information
// access is enough and is granted for other users' processes too.
func imagePath(pid uint32) string {
	h, _, _ := openProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer closeHandleProc.Call(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r, _, _ := queryFullProcessImageNameW.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

// Kill ends one process by id. taskkill rather than TerminateProcess by
// hand: it is on every Windows install, it handles the access-rights dance,
// and a hidden window keeps a -H=windowsgui caller from flashing a console.
func Kill(pid uint32) error {
	cmd := exec.Command("taskkill", "/F", "/PID", strconv.FormatUint(uint64(pid), 10))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run()
}
