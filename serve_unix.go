//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const serveSupported = true

func shellFor() string {
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return "/bin/sh"
}

// serveSpawn starts `bash -c cmd` in a session of its own (so closing the
// terminal doesn't stop it, and its process group can be stopped as a
// whole), with output appended to log. It returns the pid, which is also the
// process group id.
func serveSpawn(dir, cmd string, env []string, log string) (int, error) {
	f, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	c := exec.Command(shellFor(), "-c", cmd)
	c.Dir = dir
	c.Env = env
	c.Stdout, c.Stderr = f, f
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return 0, err
	}
	pid := c.Process.Pid
	// Reap it if it exits while alm is still running (the --wait loop), so
	// it doesn't linger as a zombie that still looks alive.
	go c.Wait()
	return pid, nil
}

// serveExecFG replaces alm with the server, for --fg.
func serveExecFG(dir, cmd string, env []string) error {
	if err := os.Chdir(dir); err != nil {
		return err
	}
	sh := shellFor()
	return syscall.Exec(sh, []string{sh, "-c", cmd}, env)
}

// groupAlive: is any process of group pgid still running?
func groupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		// A group whose leader is a zombie we haven't reaped still answers;
		// count it only if some member is not a zombie.
		return !groupOnlyZombies(pgid)
	}
	return false
}

func groupOnlyZombies(pgid int) bool {
	out, err := exec.Command("ps", "-axo", "pgid=,stat=").Output()
	if err != nil {
		return false
	}
	any := false
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != strconv.Itoa(pgid) {
			continue
		}
		if !strings.HasPrefix(f[1], "Z") {
			return false
		}
		any = true
	}
	return any
}

// groupStop sends TERM to the group, then KILL after 5 s.
func groupStop(pgid int) {
	if pgid <= 0 {
		return
	}
	syscall.Kill(-pgid, syscall.SIGTERM)
	for i := 0; i < 20 && groupAlive(pgid); i++ {
		time.Sleep(250 * time.Millisecond)
	}
	if groupAlive(pgid) {
		syscall.Kill(-pgid, syscall.SIGKILL)
		time.Sleep(100 * time.Millisecond)
	}
}

func groupPids(pgid int) []string {
	out, err := exec.Command("ps", "-axo", "pid=,pgid=").Output()
	if err != nil {
		return nil
	}
	var pids []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == strconv.Itoa(pgid) {
			pids = append(pids, f[0])
		}
	}
	return pids
}

var ssPid = regexp.MustCompile(`pid=(\d+)`)

// listenPorts lists the TCP ports group pgid's processes listen on.
func listenPorts(pgid int) []int {
	pids := groupPids(pgid)
	if len(pids) == 0 {
		return nil
	}
	seen := map[int]bool{}
	if have("lsof") {
		out, _ := exec.Command("lsof", "-nP", "-a", "-p", strings.Join(pids, ","), "-iTCP", "-sTCP:LISTEN").Output()
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) < 9 || f[0] == "COMMAND" {
				continue
			}
			addr := f[8]
			if p, err := strconv.Atoi(addr[strings.LastIndexByte(addr, ':')+1:]); err == nil {
				seen[p] = true
			}
		}
	} else if runtime.GOOS == "linux" && have("ss") {
		want := map[string]bool{}
		for _, p := range pids {
			want[p] = true
		}
		out, _ := exec.Command("ss", "-ltnpH").Output()
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) < 4 {
				continue
			}
			for _, m := range ssPid.FindAllStringSubmatch(line, -1) {
				if want[m[1]] {
					a := f[3]
					if p, err := strconv.Atoi(a[strings.LastIndexByte(a, ':')+1:]); err == nil {
						seen[p] = true
					}
				}
			}
		}
	}
	var ports []int
	for p := range seen {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return ports
}
