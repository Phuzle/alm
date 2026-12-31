package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// --- certificate authority ----------------------------------------------------

type proxyCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	mu   sync.Mutex
	leaf map[string]*tls.Certificate
}

func caPaths() (certFile, keyFile string, err error) {
	d, err := proxyDir()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(d, "ca.pem"), filepath.Join(d, "ca-key.pem"), nil
}

// loadOrCreateCA returns the local authority, creating it the first time.
// created is true when a new one was made (and so still needs trusting).
func loadOrCreateCA() (ca *proxyCA, created bool, err error) {
	certFile, keyFile, err := caPaths()
	if err != nil {
		return nil, false, err
	}
	if cb, err1 := os.ReadFile(certFile); err1 == nil {
		kb, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, false, err
		}
		ca, err := parseCA(cb, kb)
		return ca, false, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	tmpl := &x509.Certificate{
		SerialNumber:          randSerial(),
		Subject:               pkix.Name{Organization: []string{"alm proxy"}, CommonName: fmt.Sprintf("alm proxy CA (%s@%s)", user, host)},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, false, err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, false, err
	}
	cert, _ := x509.ParseCertificate(der)
	return &proxyCA{cert: cert, key: key, leaf: map[string]*tls.Certificate{}}, true, nil
}

func parseCA(certPEM, keyPEM []byte) (*proxyCA, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, errors.New("the proxy's CA files are damaged (delete ~/.config/alm/proxy/ca*.pem and run alm proxy setup)")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	return &proxyCA{cert: cert, key: key, leaf: map[string]*tls.Certificate{}}, nil
}

func randSerial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

// leafFor issues (and caches) a certificate for one hostname.
func (ca *proxyCA) leafFor(host string) (*tls.Certificate, error) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leaf[host]; ok && time.Until(c.Leaf.NotAfter) > 24*time.Hour {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: randSerial(),
		Subject:      pkix.Name{Organization: []string{"alm proxy"}, CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 390), // browsers refuse more than 398 days
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	leaf, _ := x509.ParseCertificate(der)
	c := &tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key, Leaf: leaf}
	ca.leaf[host] = c
	return c, nil
}

// --- routes, reloaded when routes.json changes ---------------------------------

type routeTable struct {
	mu     sync.RWMutex
	mtime  time.Time
	routes map[string]proxyRoute
	file   string
}

func (t *routeTable) get(host string) (proxyRoute, bool) {
	t.reload()
	t.mu.RLock()
	defer t.mu.RUnlock()
	host = linkName(host)
	if r, ok := t.routes[host]; ok {
		return r, true
	}
	return proxyRoute{}, false
}

// all returns the current routes; ok is false when they couldn't be read.
func (t *routeTable) all() (routes []proxyRoute, ok bool) {
	t.reload()
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, r := range t.routes {
		routes = append(routes, r)
	}
	return routes, t.routes != nil
}

func (t *routeTable) reload() {
	fi, err := os.Stat(t.file)
	if err != nil {
		t.mu.Lock()
		t.routes = map[string]proxyRoute{}
		t.mu.Unlock()
		return
	}
	t.mu.RLock()
	same := fi.ModTime().Equal(t.mtime) && t.routes != nil
	t.mu.RUnlock()
	if same {
		return
	}
	st, err := loadProxyState()
	if err != nil {
		log.Printf("routes: %v", err)
		return
	}
	m := map[string]proxyRoute{}
	for _, r := range st.Routes {
		m[r.Host] = r
	}
	t.mu.Lock()
	t.routes, t.mtime = m, fi.ModTime()
	t.mu.Unlock()
}

// --- the proxy ---------------------------------------------------------------

type proxyServer struct {
	routes *routeTable
	ca     *proxyCA
	used   *activity
}

// linkName is a request's host the way links are stored.
func linkName(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }

// httpsURL is where a plain HTTP request to an https link is sent.
func httpsURL(host string, r *http.Request) string {
	return "https://" + host + portSuffix(proxyHTTPSPort(), 443) + r.URL.RequestURI()
}

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func (p *proxyServer) handler(isTLS bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(hostOnly(r.Host))
		rt, ok := p.routes.get(host)
		if !ok {
			proxyPage(w, http.StatusNotFound, "Nothing linked to "+host,
				"Link it with <code>alm proxy &lt;serve name|container|:port&gt; "+html.EscapeString(host)+"</code>.", false)
			return
		}
		if !isTLS && !rt.HTTP {
			http.Redirect(w, r, httpsURL(host, r), http.StatusPermanentRedirect)
			return
		}
		rt = rt.pick(r)
		res, err := resolveRoute(rt)
		if err != nil {
			if errors.Is(err, errGone) {
				proxyFailed(w, r, html.EscapeString(rt.name()+": "+describeResolveErr(rt, err)), startHint(rt))
				return
			}
			proxyFailed(w, r, html.EscapeString(rt.name()+": "+err.Error()), startHint(rt))
			return
		}
		answered, done := p.used.start(rt)
		defer done()
		f := p.forward(rt, res.addr, isGRPC(r))
		modify := f.ModifyResponse
		f.ModifyResponse = func(resp *http.Response) error {
			answered()
			return modify(resp)
		}
		f.ServeHTTP(w, r)
	})
}

func startHint(r proxyRoute) string {
	switch r.Source {
	case "serve":
		return "Start it with <code>alm serve restart " + html.EscapeString(r.Target) + "</code>. This page reloads when it's back."
	case "docker":
		return "Start it with <code>docker start " + html.EscapeString(strings.SplitN(r.Target, ":", 2)[0]) + "</code>. This page reloads when it's back."
	}
	return "Nothing answers on port " + html.EscapeString(r.Target) + ". This page reloads when it's back."
}

var localTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dialLocal
	// Go keeps 2 idle connections per server and closes the rest. With many
	// requests at once nearly each one then opens its own, and a closed one
	// holds its port for 30 seconds: macOS runs out of its 16384.
	t.MaxIdleConns, t.MaxIdleConnsPerHost = 0, 512
	// Below the 5 seconds after which Node and uvicorn hang up, so a request
	// doesn't go out on a connection the server is just closing.
	t.IdleConnTimeout = 4 * time.Second
	return t
}()

// grpcTransport speaks HTTP/2 without TLS, which is what gRPC servers on this
// machine speak. Any other server gets HTTP/1.1, as not all know HTTP/2.
var grpcTransport = func() *http.Transport {
	t := localTransport.Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetUnencryptedHTTP2(true)
	return t
}()

// isGRPC: gRPC-Web isn't meant, it's made for HTTP/1.1.
func isGRPC(r *http.Request) bool {
	t, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	t = strings.ToLower(strings.TrimSpace(t))
	return r.ProtoMajor == 2 && (t == "application/grpc" || strings.HasPrefix(t, "application/grpc+"))
}

// proxyFailed answers a request that can't reach its server: a page, or for
// gRPC the status UNAVAILABLE with the page's title as the message.
func proxyFailed(w http.ResponseWriter, r *http.Request, title, body string) {
	if !isGRPC(r) {
		proxyPage(w, http.StatusBadGateway, title, body, true)
		return
	}
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Grpc-Status", "14")
	w.Header().Set("Grpc-Message", url.PathEscape("alm proxy: "+html.UnescapeString(title)))
	w.WriteHeader(http.StatusOK)
}

// failLog says why requests to a link fail, at most once per link and reason
// every 10 seconds.
type failLog struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var proxyFails failLog

func (l *failLog) add(link string, err error) {
	if errors.Is(err, context.Canceled) { // the browser went away
		return
	}
	reason := err.Error()
	if op := (*net.OpError)(nil); errors.As(err, &op) { // without the ports, which differ each time
		reason = op.Op + ": " + op.Err.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now, key := time.Now(), link+"\x00"+reason
	if now.Sub(l.last[key]) < 10*time.Second {
		return
	}
	if l.last == nil || len(l.last) > 1000 {
		l.last = map[string]time.Time{}
	}
	l.last[key] = now
	log.Printf("%s isn't answering: %s", link, reason)
}

func (p *proxyServer) forward(rt proxyRoute, addr string, grpc bool) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: addr}
	public := rt.URL()
	transport := localTransport
	if grpc {
		transport = grpcTransport
	}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// These three are documented in the README; apps rely on them. The
			// client's own values never get through.
			pr.SetXForwarded()
			pr.Out.Header.Del("X-Forwarded-Port")
			if rt.HostHeader == "target" {
				pr.Out.Host = "localhost:" + addr[strings.LastIndexByte(addr, ':')+1:]
			} else {
				pr.Out.Host = pr.In.Host
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			rt.addVary(resp.Header)
			// Redirects the app makes to its own localhost address go to the public name.
			if loc := resp.Header.Get("Location"); loc != "" {
				port := addr[strings.LastIndexByte(addr, ':')+1:]
				for _, h := range []string{"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port} {
					for _, s := range []string{"http://", "https://"} {
						if strings.HasPrefix(loc, s+h) {
							resp.Header.Set("Location", public+strings.TrimPrefix(loc, s+h))
						}
					}
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			proxyFails.add(rt.name(), err)
			proxyFailed(w, r, html.EscapeString(rt.name())+" isn't answering", startHint(rt))
		},
		ErrorLog: log.New(os.Stderr, "", log.LstdFlags),
	}
}

//go:embed assets/icon-16.svg
var icon16 []byte

// iconURL is alm's icon as a data: URL. The page's address belongs to an app,
// so the page can't point at a file there.
var iconURL = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(icon16)

func proxyPage(w http.ResponseWriter, code int, title, body string, retry bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	refresh := ""
	if retry {
		refresh = `<meta http-equiv="refresh" content="2">`
	}
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8">%s<title>%s</title><link rel="icon" href="%s">
<style>body{font:15px/1.5 -apple-system,system-ui,sans-serif;margin:0;display:grid;place-items:center;min-height:100vh;background:#fafafa;color:#222}
main{max-width:34rem;padding:2rem}h1{font-size:1.2rem;margin:0 0 .5rem}code{background:#eee;padding:.1rem .35rem;border-radius:4px}
small{color:#888}@media(prefers-color-scheme:dark){body{background:#151515;color:#ddd}code{background:#2a2a2a}}</style></head>
<body><main><h1>%s</h1><p>%s</p><small>alm proxy</small></main></body></html>`, refresh, title, iconURL, title, body)
}

// loopbackOnly closes connections from other machines: the ports are bound on
// all interfaces (macOS lets a normal user bind 80/443 only that way).
type loopbackOnly struct{ net.Listener }

func (l loopbackOnly) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok && a.IP.IsLoopback() {
			return c, nil
		}
		c.Close()
	}
}

func listenAll(port int) (net.Listener, error) {
	l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	return loopbackOnly{l}, nil
}

// proxyRun is the background process: HTTPS, HTTP and DNS.
func proxyRun() error {
	d, err := proxyDir()
	if err != nil {
		return err
	}
	ca, _, err := loadOrCreateCA()
	if err != nil {
		return err
	}
	p := &proxyServer{routes: &routeTable{file: filepath.Join(d, "routes.json")}, ca: ca, used: newActivity(d)}
	tlsConf := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			host := strings.ToLower(hello.ServerName)
			if _, ok := p.routes.get(host); !ok {
				return nil, fmt.Errorf("no route for %q", host)
			}
			return ca.leafFor(host)
		},
	}
	errc := make(chan error, 3)
	use := &proxyUse{}
	secure := &http.Server{Handler: use.count(p.handler(true)), ReadHeaderTimeout: 10 * time.Second, ErrorLog: quietTLSLog(), TLSConfig: tlsConf}
	plain := &http.Server{Handler: use.count(p.handler(false)), ReadHeaderTimeout: 10 * time.Second}
	hs, err := listenAll(proxyHTTPSPort())
	if err != nil {
		return fmt.Errorf("can't listen on port %d: %w", proxyHTTPSPort(), err)
	}
	go func() { errc <- secure.ServeTLS(hs, "", "") }() // offers HTTP/2 too
	if h, err := listenAll(proxyHTTPPort()); err != nil {
		log.Printf("port %d is busy, so http:// links and the https redirect are off: %v", proxyHTTPPort(), err)
	} else {
		go func() { errc <- plain.Serve(h) }()
	}
	dns, err := net.ListenPacket("udp", "127.0.0.1:"+strconv.Itoa(proxyDNSPort()))
	if err != nil {
		return fmt.Errorf("DNS on 127.0.0.1:%d: %w", proxyDNSPort(), err)
	}
	go func() { errc <- serveDNS(dns) }()
	pidFile := filepath.Join(d, "proxy.pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(pidFile)
	if routes, ok := p.routes.all(); ok {
		p.used.sync(routes)
	}
	_ = p.used.save() // before the next line says it's there
	defer p.used.save()
	defer writeProxyInfo(d)()
	go p.used.keepSaving(p.routes)
	log.Printf("alm proxy %s: https :%d, http :%d, dns 127.0.0.1:%d", getVersion(), proxyHTTPSPort(), proxyHTTPPort(), proxyDNSPort())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	upgraded := make(chan string)
	if runtime.GOOS != "windows" { // it can't replace a running program
		every, err := time.ParseDuration(os.Getenv("ALM_PROXY_UPGRADE_CHECK")) // tests
		if err != nil || every <= 0 {
			every = 30 * time.Second
		}
		go watchUpgrade(ownPath(), use, every, upgraded)
	}
	select {
	case err := <-errc:
		return err
	case exe := <-upgraded:
		_ = p.used.save()
		return fmt.Errorf("couldn't start the upgraded alm: %w", become(exe, secure, plain))
	case <-sig:
		return nil
	}
}

// quietTLSLog drops the handshake noise from clients that probe unknown names.
func quietTLSLog() *log.Logger {
	return log.New(filterWriter{}, "", 0)
}

type filterWriter struct{}

func (filterWriter) Write(b []byte) (int, error) {
	if !strings.Contains(string(b), "TLS handshake error") {
		log.Print(strings.TrimSpace(string(b)))
	}
	return len(b), nil
}

// --- DNS -----------------------------------------------------------------------

// serveDNS answers A queries with 127.0.0.1. The system only sends it names in
// the endings set up in /etc/resolver, so every name there is ours. Anything
// else gets an empty answer (so AAAA falls back to A at once).
func serveDNS(c net.PacketConn) error {
	buf := make([]byte, 1500)
	for {
		n, addr, err := c.ReadFrom(buf)
		if err != nil {
			return err
		}
		if resp := dnsAnswer(buf[:n]); resp != nil {
			_, _ = c.WriteTo(resp, addr)
		}
	}
}

func dnsAnswer(q []byte) []byte {
	if len(q) < 12 || binary.BigEndian.Uint16(q[4:6]) != 1 || q[2]&0x80 != 0 {
		return nil
	}
	// Walk the question name.
	i := 12
	for i < len(q) && q[i] != 0 {
		if q[i]&0xC0 != 0 {
			return nil
		}
		i += int(q[i]) + 1
	}
	if i+5 > len(q) {
		return nil
	}
	end := i + 5 // zero byte, type, class
	qtype := binary.BigEndian.Uint16(q[i+1 : i+3])
	resp := make([]byte, 0, end+16)
	resp = append(resp, q[0], q[1])
	flags := uint16(0x8400) | uint16(q[2]&0x01)<<8 // QR, AA, copy RD
	resp = binary.BigEndian.AppendUint16(resp, flags)
	ancount := uint16(0)
	if qtype == 1 {
		ancount = 1
	}
	resp = binary.BigEndian.AppendUint16(resp, 1)
	resp = binary.BigEndian.AppendUint16(resp, ancount)
	resp = append(resp, 0, 0, 0, 0)
	resp = append(resp, q[12:end]...)
	if ancount == 1 {
		resp = append(resp, 0xC0, 0x0C, 0, 1, 0, 1, 0, 0, 0, 5, 0, 4, 127, 0, 0, 1)
	}
	return resp
}
