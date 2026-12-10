//go:build windows

package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"unsafe"

	"github.com/0p3nMike/p1ped/internal/config"
)

const instanceMutexName = `Local\p1ped-single-instance`
const errAlreadyExists = 183

var mutexHandle uintptr

func claimSingleInstance() bool {
	name, _ := syscall.UTF16PtrFromString(instanceMutexName)
	k32 := syscall.NewLazyDLL("kernel32.dll")
	h, _, err := k32.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return true
	}
	if err == syscall.Errno(errAlreadyExists) {
		k32.NewProc("CloseHandle").Call(h)
		return false
	}
	mutexHandle = h
	return true
}

func attachLogFile() {
	p, err := config.Path()
	if err != nil {
		return
	}
	dir := filepath.Dir(p)
	_ = os.MkdirAll(dir, 0o755)
	logPath := filepath.Join(dir, "p1ped.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 1<<20 {
		_ = os.Rename(logPath, logPath+".1")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
}

func logPanic() {
	if r := recover(); r != nil {
		stack := debug.Stack()
		log.Printf("PANIC: %v\n%s", r, stack)
		if p, err := config.Path(); err == nil {
			crash := filepath.Join(filepath.Dir(p), "p1ped-crash.txt")
			_ = os.WriteFile(crash, []byte(fmt.Sprintf("%v\n\n%s", r, stack)), 0o644)
		}
	}
}
