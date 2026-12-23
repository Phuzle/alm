//go:build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

var procLockFileEx = k32.NewProc("LockFileEx")

func lockHandle(f *os.File) error {
	const exclusive = 2
	var ov syscall.Overlapped
	if r, _, e := procLockFileEx.Call(f.Fd(), exclusive, 0, 1, 0, uintptr(unsafe.Pointer(&ov))); r == 0 {
		return e
	}
	return nil
}
