package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Browsers get HTTP/2, so many open streams don't use up their few connections
// per address. Streams arrive as they're sent, and WebSockets still work.
func TestProxyHTTP2(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the background proxy doesn't run on Windows")
	}
	proxyTestEnv(t)
	next, ended := make(chan bool), make(chan bool, 100)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Upgrade") == "websocket":
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			rw.Flush()
			l, _ := rw.ReadString('\n')
			rw.WriteString("echo " + l)
			rw.Flush()
		case r.URL.Path == "/events" || r.URL.Path == "/chunks":
			if r.URL.Path == "/events" {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			for i := 1; ; i++ {
				fmt.Fprintf(w, "data: %d\n", i)
				w.(http.Flusher).Flush()
				select {
				case <-next:
				case <-r.Context().Done():
					ended <- true
					return
				}
			}
		default:
			fmt.Fprintf(w, "%s %s %s", r.Host, r.Header.Get("X-Forwarded-Proto"), r.Header.Get("Cookie"))
		}
	}))
	defer back.Close()
	mustProxy(t, back.URL[strings.LastIndexByte(back.URL, ':'):], "h2.test")

	d, _ := proxyDir()
	for _, name := range []string{"ALM_PROXY_HTTPS_PORT", "ALM_PROXY_HTTP_PORT", "ALM_PROXY_DNS_PORT"} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(l.Addr().String())
		t.Setenv(name, port)
		l.Close()
	}
	link := filepath.Join(t.TempDir(), "alm")
	self, _ := os.Executable()
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd := exec.Command(link, "proxy", "run")
	cmd.Env = append(os.Environ(), "ALM_TEST_CLI=1")
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Log(out.String())
		}
	}()
	addr := "127.0.0.1:" + os.Getenv("ALM_PROXY_HTTPS_PORT")
	for range 200 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	pem, err := os.ReadFile(filepath.Join(d, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	conf := &tls.Config{RootCAs: pool, ServerName: "h2.test"}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	get := func(c *http.Client, path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://h2.test"+path, nil)
		req.Header.Add("Cookie", "a=1; b=2")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	for major, h2 := range map[int]bool{2: true, 1: false} {
		c := &http.Client{Transport: &http.Transport{DialContext: dial, TLSClientConfig: conf.Clone(), ForceAttemptHTTP2: h2, DisableCompression: true}}
		resp := get(c, "/")
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != major || string(b) != "h2.test https a=1; b=2" {
			t.Errorf("HTTP/%d: got %s %q", major, resp.Proto, b)
		}
		for _, path := range []string{"/events", "/chunks"} {
			resp := get(c, path)
			r := bufio.NewReader(resp.Body)
			for i := 1; i <= 3; i++ { // each one before the server sends the next
				if l, err := r.ReadString('\n'); l != fmt.Sprintf("data: %d\n", i) {
					t.Fatalf("HTTP/%d %s: %q %v, want event %d", major, path, l, err, i)
				}
				next <- true
			}
			resp.Body.Close()
			<-ended // closing it reaches the server
		}
		c.CloseIdleConnections()
	}

	// More open streams than a browser's HTTP/1.1 limit, on one connection.
	dials := 0
	c := &http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: conf.Clone(),
		DialContext: func(ctx context.Context, n, a string) (net.Conn, error) { dials++; return dial(ctx, n, a) }}}
	for range 30 {
		resp := get(c, "/events")
		defer resp.Body.Close()
		if l, err := bufio.NewReader(resp.Body).ReadString('\n'); l != "data: 1\n" {
			t.Fatalf("%q %v", l, err)
		}
	}
	if dials != 1 {
		t.Errorf("%d connections for 30 streams, want 1", dials)
	}

	// Browsers open WebSockets on a connection of their own with HTTP/1.1.
	conf.NextProtos = []string{"http/1.1"}
	ws, err := tls.Dial("tcp", addr, conf)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ws.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(ws, "GET /ws HTTP/1.1\r\nHost: h2.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: x\r\n\r\n")
	r := bufio.NewReader(ws)
	if l, _ := r.ReadString('\n'); !strings.Contains(l, " 101 ") {
		t.Fatalf("WebSocket: %q", l)
	}
	io.WriteString(ws, "hi\n")
	for {
		l, err := r.ReadString('\n')
		if l == "echo hi\n" {
			break
		}
		if err != nil {
			t.Fatalf("WebSocket: %q %v", l, err)
		}
	}
}
