package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type usedRow struct {
	Host, Target string
	linkActivity
	Rules []struct {
		Path string
		linkActivity
	}
}

func listUsed(t *testing.T) map[string]linkActivity {
	t.Helper()
	out, err := almCmd("proxy", "ls", "-a", "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []usedRow
	if err := json.Unmarshal(out, &rows); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m := map[string]linkActivity{}
	for _, r := range rows {
		m[r.Host] = r.linkActivity
		for _, x := range r.Rules {
			m[r.Host+x.Path] = x.linkActivity
		}
	}
	return m
}

func TestProxyActivity(t *testing.T) {
	proxyTestEnv(t)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			rw.Flush()
			rw.ReadString('\n')
			return
		}
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
		}
	}))
	defer back.Close()
	port := back.URL[strings.LastIndexByte(back.URL, ':'):]
	mustProxy(t, port, "http://a.test")
	mustProxy(t, port, "a.test/api")
	mustProxy(t, port, "http://b.test")
	mustProxy(t, ":1", "http://down.test")

	d, _ := proxyDir()
	table := func() *routeTable { return &routeTable{file: filepath.Join(d, "routes.json")} }
	p := &proxyServer{routes: table(), used: newActivity(d)}
	front := httptest.NewServer(p.handler(false))
	defer front.Close()
	save := func() {
		t.Helper()
		routes, ok := p.routes.all()
		if !ok {
			t.Fatal("no routes")
		}
		p.used.sync(routes)
		if err := p.used.save(); err != nil {
			t.Fatal(err)
		}
	}
	get := func(host, path string) {
		t.Helper()
		req, _ := http.NewRequest("GET", front.URL+path, nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	save()
	if u := listUsed(t)["a.test"]; u != (linkActivity{}) {
		t.Errorf("no proxy is running, so use is unknown, not %+v", u)
	}
	defer writeProxyInfo(d)()

	get("a.test", "/api/x")
	get("b.test", "/missing") // the server answered, so it counts
	get("down.test", "/")
	save()
	got := listUsed(t)
	for name, want := range map[string]bool{"a.test": false, "a.test/api": true, "b.test": true, "down.test": false} {
		u := got[name]
		if u.TrackedSince == nil || u.OpenConnections == nil || *u.OpenConnections != 0 || (u.LastRequest != nil) != want {
			b, _ := json.Marshal(u)
			t.Errorf("%s: %s, want used = %v", name, b, want)
		}
	}

	// An open WebSocket is use for as long as it lasts, and when it ends.
	c, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET /hmr HTTP/1.1\r\nHost: a.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: x\r\n\r\n")
	if l, _ := bufio.NewReader(c).ReadString('\n'); !strings.Contains(l, "101") {
		t.Fatalf("upgrade: %q", l)
	}
	save()
	if u := listUsed(t)["a.test"]; u.OpenConnections == nil || *u.OpenConnections != 1 || u.LastRequest == nil {
		t.Errorf("with a WebSocket open: %+v", u)
	}
	key := func(host string) *linkUse {
		p.used.mu.Lock()
		defer p.used.mu.Unlock()
		for k, u := range p.used.links {
			if strings.HasPrefix(k, host+"\n\n") {
				return u
			}
		}
		t.Fatalf("%s isn't tracked", host)
		return nil
	}
	u := key("a.test")
	p.used.mu.Lock()
	u.last = u.last.Add(-time.Hour)
	p.used.mu.Unlock()
	c.Close()
	for range 100 {
		p.used.mu.Lock()
		open := u.open
		p.used.mu.Unlock()
		if open == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	save()
	if u := listUsed(t)["a.test"]; *u.OpenConnections != 0 || time.Since(*u.LastRequest) > time.Minute {
		t.Errorf("closing a WebSocket should count as use: %+v", u)
	}

	// The next proxy goes on from here; a link moved elsewhere starts afresh.
	hourAgo := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	p.used.mu.Lock()
	for _, u := range p.used.links {
		u.since, u.last = hourAgo, hourAgo
		u.open = 2 // as if it had been killed
	}
	p.used.changed = true
	p.used.mu.Unlock()
	if err := p.used.save(); err != nil {
		t.Fatal(err)
	}
	p = &proxyServer{routes: table(), used: newActivity(d)}
	mustProxy(t, ":2", "http://b.test")
	mustProxy(t, "rm", "down.test")
	save()
	got = listUsed(t)
	if u := got["a.test"]; !u.TrackedSince.Equal(hourAgo) || !u.LastRequest.Equal(hourAgo) || *u.OpenConnections != 0 {
		t.Errorf("after a restart: %+v", u)
	}
	if u := got["b.test"]; u.LastRequest != nil || time.Since(*u.TrackedSince) > time.Minute {
		t.Errorf("after moving a link: %+v", u)
	}
	if n := len(readActivity(d)); n != 3 {
		t.Errorf("%d entries saved, want 3 without the removed link", n)
	}
	if out, _ := almCmd("proxy", "ls", "-a").Output(); !strings.Contains(string(out), "USED") || !strings.Contains(string(out), "1h ago") || !strings.Contains(string(out), "not yet") {
		t.Errorf("table:\n%s", out)
	}
	os.WriteFile(activityFile(d), []byte("{"), 0o600)
	if u := listUsed(t)["a.test"]; u != (linkActivity{}) {
		t.Errorf("a damaged file should mean unknown: %+v", u)
	}
}
