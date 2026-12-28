package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Many requests at once share connections to the server: a new one for each
// used up the ports of the Mac, and requests failed with 502.
func TestProxyReusesConnections(t *testing.T) {
	proxyTestEnv(t)
	var conns, bad atomic.Int64
	back := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(2 * time.Millisecond)
	}))
	back.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	back.Start()
	defer back.Close()
	_, port, _ := net.SplitHostPort(back.Listener.Addr().String())
	if _, err := updateProxyState(func(st *proxyState) error {
		st.Routes = []proxyRoute{{Host: "load.test", Source: "port", Target: port}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, _ := proxyDir()
	front := httptest.NewServer((&proxyServer{routes: &routeTable{file: filepath.Join(d, "routes.json")}, used: newActivity(d)}).handler(true))
	defer front.Close()
	const workers, each = 48, 25
	cl := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: workers}}
	defer cl.CloseIdleConnections()
	body := bytes.Repeat([]byte("x"), 17<<10)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				r, _ := http.NewRequest("POST", front.URL, bytes.NewReader(body))
				r.Host = "load.test"
				resp, err := cl.Do(r)
				if err != nil {
					bad.Add(1)
					continue
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					bad.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if bad.Load() > 0 {
		t.Errorf("%d of %d requests failed", bad.Load(), workers*each)
	}
	if n := conns.Load(); n > 3*workers {
		t.Errorf("%d connections for %d requests, %d at a time", n, workers*each, workers)
	}
}

// Requests at once ask docker for a container's address once, together.
func TestDockerLookupOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for docker is a shell script")
	}
	d := t.TempDir()
	calls := filepath.Join(d, "calls")
	os.WriteFile(filepath.Join(d, "docker"), []byte("#!/bin/sh\necho x >> '"+calls+"'\nsleep 0.2\necho 127.0.0.1:4321\n"), 0o755)
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	target := "once-" + filepath.Base(d) + ":80"
	defer dockerCache.Delete(target)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			if r, err := resolveRoute(proxyRoute{Source: "docker", Target: target}); err != nil || r.addr != "127.0.0.1:4321" {
				t.Errorf("%+v %v", r, err)
			}
		})
	}
	wg.Wait()
	if b, _ := os.ReadFile(calls); strings.Count(string(b), "x") != 1 {
		t.Errorf("docker ran %d times", strings.Count(string(b), "x"))
	}
}

func TestFailLog(t *testing.T) {
	var b bytes.Buffer
	log.SetOutput(&b)
	defer log.SetOutput(os.Stderr)
	var l failLog
	for _, port := range []string{"1", "2", "3"} {
		a, _ := net.ResolveTCPAddr("tcp", "127.0.0.1:"+port)
		l.add("a.test", &net.OpError{Op: "dial", Net: "tcp", Addr: a, Err: errors.New("can't assign requested address")})
	}
	l.add("b.test", errors.New("EOF"))
	if s := b.String(); strings.Count(s, "\n") != 2 || !strings.Contains(s, "a.test isn't answering: dial: can't assign") {
		t.Errorf("log:\n%s", s)
	}
}
