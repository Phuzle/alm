package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func matchJSON(t *testing.T, args ...string) (map[string]any, bool) {
	t.Helper()
	out, err := almCmd(append([]string{"proxy", "match", "--json"}, args...)...).Output()
	var m map[string]any
	if e := json.Unmarshal(out, &m); e != nil {
		t.Fatalf("%v: %v\n%s", args, e, out)
	}
	return m, err == nil
}

// What match says is what the proxy does, for every mix of path, header and
// cookie.
func TestProxyMatchAgreesWithProxy(t *testing.T) {
	proxyTestEnv(t)
	var ports []string
	for range 6 {
		var port string
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, port) }))
		defer s.Close()
		_, port, _ = net.SplitHostPort(s.Listener.Addr().String())
		ports = append(ports, port)
	}
	mustProxy(t, ":"+ports[0], "shop.localhost")
	mustProxy(t, ":"+ports[1], "shop.localhost/api")
	mustProxy(t, ":"+ports[2], "shop.localhost/api/pay")
	mustProxy(t, ":"+ports[3], "shop.localhost", "--if-header", "x-preview: b")
	mustProxy(t, ":"+ports[4], "shop.localhost", "--if-cookie", "preview=b")
	mustProxy(t, ":"+ports[5], "shop.localhost/api", "--if-header", "X-Preview: b", "--if-cookie", "preview=b")

	d, _ := proxyDir()
	front := httptest.NewServer((&proxyServer{routes: &routeTable{file: filepath.Join(d, "routes.json")}, used: newActivity(d)}).handler(true))
	defer front.Close()
	st, err := loadProxyState()
	if err != nil {
		t.Fatal(err)
	}
	hit := map[string]bool{}
	for _, path := range []string{"", "/", "/api", "/api/", "/apix", "/api/pay", "/api/pay/1?x=/api", "/API", "/%61pi", "/api%2Fpay"} {
		for _, headers := range [][]string{nil, {"X-Preview: b"}, {"x-preview:  b "}, {"X-Preview: B"}, {"X-Preview: a", "X-Preview: b"}, {"X-Preview: a, b"}} {
			for _, cookies := range [][]string{nil, {"preview=b"}, {"preview=a"}, {"other=1", "preview=b"}, {`preview="b"`}} {
				r, err := matchRequest("https://Shop.localhost:9999"+path, headers, cookies)
				if err != nil {
					t.Fatal(err)
				}
				a := st.match(r)
				if a.Error != "" || a.Upstream.Addr != "127.0.0.1:"+a.Upstream.Target || len(a.Skipped)+1 < 5 {
					t.Fatalf("%s: %+v", path, a)
				}
				req, _ := http.NewRequest("GET", front.URL+path, nil)
				req.Host = "Shop.localhost:9999"
				for _, h := range headers {
					n, v, _ := strings.Cut(h, ":")
					req.Header.Add(n, strings.TrimSpace(v))
				}
				if cookies != nil {
					req.Header.Set("Cookie", strings.Join(cookies, "; "))
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if string(b) != a.Upstream.Target {
					t.Errorf("%q %v %v: the proxy used %s, match says %s", path, headers, cookies, b, a.Upstream.Target)
				}
				hit[string(b)] = true
			}
		}
	}
	if len(hit) != len(ports) {
		t.Errorf("only %d of %d servers were tried", len(hit), len(ports))
	}
}

func TestProxyMatchOutput(t *testing.T) {
	proxyTestEnv(t)
	mustProxy(t, ":4000", "shop.localhost")
	mustProxy(t, ":4001", "shop.localhost/api")
	mustProxy(t, ":4002", "shop.localhost", "--if-header", "x-preview: b")
	mustProxy(t, ":4003", "shop.localhost", "--if-cookie", "preview=b")
	mustProxy(t, "--source=serve", "ghost", "shop.localhost/ghost")
	mustProxy(t, ":4004", "http://plain.localhost")

	m, ok := matchJSON(t, "https://SHOP.localhost:18443/api/x", "-H", "X-Preview: b", "--cookie", "preview=a")
	if !ok || m["host"] != "shop.localhost" || m["reason"] != nil || m["redirect"] != nil {
		t.Errorf("%v", m)
	}
	if u := m["upstream"].(map[string]any); u["source"] != "port" || u["target"] != "4001" || u["addr"] != "127.0.0.1:4001" {
		t.Errorf("upstream %v", u)
	}
	why := map[string]string{}
	for _, s := range m["skipped"].([]any) {
		s := s.(map[string]any)
		why[s["target"].(string)] = s["reason"].(string) + ": " + s["why"].(string)
	}
	if want := (map[string]string{"4002": "outranked: a more specific rule matched", "4003": `cookie: cookie preview is "a"`, "ghost": "path: the path isn't in /ghost"}); !reflect.DeepEqual(why, want) {
		t.Errorf("skipped %v", why)
	}

	// The link and its rules are written as in ls --json.
	out, err := almCmd("proxy", "ls", "-a", "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var ls []map[string]any
	if err := json.Unmarshal(out, &ls); err != nil {
		t.Fatal(err)
	}
	same := func(got, in map[string]any) bool {
		for k, v := range got {
			if k != "reason" && k != "why" && !reflect.DeepEqual(v, in[k]) {
				return false
			}
		}
		return got["path"] == in["path"] && reflect.DeepEqual(got["header"], in["header"]) && reflect.DeepEqual(got["cookie"], in["cookie"])
	}
	for _, l := range ls {
		if l["host"] != "shop.localhost" {
			continue
		}
		if !same(m["link"].(map[string]any), l) || m["link"].(map[string]any)["rules"] != nil {
			t.Errorf("link %v\nls   %v", m["link"], l)
		}
		var rest []any
		for _, r := range l["rules"].([]any) {
			if r := r.(map[string]any); r["target"] != "4001" {
				rest = append(rest, r)
			} else if !same(m["rule"].(map[string]any), r) {
				t.Errorf("rule %v\nls   %v", m["rule"], r)
			}
		}
		for i, r := range rest { // and in the same order
			if !same(m["skipped"].([]any)[i].(map[string]any), r.(map[string]any)) {
				t.Errorf("skipped %d: %v\nls: %v", i, m["skipped"].([]any)[i], r)
			}
		}
	}

	m, ok = matchJSON(t, "shop.localhost") // the default
	if rule, there := m["rule"]; !ok || !there || rule != nil || m["upstream"].(map[string]any)["target"] != "4000" {
		t.Errorf("default: %v", m)
	}
	if m, ok = matchJSON(t, "http://shop.localhost/api?q=1"); !ok || m["redirect"] != "https://shop.localhost:18443/api?q=1" || m["rule"] == nil {
		t.Errorf("http: %v", m)
	}
	if m, ok = matchJSON(t, "http://plain.localhost/"); !ok || m["redirect"] != nil {
		t.Errorf("an http link: %v", m)
	}
	if m, ok = matchJSON(t, "shop.localhost/ghost"); ok || m["reason"] != "gone" || !strings.Contains(m["error"].(string), "no serve instance named ghost") || m["upstream"].(map[string]any)["target"] != "ghost" {
		t.Errorf("gone: %v", m)
	}
	if m, ok = matchJSON(t, "https://nobody.localhost"); ok || m["reason"] != "no-link" || m["link"] != nil || m["upstream"] != nil {
		t.Errorf("no link: %v", m)
	}

	b, err := almCmd("proxy", "match", "shop.localhost/api").Output()
	if s := string(b); err != nil || !strings.Contains(s, "goes to   port 4001") || !strings.Contains(s, "rule      /api") || !strings.Contains(s, "no header X-Preview") {
		t.Errorf("%v\n%s", err, s)
	}
	for _, bad := range [][]string{{}, {"ftp://shop.localhost"}, {"https://"}, {"shop.localhost", "-H", "nope"}, {"shop.localhost", "-H", "Host: x"}, {"shop.localhost", "--cookie", "x"}, {"shop.localhost", "--take", "x"}} {
		if err := cmdProxy(append([]string{"match"}, bad...)); err == nil {
			t.Errorf("match %v: no error", bad)
		}
	}
}
