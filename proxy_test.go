package main

import (
	"bufio"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func proxyTestEnv(t *testing.T) (serveDir string) {
	t.Helper()
	d := t.TempDir()
	t.Setenv("ALM_PROXY_DIR", filepath.Join(d, "proxy"))
	t.Setenv("ALM_PROXY_SERVE_DIR", filepath.Join(d, "serve"))
	t.Setenv("ALM_PROXY_NO_SYSTEM", "1")
	t.Setenv("ALM_PROXY_HTTPS_PORT", "18443")
	t.Setenv("ALM_PROXY_HTTP_PORT", "18080")
	t.Setenv("PATH", "") // no docker
	os.MkdirAll(filepath.Join(d, "serve"), 0o755)
	return filepath.Join(d, "serve")
}

func writeServe(t *testing.T, dir, name, port string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".env"), []byte("NAME="+name+"\nDIR=/x\nPORT="+port+"\nPID=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseHost(t *testing.T) {
	for in, want := range map[string]string{"pr.git": "pr.git", "HTTPS://PR.Git/": "pr.git", "a.b.test": "a.b.test", "http://api.test": "api.test"} {
		h, _, err := parseHost(in)
		if err != nil || h != want {
			t.Errorf("parseHost(%q) = %q, %v", in, h, err)
		}
	}
	if _, http, _ := parseHost("http://api.test"); !http {
		t.Error("http:// should ask for plain HTTP")
	}
	for _, bad := range []string{"prm", ":4280", "localhost", "a..b", "-a.test", "x.local", "a b.test"} {
		if _, _, err := parseHost(bad); err == nil {
			t.Errorf("parseHost(%q) should fail", bad)
		}
	}
}

func TestProxyAddResolveRemove(t *testing.T) {
	serve := proxyTestEnv(t)
	writeServe(t, serve, "prm", "4280")
	if err := cmdProxy([]string{"-q", "prm", "pr.git"}); err != nil {
		t.Fatal(err)
	}
	// Either order, a port, plain HTTP by scheme.
	if err := cmdProxy([]string{"-q", "http://api.test", ":8080"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdProxy([]string{"-q", "nope", "x.test"}); err == nil {
		t.Error("an unknown target should fail")
	}
	st, _ := loadProxyState()
	if len(st.Routes) != 2 || st.Routes[0].Host != "api.test" || st.Routes[0].Source != "port" || st.Routes[0].Target != "8080" || !st.Routes[0].HTTP {
		t.Fatalf("routes = %+v", st.Routes)
	}
	r := st.Routes[1]
	if r.Host != "pr.git" || r.Source != "serve" || r.URL() != "https://pr.git:18443" {
		t.Fatalf("route = %+v (%s)", r, r.URL())
	}
	res, err := resolveRoute(r)
	if err != nil || res.addr != "127.0.0.1:4280" {
		t.Fatalf("resolve = %v %v", res, err)
	}
	writeServe(t, serve, "prm", "'4999'") // restarted elsewhere, %q-quoted
	if res, _ := resolveRoute(r); res.addr != "127.0.0.1:4999" {
		t.Errorf("didn't follow the new port: %v", res)
	}
	os.Remove(filepath.Join(serve, "prm.env"))
	if _, err := resolveRoute(r); err != errGone {
		t.Errorf("removed instance: %v", err)
	}
	if got, _ := proxyLookup("prm", "serve"); got.Host != "pr.git" {
		t.Errorf("lookup by target = %+v", got)
	}
	if err := cmdProxy([]string{"rm", "-q", "--source=serve", "prm"}); err != nil {
		t.Fatal(err)
	}
	st, _ = loadProxyState()
	if len(st.Routes) != 1 || st.Routes[0].Host != "api.test" {
		t.Errorf("after rm: %+v", st.Routes)
	}
}

func TestProxyCA(t *testing.T) {
	proxyTestEnv(t)
	ca, created, err := loadOrCreateCA()
	if err != nil || !created {
		t.Fatal(err, created)
	}
	again, created, err := loadOrCreateCA()
	if err != nil || created || !again.cert.Equal(ca.cert) {
		t.Fatal("the CA should be loaded, not made again", err)
	}
	if fi, _ := os.Stat(filepath.Join(os.Getenv("ALM_PROXY_DIR"), "ca-key.pem")); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode().Perm())
	}
	leaf, err := ca.leafFor("pr.git")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: "pr.git", Roots: pool}); err != nil {
		t.Errorf("leaf doesn't verify: %v", err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: "other.git", Roots: pool}); err == nil {
		t.Error("leaf shouldn't cover other names")
	}
	if d := leaf.Leaf.NotAfter.Sub(leaf.Leaf.NotBefore); d > 398*24*time.Hour {
		t.Errorf("leaf lasts %v; browsers refuse more than 398 days", d)
	}
}

func dnsQuery(name string, qtype uint16) []byte {
	q := []byte{0x12, 0x34, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range strings.Split(name, ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	q = append(q, 0)
	q = binary.BigEndian.AppendUint16(q, qtype)
	return binary.BigEndian.AppendUint16(q, 1)
}

func TestDNSAnswer(t *testing.T) {
	a := dnsAnswer(dnsQuery("pr.git", 1))
	if len(a) < 12 || a[0] != 0x12 || a[1] != 0x34 || a[2]&0x80 == 0 || binary.BigEndian.Uint16(a[6:8]) != 1 {
		t.Fatalf("A answer header: %x", a)
	}
	if !strings.HasSuffix(string(a), string([]byte{0, 4, 127, 0, 0, 1})) {
		t.Errorf("A answer doesn't end in 127.0.0.1: %x", a)
	}
	if aaaa := dnsAnswer(dnsQuery("pr.git", 28)); binary.BigEndian.Uint16(aaaa[6:8]) != 0 || aaaa[3]&0x0f != 0 {
		t.Errorf("AAAA should be an empty answer: %x", aaaa)
	}
	if dnsAnswer([]byte{1, 2, 3}) != nil {
		t.Error("garbage should get no answer")
	}
	// Through a real socket.
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go serveDNS(c)
	conn, _ := net.Dial("udp", c.LocalAddr().String())
	defer conn.Close()
	conn.Write(dnsQuery("studio.db", 1))
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil || !strings.HasSuffix(string(buf[:n]), string([]byte{127, 0, 0, 1})) {
		t.Errorf("udp answer %x %v", buf[:n], err)
	}
}

func TestProxyHandler(t *testing.T) {
	serve := proxyTestEnv(t)
	var bport string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			rw.Flush()
			line, _ := rw.ReadString('\n')
			rw.WriteString("echo:" + line)
			rw.Flush()
			return
		}
		if r.URL.Path == "/go" {
			http.Redirect(w, r, "http://localhost:"+bport+"/there", http.StatusFound)
			return
		}
		io.WriteString(w, "host="+r.Host+" proto="+r.Header.Get("X-Forwarded-Proto"))
	}))
	defer backend.Close()
	bport = backend.URL[strings.LastIndexByte(backend.URL, ':')+1:]
	writeServe(t, serve, "web", bport)
	for _, args := range [][]string{{"-q", "web", "app.test"}, {"-q", "--http", ":" + bport, "plain.test"}, {"-q", "--host-header=target", "--http", ":" + bport, "tgt.test"}, {"-q", "--http", ":1", "down.test"}} {
		if err := cmdProxy(args); err != nil {
			t.Fatal(args, err)
		}
	}
	p := &proxyServer{routes: &routeTable{file: filepath.Join(os.Getenv("ALM_PROXY_DIR"), "routes.json")}}
	front := httptest.NewServer(p.handler(false))
	defer front.Close()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(host, path string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", front.URL+path, nil)
		req.Host = host
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	if resp, _ := get("app.test", "/x?y=1"); resp.StatusCode != 308 || resp.Header.Get("Location") != "https://app.test:18443/x?y=1" {
		t.Errorf("https route over http: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := get("plain.test", "/"); body != "host=plain.test proto=http" {
		t.Errorf("plain route: %q", body)
	}
	if _, body := get("tgt.test", "/"); body != "host=localhost:"+bport+" proto=http" {
		t.Errorf("host-header=target: %q", body)
	}
	if resp, _ := get("plain.test", "/go"); resp.Header.Get("Location") != "http://plain.test:18080/there" {
		t.Errorf("redirect to localhost not rewritten: %s", resp.Header.Get("Location"))
	}
	if resp, body := get("down.test", "/"); resp.StatusCode != 502 || !strings.Contains(body, "refresh") {
		t.Errorf("down backend: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("unknown.test", "/"); resp.StatusCode != 404 {
		t.Errorf("unknown host: %d", resp.StatusCode)
	}
	// WebSocket upgrade passes through.
	c, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: plain.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: x\r\n\r\n")
	br := bufio.NewReader(c)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("upgrade: %q", status)
	}
	for {
		l, _ := br.ReadString('\n')
		if l == "\r\n" || l == "" {
			break
		}
	}
	io.WriteString(c, "hi\n")
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if l, _ := br.ReadString('\n'); l != "echo:hi\n" {
		t.Errorf("websocket echo: %q", l)
	}
}

func TestCompleteProxy(t *testing.T) {
	serve := proxyTestEnv(t)
	writeServe(t, serve, "prm", "4280")
	cmdProxy([]string{"-q", "prm", "pr.git"})
	var got []string
	completeProxy(nil, func(n, _ string) { got = append(got, n) })
	if !strings.Contains(strings.Join(got, " "), "setup") || !strings.Contains(strings.Join(got, " "), "prm") {
		t.Errorf("top level: %v", got)
	}
	got = nil
	completeProxy([]string{"rm"}, func(n, _ string) { got = append(got, n) })
	if strings.Join(got, " ") != "pr.git" {
		t.Errorf("after rm: %v", got)
	}
}

func TestProxyConcurrentAdds(t *testing.T) {
	proxyTestEnv(t)
	const n = 20
	errs := make(chan error, n)
	for i := range n {
		go func() {
			out, err := almCmd("proxy", "-q", ":"+strconv.Itoa(5001+i), "h"+strconv.Itoa(i)+".localhost").CombinedOutput()
			if err != nil {
				err = fmt.Errorf("%w: %s", err, out)
			}
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if st, err := loadProxyState(); err != nil || len(st.Routes) != n {
		t.Fatalf("%d links saved, want %d (%v)", len(st.Routes), n, err)
	}
}

func TestProxyKeepsUnknownFields(t *testing.T) {
	proxyTestEnv(t)
	d, _ := proxyDir()
	file := filepath.Join(d, "routes.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"later":[1],"routes":[{"host":"a.localhost","source":"port","target":"1","match":{"header":"X-Preview"}}]}`)
	for _, args := range [][]string{{"-q", ":2", "b.localhost"}, {"-q", ":3", "a.localhost"}, {"rm", "-q", "b.localhost"}} {
		if err := cmdProxy(args); err != nil {
			t.Fatal(err)
		}
	}
	var got struct {
		Version int
		Later   []int
		Routes  []struct {
			Host, Target string
			Match        map[string]string
		}
	}
	b, _ := os.ReadFile(file)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != proxyFormat || len(got.Later) != 1 || len(got.Routes) != 1 || got.Routes[0].Target != "3" || got.Routes[0].Match["header"] != "X-Preview" {
		t.Fatalf("lost something:\n%s", b)
	}

	newer := `{"version":99,"routes":[{"host":"a.localhost","source":"port","target":"1"}]}`
	write(newer)
	if err := cmdProxy([]string{"-q", ":2", "b.localhost"}); err == nil {
		t.Error("changed a file from a newer alm")
	}
	if b, _ := os.ReadFile(file); string(b) != newer {
		t.Errorf("newer file was rewritten: %s", b)
	}
	if st, err := loadProxyState(); err != nil || len(st.Routes) != 1 {
		t.Errorf("a newer file should still be readable: %v", err)
	}
}

func TestProxyPageIcon(t *testing.T) {
	w := httptest.NewRecorder()
	proxyPage(w, 502, "shop isn't answering", "Start it", true)
	b := w.Body.String()
	if !strings.HasPrefix(string(icon16), "<svg") || !strings.Contains(b, `<link rel="icon" href="`+iconURL+`">`) || !strings.Contains(b, "<h1>shop isn't answering</h1><p>Start it</p>") {
		t.Errorf("page:\n%s", b)
	}
}

// Vite and others that listen on "localhost" may get only [::1].
func TestProxyIPv6Only(t *testing.T) {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 here")
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
		c.Close()
		t.Skip("something else has the port on 127.0.0.1")
	}
	back := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "http://[::1]:"+port+"/new", 302)
			return
		}
		io.WriteString(w, "six")
	})}
	go back.Serve(l)
	defer back.Close()

	proxyTestEnv(t)
	mustProxy(t, ":"+port, "http://six.test")
	d, _ := proxyDir()
	h := (&proxyServer{routes: &routeTable{file: filepath.Join(d, "routes.json")}}).handler(false)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "six.test"
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("/"); w.Code != 200 || w.Body.String() != "six" {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if loc := get("/old").Header().Get("Location"); !strings.HasPrefix(loc, "http://six.test") || !strings.HasSuffix(loc, "/new") {
		t.Errorf("redirected to %q", loc)
	}
	if c := checkRoute(proxyRoute{Source: "port", Target: port}); c != (checked{"up", "[::1]:" + port}) {
		t.Errorf("listed as %+v", c)
	}
	n, _ := strconv.Atoi(port)
	if !portBusy(n) || !portAnswers(n) {
		t.Error("alm serve doesn't see it")
	}
	back.Close()
	if c := checkRoute(proxyRoute{Source: "port", Target: port}); c != (checked{"down", "127.0.0.1:" + port}) {
		t.Errorf("once stopped: %+v", c)
	}
}
