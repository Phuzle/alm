package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// A service that takes a while to stop must still be running after a restart.
func TestAgentRestart(t *testing.T) {
	if exec.Command("launchctl", "print", launchdDomain()).Run() != nil {
		t.Skip("no launchd session")
	}
	d := t.TempDir()
	label := fmt.Sprintf("dev.alm.test.%d", os.Getpid())
	plist, script, ready := filepath.Join(d, "a.plist"), filepath.Join(d, "slow.sh"), filepath.Join(d, "ready")
	os.WriteFile(script, []byte("#!/bin/sh\ntrap 'sleep 1; exit 0' TERM\ntouch '"+ready+"'\nwhile :; do sleep 0.1; done\n"), 0o755)
	os.WriteFile(plist, []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>`+label+
		`</string><key>ProgramArguments</key><array><string>`+script+`</string></array><key>RunAtLoad</key><true/></dict></plist>`), 0o644)
	defer agentStop(label)

	pidOf := regexp.MustCompile(`\bpid = (\d+)`)
	start := func() string {
		t.Helper()
		os.Remove(ready)
		if err := agentLoad(label, plist); err != nil {
			t.Fatal(err)
		}
		for range 100 {
			if isFile(ready) {
				out, _ := exec.Command("launchctl", "print", launchdDomain()+"/"+label).Output()
				if m := pidOf.FindSubmatch(out); m != nil {
					return string(m[1])
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the service didn't start")
		return ""
	}
	if a, b := start(), start(); a == b {
		t.Errorf("still the old process %s", a)
	}
	if err := agentStop(label); err != nil {
		t.Error(err)
	}
}
