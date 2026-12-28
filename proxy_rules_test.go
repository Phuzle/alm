package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustProxy(t *testing.T, args ...string) {
	t.Helper()
	if err := cmdProxy(append([]string{"-q"}, args...)); err != nil {
		t.Fatalf("alm proxy %s: %v", strings.Join(args, " "), err)
	}
}

func apply(group, list string, take ...string) error {
	return proxyApply(group, strings.NewReader(list), take, true)
}

// layout is every link and rule as "host[ rule]=target@group".
func layout(t *testing.T) string {
	t.Helper()
	st, err := loadProxyState()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range st.Routes {
		out = append(out, r.Host+"="+r.Target+"@"+r.Group)
		for _, x := range r.Rules {
			out = append(out, r.Host+" "+x.String()+"="+x.Target+"@"+x.Group)
		}
	}
	return strings.Join(out, "\n")
}

func wantLayout(t *testing.T, want ...string) {
	t.Helper()
	if got := layout(t); got != strings.Join(want, "\n") {
		t.Errorf("links are\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
}

func TestProxyRules(t *testing.T) {
	proxyTestEnv(t)
	port := map[string]string{}
	for _, name := range []string{"main", "api", "deep", "head", "both", "cook", "ws"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") == "websocket" {
				c, rw, _ := w.(http.Hijacker).Hijack()
				defer c.Close()
				rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n" + name + "\n")
				rw.Flush()
				return
			}
			w.Header().Set("Vary", "Accept")
			fmt.Fprint(w, name, " ", r.URL.Path, " ", r.Header.Get("X-Preview"))
		}))
		defer s.Close()
		port[name] = s.URL[strings.LastIndexByte(s.URL, ':'):]
	}
	if err := cmdProxy([]string{port["api"], "shop.test/api"}); err == nil {
		t.Error("a rule without a link was accepted")
	}
	mustProxy(t, port["main"], "http://shop.test")
	mustProxy(t, port["main"], "http://plain.test")
	// Added in an order that must not matter.
	mustProxy(t, port["cook"], "shop.test", "--if-cookie", "preview=b")
	mustProxy(t, port["head"], "shop.test", "--if-header", "x-preview: b")
	mustProxy(t, port["api"], "shop.test/api/")
	mustProxy(t, port["both"], "shop.test/api", "--if-header=X-Preview: b")
	mustProxy(t, port["deep"], "shop.test/api/pay")
	mustProxy(t, ":1", "shop.test/down")
	if err := cmdProxy([]string{port["ws"], "shop.test", "--if-header", "X-Other: 1"}); err == nil {
		t.Error("a rule that ties with another was accepted")
	}

	p := &proxyServer{routes: &routeTable{file: filepath.Join(os.Getenv("ALM_PROXY_DIR"), "routes.json")}}
	front := httptest.NewServer(p.handler(false))
	defer front.Close()
	get := func(host, path, header, cookie string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", front.URL+path, nil)
		req.Host = host
		if header != "" {
			req.Header.Set("X-Preview", header)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	for _, c := range []struct{ path, header, cookie, want string }{
		{"/", "", "", "main / "},
		{"/apix", "", "", "main /apix "},
		{"/api", "", "", "api /api "},
		{"/api/x", "", "", "api /api/x "},
		{"/%61pi/x", "", "", "api /api/x "},
		{"/api/pay/1", "b", "", "deep /api/pay/1 b"}, // the longest path beats a header
		{"/api/x", "b", "", "both /api/x b"},
		{"/", "b", "preview=b", "head / b"}, // a header beats a cookie
		{"/", "c", "preview=b", "cook / c"},
		{"/", "B", "preview=c", "main / B"},
		{"/", "", "a=1; preview=c; preview=b", "cook / "},
	} {
		if _, got := get("shop.test", c.path, c.header, c.cookie); got != c.want {
			t.Errorf("%+v went to %q", c, got)
		}
	}
	resp, _ := get("shop.test", "/", "", "")
	if v := strings.Join(resp.Header.Values("Vary"), ","); v != "Accept,Cookie,X-Preview" {
		t.Errorf("Vary = %q", v)
	}
	if resp, _ := get("plain.test", "/", "", ""); strings.Join(resp.Header.Values("Vary"), ",") != "Accept" {
		t.Errorf("a link without rules got Vary %q", resp.Header.Values("Vary"))
	}
	// A dead target is an error that names it, never the default's page.
	if resp, body := get("shop.test", "/down/x", "", ""); resp.StatusCode != 502 || !strings.Contains(body, "/down → port 1") {
		t.Errorf("down rule: %d %s", resp.StatusCode, body)
	}

	// A WebSocket follows the rules too.
	for _, c := range [][2]string{{"GET /hmr HTTP/1.1\r\nX-Preview: b\r\n", "head"}, {"GET /hmr HTTP/1.1\r\nCookie: preview=b\r\n", "cook"}, {"GET /api/pay HTTP/1.1\r\n", "deep"}, {"GET /hmr HTTP/1.1\r\n", "main"}} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, c[0]+"Host: shop.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: x\r\n\r\n")
		br := bufio.NewReader(conn)
		line := ""
		for line != "\r\n" {
			if line, err = br.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := br.ReadString('\n'); got != c[1]+"\n" {
			t.Errorf("websocket %q went to %q", c[0], got)
		}
		conn.Close()
	}

	// Relinking the default keeps the rules; removing goes one by one.
	mustProxy(t, port["ws"], "http://shop.test")
	if _, got := get("shop.test", "/api", "", ""); got != "api /api " {
		t.Errorf("relinking lost a rule: %q", got)
	}
	mustProxy(t, "rm", "shop.test/api")
	mustProxy(t, "rm", "shop.test", "--if-header", "X-PREVIEW: b")
	mustProxy(t, "rm", port["cook"]) // by target
	n := func(s string) string { return port[s][1:] }
	wantLayout(t, "plain.test="+n("main")+"@", "shop.test="+n("ws")+"@", "shop.test /api/pay="+n("deep")+"@", "shop.test /down=1@", "shop.test /api + X-Preview: b="+n("both")+"@")
	mustProxy(t, "rm", "shop.test")
	wantLayout(t, "plain.test="+n("main")+"@")
}

func TestProxyRuleErrors(t *testing.T) {
	proxyTestEnv(t)
	mustProxy(t, ":1", "a.test")
	for _, args := range [][]string{
		{":2", "a.test/x?y"}, {":2", "a.test/x/../y"}, {":2", "a.test/x//y"},
		{":2", "a.test", "--if-header", "novalue"}, {":2", "a.test", "--if-header", "Host: x"}, {":2", "a.test", "--if-header", "a b: x"},
		{":2", "a.test", "--if-cookie", "x"}, {":2", "a.test", "--if-cookie", "x=a;b"}, {":2", "a.test", "--if-cookie"}, {":2", "a.test", "--if-header="},
		{"--http", ":2", "a.test/x"}, {":2", "a.test", "--group", "g"}, {":2", "a.test", "--take", "a.test"}, {"rm", "a.test", "--group", "g"},
	} {
		if err := cmdProxy(args); err == nil {
			t.Errorf("alm proxy %q was accepted", args)
		}
	}
	wantLayout(t, "a.test=1@")
}

const shopGroup = `{"links":[
	{"host":"shop.test","path":"/api","source":"docker","target":"api-1:80"},
	{"host":"shop.test","source":"docker","target":"web-1:80"},
	{"host":"shop.test","header":{"name":"x-preview","value":"b"},"source":"port","target":":4000"},
	{"host":"mail.test","source":"port","target":"4001","http":true}]}`

func TestProxyGroups(t *testing.T) {
	proxyTestEnv(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(apply("shop", shopGroup))
	full := []string{"mail.test=4001@shop", "shop.test=web-1:80@shop", "shop.test /api=api-1:80@shop", "shop.test X-Preview: b=4000@shop"}
	wantLayout(t, full...)
	must(apply("shop", shopGroup)) // again changes nothing
	wantLayout(t, full...)

	// Another owner's names are refused, and nothing else in the list happens.
	mustProxy(t, ":9", "hand.test")
	for _, bad := range []string{
		`{"links":[{"host":"new.test","source":"port","target":"1"},{"host":"hand.test","source":"port","target":"1"}]}`,
		`{"links":[{"host":"new.test","source":"port","target":"1"},{"host":"shop.test","source":"port","target":"1"}]}`,
		`{"links":[{"host":"new.test","source":"port","target":"1"},{"host":"shop.test","path":"/api","source":"port","target":"1"}]}`,
		`{"links":[{"host":"new.test","source":"port","target":"1"},{"host":"none.test","path":"/x","source":"port","target":"1"}]}`,
	} {
		if err := apply("other", bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if err := apply("other", `{"links":[{"host":"hand.test","source":"port","target":"1"}]}`, "shop.test"); err == nil {
		t.Error("--take of a name that isn't in the list was accepted")
	}
	wantLayout(t, append([]string{"hand.test=9@"}, full...)...)

	// --take moves just that name; a rule can join someone else's link.
	must(apply("other", `{"links":[{"host":"hand.test","source":"port","target":"1"},{"host":"shop.test","path":"/pay","source":"port","target":"2"}]}`, "hand.test"))
	wantLayout(t, "hand.test=1@other", "mail.test=4001@shop", "shop.test=web-1:80@shop", "shop.test /api=api-1:80@shop", "shop.test /pay=2@other", "shop.test X-Preview: b=4000@shop")

	// Replacing the link's group keeps the other group's rule.
	must(apply("shop", `{"links":[{"host":"shop.test","source":"docker","target":"web-2:80"}]}`))
	wantLayout(t, "hand.test=1@other", "shop.test=web-2:80@shop", "shop.test /pay=2@other")

	// By hand, the target changes and the owner stays.
	mustProxy(t, ":3", "shop.test")
	wantLayout(t, "hand.test=1@other", "shop.test=3@shop", "shop.test /pay=2@other")

	st, _ := loadProxyState()
	ch, err := st.applyGroup("shop", nil, nil)
	if err != nil || len(ch.lost) != 1 || !strings.Contains(ch.lost[0], "/pay of the group other") {
		t.Errorf("removing a link says it lost %q (%v)", ch.lost, err)
	}
	mustProxy(t, "rm", "--group", "shop")
	wantLayout(t, "hand.test=1@other")
	must(apply("other", `{"links":[]}`))
	wantLayout(t, "")
}

func TestProxyGroupInput(t *testing.T) {
	proxyTestEnv(t)
	if err := apply("shop", shopGroup); err != nil {
		t.Fatal(err)
	}
	before := layout(t)
	link := func(s string) string { return `{"links":[{"host":"a.test","source":"port","target":"1"` + s + `}]}` }
	for _, in := range []string{
		``, `{}`, `{"links":null}`, `[]`, link(``) + `x`, link(`,"pth":"/x"`), link(`,"target":"0"`), link(`,"source":"x"`),
		link(`,"path":"x"`), link(`,"path":"/x","http":true`), link(`,"hostHeader":"x"`), link(`,"host":"a.test/x"`), link(`,"host":"a"`),
		`{"links":[{"host":"a.test","source":"port","target":"1"},{"host":"A.test","source":"port","target":"2"}]}`,
	} {
		if err := apply("shop", in); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	for _, name := range []string{"", "a b", "../x", "-x"} {
		if err := apply(name, link(``)); err == nil {
			t.Errorf("accepted the group name %q", name)
		}
	}
	if layout(t) != before {
		t.Errorf("a refused list changed links:\n%s", layout(t))
	}
}

// A reader never sees half a group, and groups applied at once don't lose any.
func TestProxyGroupAtOnce(t *testing.T) {
	proxyTestEnv(t)
	list := func(g string, target int) string {
		var ls []string
		for i := range 5 {
			ls = append(ls, fmt.Sprintf(`{"host":"%s%d.test","source":"port","target":"%d"}`, g, i, target))
		}
		return `{"links":[` + strings.Join(ls, ",") + `]}`
	}
	if err := apply("a", list("a", 1)); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			st, err := loadProxyState()
			if err != nil {
				t.Errorf("reading while others write: %v", err)
				return
			}
			seen := map[string]int{}
			for _, r := range st.Routes {
				if r.Group == "a" {
					seen[r.Target]++
				}
			}
			for target, n := range seen {
				if n != 5 {
					t.Errorf("saw %d of 5 links at target %s", n, target)
					return
				}
			}
		}
	})
	var writers sync.WaitGroup
	for i := range 8 {
		writers.Go(func() {
			g := "a"
			if i%2 == 1 {
				g = fmt.Sprintf("g%d", i)
			}
			cmd := almCmd("proxy", "apply", "-q", g)
			cmd.Stdin = strings.NewReader(list(g, 100+i))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v: %s", err, out)
			}
		})
	}
	writers.Wait()
	close(stop)
	reader.Wait()
	if st, _ := loadProxyState(); len(st.Routes) != 25 {
		t.Errorf("%d links, want 25", len(st.Routes))
	}
}

func TestProxyListRules(t *testing.T) {
	proxyTestEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	mustProxy(t, ":1", "a.test")
	mustProxy(t, ":1", "b.test")
	if err := apply("g", `{"links":[{"host":"a.test","path":"/x","source":"port","target":"`+port+`"},{"host":"c.test","source":"port","target":"1"}]}`); err != nil {
		t.Fatal(err)
	}
	type rule struct{ Path, Group, Status, Addr, Target string }
	type row struct {
		Host, URL, Group, Status, Target string
		Rules                            []rule
	}
	ls := func(args ...string) (rows []row) {
		t.Helper()
		out, err := almCmd(append([]string{"proxy", "ls", "-a", "--json"}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out, &rows); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return rows
	}
	rows := ls()
	if len(rows) != 3 || rows[0].Status != "down" || rows[0].URL != "https://a.test:18443" || rows[0].Group != "" || len(rows[0].Rules) != 1 || rows[0].Rules[0] != (rule{"/x", "g", "up", "127.0.0.1:" + port, port}) {
		t.Errorf("ls --json: %+v", rows)
	}
	rows = ls("--group", "g")
	hosts := []string{}
	for _, r := range rows {
		hosts = append(hosts, r.Host+":"+r.Status)
	}
	if !slices.Equal(hosts, []string{"a.test:", "c.test:down"}) || len(rows[0].Rules) != 1 {
		t.Errorf("ls --group: %+v", rows)
	}
	if rows := ls("--group", "none"); rows == nil || len(rows) != 0 {
		t.Errorf("an unknown group should be an empty list, got %+v", rows)
	}
	out, _ := almCmd("proxy", "ls", "-a").Output()
	if s := string(out); !strings.Contains(s, "GROUP") || !strings.Contains(s, "↳ /x") {
		t.Errorf("table:\n%s", s)
	}
}

func TestProxyForwardedHeaders(t *testing.T) {
	proxyTestEnv(t)
	seen := make(chan http.Header, 1)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Clone()
		h.Set("Host", r.Host)
		seen <- h
	}))
	defer back.Close()
	addr := strings.TrimPrefix(back.URL, "http://")
	for _, target := range []bool{false, true} {
		for _, isTLS := range []bool{false, true} {
			rt := proxyRoute{Host: "a.test"}
			want := map[string]string{"Host": "a.test", "X-Forwarded-Host": "a.test", "X-Forwarded-Proto": "http", "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Port": "", "Forwarded": ""}
			if target {
				rt.HostHeader = "target"
				want["Host"] = "localhost" + addr[strings.LastIndexByte(addr, ':'):]
			}
			front := httptest.NewUnstartedServer((&proxyServer{}).forward(rt, addr, isTLS))
			if isTLS {
				want["X-Forwarded-Proto"] = "https"
				front.StartTLS()
			} else {
				front.Start()
			}
			req, _ := http.NewRequest("GET", front.URL, nil)
			req.Host = "a.test"
			for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-For", "X-Forwarded-Port", "Forwarded"} {
				req.Header.Set(h, "forged")
			}
			resp, err := front.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := <-seen
			for k, v := range want {
				if got.Get(k) != v {
					t.Errorf("tls=%v target=%v: %s is %q, want %q", isTLS, target, k, got.Get(k), v)
				}
			}
			front.Close()
		}
	}
}

func TestRunningProxy(t *testing.T) {
	proxyTestEnv(t)
	d, _ := proxyDir()
	if runningProxy().Rules {
		t.Error("no proxy, yet it knows rules")
	}
	remove := writeProxyInfo(d)
	if i := runningProxy(); !i.Rules || i.PID != os.Getpid() {
		t.Errorf("running proxy: %+v", i)
	}
	remove()
	if isFile(proxyInfoFile(d)) {
		t.Error("the file stayed behind")
	}
	// Left by one that was killed; an older proxy may run now.
	os.WriteFile(proxyInfoFile(d), []byte(`{"pid":2147483646,"version":"1","rules":true}`), 0o600)
	if runningProxy().Rules {
		t.Error("believed a dead proxy's file")
	}
}

func TestServeRemovesItsRules(t *testing.T) {
	serve := proxyTestEnv(t)
	writeServe(t, serve, "api", "4280")
	mustProxy(t, ":1", "shop.test")
	mustProxy(t, "--source=serve", "api", "shop.test/api")
	unlinkServeProxy("api")
	wantLayout(t, "shop.test=1@")
}
