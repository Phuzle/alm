//go:build !windows

package main

import (
	"os"
	"syscall"
)

func lockHandle(f *os.File) error {
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != syscall.EINTR {
			return err
		}
	}
}
