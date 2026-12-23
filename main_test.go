package main

import (
	"fmt"
	"io"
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

// demoPlugin is the program of the plugins that plugin_test.go installs.
func demoPlugin(args []string) int {
	home := os.Getenv("ALM_PLUGIN_HOME")
	note := func(s string) {
		f, _ := os.OpenFile(filepath.Join(home, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintln(f, s)
		f.Close()
	}
	switch args[0] {
	case "__setup", "__teardown":
		note(args[0])
		if os.Getenv("DEMO_FAIL") == args[0] {
			return 1
		}
	case "__complete":
		fmt.Printf("start\tStart it\nafter:%s\n@files\n", strings.Join(args[3:], ","))
	case "__tool":
		in, _ := io.ReadAll(os.Stdin)
		if args[1] == "broken" {
			fmt.Fprintln(os.Stderr, "it broke")
			return 1
		}
		fmt.Printf("%s got %s", args[1], in)
	default:
		fmt.Printf("%s|%s|%s|%s\n", os.Getenv("ALM_PLUGIN_NAME"), os.Getenv("ALM_PLUGIN_API"), filepath.Base(home), strings.Join(args, ","))
		if len(args) > 1 && args[1] == "fail" {
			return 3
		}
	}
	return 0
}
