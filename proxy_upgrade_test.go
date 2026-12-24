package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProxyUseFree(t *testing.T) {
	u := &proxyUse{}
	in, out := make(chan bool), make(chan bool)
	h := u.count(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { in <- true; <-out }))
	if !u.free(0) {
		t.Error("an unused proxy should be free")
	}
	done := make(chan bool)
	go func() { h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)); close(done) }()
	<-in
	if u.free(0) || u.free(maxUpgradeWait+time.Hour) {
		t.Error("free during a new request")
	}
	u.mu.Lock()
	u.last = time.Now().Add(-2 * time.Minute)
	u.mu.Unlock()
	if u.free(time.Hour) || !u.free(maxUpgradeWait+time.Second) {
		t.Error("a long-lived connection should hold it back, but not forever")
	}
	out <- true
	<-done
	if !u.free(0) {
		t.Error("still busy after the request")
	}
}

// The background proxy switches to a new alm by itself, the way Homebrew
// installs one: the same path becomes a link to another file.
func TestProxyUpgradesItself(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the background proxy doesn't run on Windows")
	}
	proxyTestEnv(t)
	d := t.TempDir()
	self, _ := os.Executable()
	prog, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "alm")
	install := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, name), b, 0o755); err != nil {
			t.Fatal(err)
		}
		os.Remove(link + ".new")
		if err := os.Symlink(name, link+".new"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(link+".new", link); err != nil {
			t.Fatal(err)
		}
	}
	install("one", prog)

	ports := map[string]string{}
	for _, name := range []string{"ALM_PROXY_HTTPS_PORT", "ALM_PROXY_HTTP_PORT", "ALM_PROXY_DNS_PORT"} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		_, ports[name], _ = net.SplitHostPort(l.Addr().String())
		t.Setenv(name, ports[name])
		l.Close()
	}
	hold := make(chan bool)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			w.(http.Flusher).Flush()
			<-hold
		}
		w.Write([]byte("hello"))
	}))
	defer back.Close()
	mustProxy(t, back.URL[strings.LastIndexByte(back.URL, ':'):], "http://up.test")

	pd, _ := proxyDir()
	logFile := filepath.Join(pd, "log")
	lf, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	cmd := exec.Command(link, "proxy", "run")
	cmd.Env = append(os.Environ(), "ALM_TEST_CLI=1", "ALM_PROXY_UPGRADE_CHECK=50ms")
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan bool)
	go func() { cmd.Wait(); close(exited) }()
	defer func() { cmd.Process.Kill(); <-exited }()

	logged := func(s string) int {
		b, _ := os.ReadFile(logFile)
		return strings.Count(string(b), s)
	}
	waitFor := func(what string, n int) {
		t.Helper()
		for range 300 {
			if logged(what) >= n {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		b, _ := os.ReadFile(logFile)
		t.Fatalf("no %q (%d) in the log:\n%s", what, n, b)
	}
	get := func(path string) (*http.Response, error) {
		req, _ := http.NewRequest("GET", "http://127.0.0.1:"+ports["ALM_PROXY_HTTP_PORT"]+path, nil)
		req.Host = "up.test"
		return http.DefaultClient.Do(req)
	}
	const started = ": https :"
	waitFor(started, 1)

	// One that doesn't run is ignored.
	install("broken", []byte("#!/bin/sh\nexit 1\n"))
	waitFor("the proxy stays on", 1)

	// A working one waits for the open request.
	resp, err := get("/hold")
	if err != nil {
		t.Fatal(err)
	}
	install("two", prog)
	waitFor("restarting when no request is open", 1)
	time.Sleep(300 * time.Millisecond)
	if logged(started) != 1 {
		t.Error("restarted during a request")
	}
	close(hold)
	resp.Body.Close()
	waitFor(started, 2)

	if i := runningProxy(); i.PID != cmd.Process.Pid {
		t.Errorf("the proxy is process %d, want the same one, %d", i.PID, cmd.Process.Pid)
	}
	resp, err = get("/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("after the upgrade: %v %v", resp, err)
	}
	resp.Body.Close()
	time.Sleep(300 * time.Millisecond)
	if n := logged(started); n != 2 {
		t.Errorf("started %d times, want 2", n)
	}
	if b, _ := os.ReadFile(filepath.Join(pd, "proxy.pid")); strings.TrimSpace(string(b)) != strconv.Itoa(cmd.Process.Pid) {
		t.Errorf("proxy.pid has %q", b)
	}
}
