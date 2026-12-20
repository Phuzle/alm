//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// rawTerminal turns off line buffering, echo and signal keys on f, so the
// picker gets each key press (ctrl-c arrives as a byte). It uses stty, which
// every Unix has, to keep alm free of dependencies.
func rawTerminal(f *os.File) (restore func(), err error) {
	stty := func(args ...string) (string, error) {
		c := exec.Command("stty", args...)
		c.Stdin = f
		out, err := c.Output()
		return strings.TrimSpace(string(out)), err
	}
	saved, err := stty("-g")
	if err != nil {
		return nil, err
	}
	if _, err := stty("-icanon", "-echo", "-isig", "min", "1", "time", "0"); err != nil {
		return nil, err
	}
	return func() { stty(saved) }, nil
}

// terminalSize returns the terminal's columns and rows (0, 0 if unknown).
func terminalSize(f *os.File) (cols, rows int) {
	c := exec.Command("stty", "size")
	if tty, err := os.Open("/dev/tty"); err == nil {
		defer tty.Close()
		c.Stdin = tty
	} else {
		c.Stdin = f
	}
	out, err := c.Output()
	if err != nil {
		return envCols(), 0
	}
	fs := strings.Fields(string(out))
	if len(fs) != 2 {
		return envCols(), 0
	}
	rows, _ = strconv.Atoi(fs[0])
	cols, _ = strconv.Atoi(fs[1])
	if cols == 0 {
		cols = envCols()
	}
	return cols, rows
}

func envCols() int {
	n, _ := strconv.Atoi(os.Getenv("COLUMNS"))
	return n
}
