package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gRPC needs HTTP/2 all the way, trailers, and both sides sending at once.
func TestProxyGRPC(t *testing.T) {
	proxyTestEnv(t)
	back := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		w.Header().Set("Got", r.Proto+" te="+r.Header.Get("Te")+" "+r.Host+" "+r.Header.Get("X-Forwarded-Proto"))
		if r.URL.Path == "/denied" { // an answer with only headers
			w.Header().Set("Grpc-Status", "7")
			return
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		b := make([]byte, 64)
		for { // echo each message as it comes
			n, err := r.Body.Read(b)
			w.Write(bytes.ToUpper(b[:n]))
			w.(http.Flusher).Flush()
			if err != nil {
				break
			}
		}
		w.Header().Set(http.TrailerPrefix+"Grpc-Status", "0")
	}))
	back.Config.Protocols = new(http.Protocols)
	back.Config.Protocols.SetHTTP1(true)
	back.Config.Protocols.SetUnencryptedHTTP2(true)
	back.Start()
	defer back.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, gone, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	_, port, _ := net.SplitHostPort(back.Listener.Addr().String())
	if _, err := updateProxyState(func(st *proxyState) error {
		st.Routes = []proxyRoute{{Host: "grpc.test", Source: "port", Target: port}, {Host: "gone.test", Source: "port", Target: gone}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, _ := proxyDir()
	front := httptest.NewUnstartedServer((&proxyServer{routes: &routeTable{file: filepath.Join(d, "routes.json")}, used: newActivity(d)}).handler(true))
	front.EnableHTTP2 = true
	front.StartTLS()
	defer front.Close()
	c := front.Client()
	c.Timeout = 10 * time.Second
	send := func(host, path, kind string, body io.Reader) *http.Response {
		t.Helper()
		r, _ := http.NewRequest("POST", front.URL+path, body)
		r.Host = host
		r.Header.Set("Content-Type", kind)
		r.Header.Set("Te", "trailers")
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	in, out := io.Pipe()
	resp := send("grpc.test", "/svc/Echo", "application/grpc+proto", in)
	defer resp.Body.Close()
	if got := resp.Header.Get("Got"); got != "HTTP/2.0 te=trailers grpc.test https" {
		t.Errorf("the server got %q", got)
	}
	for _, m := range []string{"one", "two", "three"} { // each answered before the next is sent
		io.WriteString(out, m)
		b := make([]byte, len(m))
		if _, err := io.ReadFull(resp.Body, b); err != nil || string(b) != strings.ToUpper(m) {
			t.Fatalf("%q %v", b, err)
		}
	}
	out.Close()
	if _, err := io.ReadAll(resp.Body); err != nil || resp.Trailer.Get("Grpc-Status") != "0" {
		t.Errorf("trailers %v, %v", resp.Trailer, err)
	}

	resp = send("grpc.test", "/denied", "application/grpc", nil)
	resp.Body.Close()
	if resp.Header.Get("Grpc-Status") != "7" {
		t.Errorf("headers only: %v", resp.Header)
	}

	// The proxy's own failures are gRPC answers too, not a page.
	resp = send("gone.test", "/svc/Echo", "application/grpc", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if m := resp.Header.Get("Grpc-Message"); resp.StatusCode != 200 || resp.Header.Get("Grpc-Status") != "14" || !strings.Contains(m, "isn%27t%20answering") && !strings.Contains(m, "isn't%20answering") || len(b) > 0 {
		t.Errorf("not running: %d %v %q", resp.StatusCode, resp.Header, b)
	}

	// Everything else still gets HTTP/1.1.
	for _, kind := range []string{"application/json", "application/grpc-web+proto"} {
		resp = send("grpc.test", "/", kind, strings.NewReader("x"))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if got := resp.Header.Get("Got"); !strings.HasPrefix(got, "HTTP/1.1 ") {
			t.Errorf("%s: the server got %q", kind, got)
		}
	}
}
