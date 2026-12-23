package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary also plays alm (almCmd) and a plugin (when it is copied to
// alm-demo…), so tests run real processes on every system.
func TestMain(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	switch {
	case strings.HasPrefix(name, "alm-"):
		os.Exit(demoPlugin(os.Args[1:]))
	case os.Getenv("ALM_TEST_CLI") == "1":
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// almCmd runs alm in a process of its own.
func almCmd(args ...string) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "ALM_TEST_CLI=1", "NO_COLOR=1")
	return cmd
}

func demoPlugin([]string) int { return 0 }
