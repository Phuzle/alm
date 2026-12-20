//go:build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	k32                        = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode         = k32.NewProc("GetConsoleMode")
	procSetConsoleMode         = k32.NewProc("SetConsoleMode")
	procGetConsoleScreenBuffer = k32.NewProc("GetConsoleScreenBufferInfo")
)

// rawTerminal turns off line input, echo and ctrl-c handling on the console,
// and asks for arrow keys as VT escape sequences.
func rawTerminal(f *os.File) (restore func(), err error) {
	const (
		processedInput   = 0x0001
		lineInput        = 0x0002
		echoInput        = 0x0004
		virtualTermInput = 0x0200
	)
	h := f.Fd()
	var mode uint32
	if r, _, e := procGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode))); r == 0 {
		return nil, e
	}
	raw := mode&^(processedInput|lineInput|echoInput) | virtualTermInput
	if r, _, e := procSetConsoleMode.Call(h, uintptr(raw)); r == 0 {
		return nil, e
	}
	return func() { procSetConsoleMode.Call(h, uintptr(mode)) }, nil
}

// terminalSize returns the console's visible columns and rows.
func terminalSize(f *os.File) (cols, rows int) {
	var info struct {
		size, cursor             [2]int16
		attrs                    uint16
		left, top, right, bottom int16
		maxSize                  [2]int16
	}
	if r, _, _ := procGetConsoleScreenBuffer.Call(f.Fd(), uintptr(unsafe.Pointer(&info))); r == 0 {
		return 0, 0
	}
	return int(info.right-info.left) + 1, int(info.bottom-info.top) + 1
}
