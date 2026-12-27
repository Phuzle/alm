package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// alm proxy links a hostname (pr.git, studio.db, app.test…) to a local server:
// a `serve` instance, a Docker container or a port. A background process
// (`alm proxy run`, started at login) answers on 443/80 with certificates from a
// local authority, and on 127.0.0.1:5354 for DNS of the endings it manages.

type proxyRoute struct {
	Host   string `json:"host"`
	Source string `json:"source"` // serve | docker | port
	Target string `json:"target"` // serve name, container[:port], or port
	HTTP   bool   `json:"http,omitempty"`
	// HostHeader "target" sends localhost:PORT upstream instead of the public name.
	HostHeader string      `json:"hostHeader,omitempty"`
	HostsFile  bool        `json:"hostsFile,omitempty"` // resolved via /etc/hosts (a real TLD)
	Added      time.Time   `json:"added"`
	Group      string      `json:"group,omitempty"` // set by `alm proxy apply`
	Rules      []proxyRule `json:"rules,omitempty"` // in the order they are tried

	rule  string                     // the rule pick chose, for messages
	extra map[string]json.RawMessage // fields a newer alm wrote; saved back as they are
}

// proxyFormat is the routes.json format this alm writes. A file with a higher
// version is read but never changed.
const proxyFormat = 1

type proxyState struct {
	Version int
	Routes  []proxyRoute

	extra map[string]json.RawMessage
}

var proxyRouteFields = []string{"host", "source", "target", "http", "hostHeader", "hostsFile", "added", "group", "rules"}

func (s *proxyState) UnmarshalJSON(b []byte) error {
	var known struct {
		Version int               `json:"version"`
		Routes  []json.RawMessage `json:"routes"`
	}
	if err := json.Unmarshal(b, &known); err != nil {
		return err
	}
	s.Version, s.Routes = known.Version, nil
	for _, raw := range known.Routes {
		var r proxyRoute
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		var err error
		if r.extra, err = unknownFields(raw, proxyRouteFields); err != nil {
			return err
		}
		s.Routes = append(s.Routes, r)
	}
	var err error
	s.extra, err = unknownFields(b, []string{"version", "routes"})
	return err
}

func (s proxyState) MarshalJSON() ([]byte, error) {
	routes := make([]json.RawMessage, 0, len(s.Routes))
	for _, r := range s.Routes {
		b, err := withFields(r, r.extra)
		if err != nil {
			return nil, err
		}
		routes = append(routes, b)
	}
	return withFields(struct {
		Version int               `json:"version"`
		Routes  []json.RawMessage `json:"routes"`
	}{s.Version, routes}, s.extra)
}

// unknownFields returns the fields of a JSON object that aren't in known.
func unknownFields(b []byte, known []string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for _, k := range known {
		delete(m, k)
	}
	return m, nil
}

// withFields encodes the struct v and adds extra fields to it.
func withFields(v any, extra map[string]json.RawMessage) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(extra) == 0 {
		return b, err
	}
	more, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	return append(append(b[:len(b)-1], ','), more[1:]...), nil
}

func (r proxyRoute) URL() string {
	if r.HTTP {
		return "http://" + r.Host + portSuffix(proxyHTTPPort(), 80)
	}
	return "https://" + r.Host + portSuffix(proxyHTTPSPort(), 443)
}

func portSuffix(p, def int) string {
	if p == def {
		return ""
	}
	return ":" + strconv.Itoa(p)
}

func envPort(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func proxyHTTPSPort() int { return envPort("ALM_PROXY_HTTPS_PORT", 443) }
func proxyHTTPPort() int  { return envPort("ALM_PROXY_HTTP_PORT", 80) }
func proxyDNSPort() int   { return envPort("ALM_PROXY_DNS_PORT", 5354) }

func almDir() (string, error) {
	p, err := storePath()
	if err != nil {
		return "", err
	}
	return filepath.Dir(p), nil
}

func proxyDir() (string, error) {
	if d := os.Getenv("ALM_PROXY_DIR"); d != "" {
		return d, os.MkdirAll(d, 0o700)
	}
	d, err := almDir()
	if err != nil {
		return "", err
	}
	d = filepath.Join(d, "proxy")
	return d, os.MkdirAll(d, 0o700)
}

func serveInstancesDir() string { return serveInstDir() }

func loadProxyState() (*proxyState, error) {
	d, err := proxyDir()
	if err != nil {
		return nil, err
	}
	st := &proxyState{}
	b, err := readShared(filepath.Join(d, "routes.json"))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("routes.json: %w", err)
	}
	return st, nil
}

// updateProxyState changes routes.json: change gets the current routes and
// edits them, while other alm processes wait. It returns the saved state.
func updateProxyState(change func(*proxyState) error) (*proxyState, error) {
	d, err := proxyDir()
	if err != nil {
		return nil, err
	}
	unlock, err := lockFile(filepath.Join(d, "routes.lock"))
	if err != nil {
		return nil, fmt.Errorf("locking routes.json: %w", err)
	}
	defer unlock()
	st, err := loadProxyState()
	if err != nil {
		return nil, err
	}
	if st.Version > proxyFormat {
		return nil, fmt.Errorf("routes.json was written by a newer alm (format %d, this one knows %d): upgrade alm to change links", st.Version, proxyFormat)
	}
	if err := change(st); err != nil {
		return nil, err
	}
	return st, st.save(d)
}

// save writes routes.json; only updateProxyState calls it, holding the lock.
func (s *proxyState) save(d string) error {
	s.Version = proxyFormat
	slices.SortFunc(s.Routes, func(a, b proxyRoute) int { return strings.Compare(a.Host, b.Host) })
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(d, "routes.json"), append(b, '\n'), 0o600)
}

func (s *proxyState) find(host string) int {
	for i, r := range s.Routes {
		if r.Host == host {
			return i
		}
	}
	return -1
}

var hostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// parseHost accepts pr.git, https://pr.git or http://pr.git/ and returns the
// name and whether plain HTTP was asked for.
func parseHost(s string) (host string, http bool, err error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch {
	case strings.HasPrefix(s, "http://"):
		http, s = true, s[len("http://"):]
	case strings.HasPrefix(s, "https://"):
		s = s[len("https://"):]
	}
	s = strings.TrimSuffix(s, "/")
	if !hostRe.MatchString(s) {
		return "", false, fmt.Errorf("%q isn't a hostname like pr.git or app.test", s)
	}
	if s == "localhost" || strings.HasSuffix(s, ".local") {
		return "", false, fmt.Errorf("%s is handled by the system (use another ending, like .test or .localhost)", s)
	}
	return s, http, nil
}

func tldOf(host string) string { return host[strings.LastIndexByte(host, '.')+1:] }

// --- finding where a source is now ------------------------------------------

var errGone = errors.New("gone")

type resolved struct {
	addr string // 127.0.0.1:PORT
	note string
}

var dockerCache sync.Map // target → cachedAddr

type cachedAddr struct {
	addr string
	err  error
	at   time.Time
}

// resolveRoute finds the address the route points at right now, so a serve
// instance that restarted on another port, or a recreated container, is followed.
func resolveRoute(r proxyRoute) (resolved, error) {
	switch r.Source {
	case "port":
		p := strings.TrimPrefix(r.Target, ":")
		return resolved{addr: "127.0.0.1:" + p}, nil
	case "serve":
		port, err := servePort(r.Target)
		if err != nil {
			return resolved{}, err
		}
		return resolved{addr: "127.0.0.1:" + port}, nil
	case "docker":
		if c, ok := dockerCache.Load(r.Target); ok {
			ca := c.(cachedAddr)
			if time.Since(ca.at) < 5*time.Second {
				return resolved{addr: ca.addr}, ca.err
			}
		}
		addr, err := dockerAddr(r.Target)
		dockerCache.Store(r.Target, cachedAddr{addr, err, time.Now()})
		return resolved{addr: addr}, err
	}
	return resolved{}, fmt.Errorf("unknown source %q", r.Source)
}

// servePort reads PORT from serve's instance file (written with printf %q).
func servePort(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(serveInstancesDir(), name+".env"))
	if err != nil {
		return "", errGone
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PORT="); ok {
			v = strings.Trim(v, `'"`)
			if _, err := strconv.Atoi(v); err == nil {
				return v, nil
			}
		}
	}
	return "", fmt.Errorf("%s has no port yet", name)
}

func serveExists(name string) bool {
	return isFile(filepath.Join(serveInstancesDir(), name+".env"))
}

// dockerAddr finds the host port a container publishes: container or
// container:PORT (the container's port, when it publishes several).
func dockerAddr(target string) (string, error) {
	name, cport, _ := strings.Cut(target, ":")
	args := []string{"port", name}
	if cport != "" {
		args = append(args, cport)
	}
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		if exec.Command("docker", "inspect", "-f", "{{.Name}}", name).Run() != nil {
			return "", errGone
		}
		return "", fmt.Errorf("%s isn't running, or publishes no port", name)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// "5432/tcp -> 0.0.0.0:55432" or (with a port asked) "0.0.0.0:55432"
		if _, after, ok := strings.Cut(line, "-> "); ok {
			line = after
		}
		host, port, err := net.SplitHostPort(strings.TrimSpace(line))
		if err != nil || strings.Contains(host, ":") && host != "::" {
			continue
		}
		return "127.0.0.1:" + port, nil
	}
	return "", fmt.Errorf("%s publishes no port on this Mac (publish one with -p)", name)
}

func dockerExists(name string) bool {
	name, _, _ = strings.Cut(name, ":")
	if _, err := exec.LookPath("docker"); err != nil {
		return false
	}
	return exec.Command("docker", "inspect", "-f", "{{.Name}}", name).Run() == nil
}

// guessSource works out what a target is: a port, a serve instance or a container.
func guessSource(target string) (string, error) {
	t := strings.TrimPrefix(target, ":")
	if p, err := strconv.Atoi(t); err == nil {
		if p < 1 || p > 65535 {
			return "", fmt.Errorf("%s isn't a port", target)
		}
		return "port", nil
	}
	if serveExists(target) {
		return "serve", nil
	}
	if dockerExists(target) {
		return "docker", nil
	}
	return "", fmt.Errorf("%q isn't a serve instance, a Docker container or a :port (say which with --source=serve|docker|port)", target)
}

// --- command line ---------------------------------------------------------------

const proxyUsage = `usage: alm proxy [--source=serve|docker|port] [--http] <target> <hostname>
       alm proxy <target> <hostname>[/path] [--if-header 'NAME: VALUE'] [--if-cookie NAME=VALUE]
       alm proxy ls [--group NAME] [--json] | rm <hostname[/path]|target…> | rm --group NAME
       alm proxy apply <group> [--take=HOSTNAME] < links.json
       alm proxy open <hostname> | url <hostname|target>
       alm proxy setup | status | logs [-f] | restart | stop

  alm proxy prm pr.git                    link pr.git to the serve instance "prm"
  alm proxy --source=docker pg pg.db      a container (container:PORT picks one of its ports)
  alm proxy :5173 app.test                a port
  alm proxy :8080 http://api.test         plain HTTP instead of HTTPS (or --http)

One name can lead to several servers. The first line sets the default, the
others send some requests elsewhere:
  alm proxy web shop.localhost
  alm proxy payments shop.localhost/api/pay
  alm proxy web-b shop.localhost --if-header 'X-Preview: b'
The longest path wins, then a header, then a cookie. Remove one the same way:
alm proxy rm shop.localhost/api/pay

apply makes a group of links exactly the list on stdin, in one step:
  {"links": [{"host": "shop.localhost", "source": "docker", "target": "web:8080"},
             {"host": "shop.localhost", "path": "/api", "source": "port", "target": "4000"}]}
A link can also have "header" or "cookie" ({"name": …, "value": …}).

  --take=HOSTNAME        let the group take over this link from its owner
  --host-header=target   send localhost:PORT upstream instead of the hostname
  -q, --quiet            print only errors

Links are remembered in ~/.config/alm/proxy/routes.json. Each request looks up
where its source is now, so a serve instance restarted on another port, or a
recreated container, keeps working. Names ending in .localhost need no DNS
setup; other endings (.git, .db, .test…) are set up once each, with your password.`

func cmdProxy(args []string) error {
	var pos []string
	o := struct {
		source, hostHeader  string
		http, quiet, follow bool
		json                bool
		header, cookie      string
		group               string
		take                []string
	}{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if name, val, ok := strings.Cut(a, "="); slices.Contains([]string{"--if-header", "--if-cookie", "--group", "--take"}, name) {
			if !ok {
				if i++; i == len(args) {
					return fmt.Errorf("%s needs a value\n\n%s", name, proxyUsage)
				}
				val = args[i]
			}
			if val == "" {
				return fmt.Errorf("%s needs a value\n\n%s", name, proxyUsage)
			}
			switch name {
			case "--if-header":
				o.header = val
			case "--if-cookie":
				o.cookie = val
			case "--group":
				o.group = val
			case "--take":
				o.take = append(o.take, val)
			}
			continue
		}
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(proxyUsage)
			return nil
		case a == "--http":
			o.http = true
		case a == "-q" || a == "--quiet":
			o.quiet = true
		case a == "-f" || a == "--follow":
			o.follow = true
		case a == "--json":
			o.json = true
		case strings.HasPrefix(a, "--source="):
			o.source = strings.TrimPrefix(a, "--source=")
		case (a == "--source" || a == "-s") && i+1 < len(args):
			o.source = args[i+1]
			i++
		case strings.HasPrefix(a, "--host-header="):
			o.hostHeader = strings.TrimPrefix(a, "--host-header=")
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && len(a) > 1 && !isPortArg(a):
			return fmt.Errorf("unknown option %s\n\n%s", a, proxyUsage)
		default:
			pos = append(pos, a)
		}
	}
	if o.source != "" && !slices.Contains([]string{"serve", "docker", "port"}, o.source) {
		return fmt.Errorf("--source is serve, docker or port")
	}
	if o.hostHeader != "" && o.hostHeader != "target" && o.hostHeader != "keep" {
		return fmt.Errorf("--host-header is keep or target")
	}
	sub := "ls"
	if len(pos) > 0 {
		sub = pos[0]
	}
	switch sub {
	case "ls", "list":
	case "rm", "remove", "unlink":
		if o.group != "" && (len(pos) > 1 || o.header+o.cookie != "") {
			return errors.New("remove a group or names, not both at once")
		}
	default:
		if o.group != "" {
			return errors.New("--group goes with ls and rm (alm proxy apply NAME makes a group)")
		}
	}
	if len(o.take) > 0 && sub != "apply" {
		return errors.New("--take goes with apply")
	}
	switch sub {
	case "ls", "list":
		return proxyList(o.json, o.group)
	case "rm", "remove", "unlink":
		if o.group != "" {
			return proxySetGroup(o.group, nil, nil, o.quiet)
		}
		if o.header+o.cookie != "" {
			return proxyRemoveRules(pos[1:], o.header, o.cookie, o.quiet)
		}
		return proxyRemove(pos[1:], o.source, o.quiet)
	case "apply":
		if len(pos) != 2 || o.header+o.cookie+o.source+o.hostHeader != "" || o.http {
			return fmt.Errorf("usage: alm proxy apply <group> [--take=HOSTNAME] < links.json\n\n%s", proxyUsage)
		}
		if isTTY(os.Stdin) {
			return errors.New("apply reads the list of links from stdin: alm proxy apply NAME < links.json")
		}
		return proxyApply(pos[1], os.Stdin, o.take, o.quiet)
	case "open":
		return proxyOpen(pos[1:])
	case "url":
		if len(pos) != 2 {
			return errors.New("usage: alm proxy url <hostname|target>")
		}
		r, err := proxyLookup(pos[1], o.source)
		if err != nil {
			return err
		}
		fmt.Println(r.URL())
		return nil
	case "setup":
		return proxySetup(o.quiet)
	case "status":
		return proxyStatus()
	case "logs":
		return proxyLogs(o.follow)
	case "restart", "start":
		return proxyRestart(o.quiet)
	case "stop":
		return proxyStop()
	case "run":
		return proxyRun()
	case "add":
		pos = pos[1:]
	}
	if len(pos) != 2 {
		return fmt.Errorf("give a target and a hostname\n\n%s", proxyUsage)
	}
	return proxyAdd(pos[0], pos[1], o.source, o.http, o.hostHeader, o.quiet, o.header, o.cookie)
}

func isPortArg(a string) bool {
	_, err := strconv.Atoi(strings.TrimPrefix(a, ":"))
	return strings.HasPrefix(a, ":") && err == nil
}

func proxyAdd(a, b, source string, http bool, hostHeader string, quiet bool, ifHeader, ifCookie string) error {
	// Either order: the hostname is the one that parses as a name with a dot
	// and isn't a known target.
	target, hostArg := a, b
	if _, _, _, err := parseLinkName(b); err != nil {
		if _, _, _, err2 := parseLinkName(a); err2 == nil {
			target, hostArg = b, a
		}
	}
	host, schemeHTTP, cond, err := parseLinkName(hostArg)
	if err == nil {
		err = cond.addFlags(ifHeader, ifCookie)
	}
	if err != nil {
		return err
	}
	if !cond.empty() && http {
		return errors.New("--http belongs on the link itself, not on a rule")
	}
	http = http || schemeHTTP
	if source == "" {
		if source, err = guessSource(target); err != nil {
			return err
		}
	}
	if target, err = checkTarget(source, target); err != nil {
		return err
	}
	if hostHeader == "keep" {
		hostHeader = ""
	}
	if !cond.empty() {
		return proxyAddRule(host, proxyRule{proxyCond: cond, Source: source, Target: target, HostHeader: hostHeader, Added: time.Now().UTC().Truncate(time.Second)}, quiet)
	}
	r := proxyRoute{Host: host, Source: source, Target: target, HTTP: http, HostHeader: hostHeader, Added: time.Now().UTC().Truncate(time.Second)}
	st, err := updateProxyState(func(st *proxyState) error {
		if i := st.find(host); i >= 0 {
			r.keep(st.Routes[i])
			st.Routes[i] = r
		} else {
			st.Routes = append(st.Routes, r)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := proxyEnsure(st, host, quiet); err != nil {
		return err
	}
	if !quiet {
		where := ""
		if res, err := resolveRoute(r); err == nil {
			where = dim(" (now " + res.addr + ")")
		} else {
			where = dim(" (" + describeResolveErr(r, err) + ")")
		}
		fmt.Printf("%s → %s %s%s\n", green(r.URL()), r.Source, r.Target, where)
	}
	return nil
}

func describeResolveErr(r proxyRoute, err error) string {
	if errors.Is(err, errGone) {
		switch r.Source {
		case "serve":
			return "no serve instance named " + r.Target
		case "docker":
			return "no container named " + r.Target
		}
	}
	return err.Error()
}

// proxyLookup finds a route by hostname, or by its target (prm → pr.git).
func proxyLookup(key, source string) (proxyRoute, error) {
	st, err := loadProxyState()
	if err != nil {
		return proxyRoute{}, err
	}
	if h, _, err := parseHost(key); err == nil {
		if i := st.find(h); i >= 0 {
			return st.Routes[i], nil
		}
	}
	for _, r := range st.Routes {
		if (r.Target == key || ":"+r.Target == key) && (source == "" || r.Source == source) {
			return r, nil
		}
	}
	return proxyRoute{}, fmt.Errorf("nothing linked as %s (see: alm proxy ls)", key)
}

func proxyRemove(keys []string, source string, quiet bool) error {
	if len(keys) == 0 {
		return errors.New("usage: alm proxy rm <hostname|target…>")
	}
	var hosts []string
	_, err := updateProxyState(func(st *proxyState) error {
		hosts = st.remove(keys, source, quiet)
		return nil
	})
	if err != nil {
		return err
	}
	if len(hosts) > 0 {
		return hostsFileRemove(hosts)
	}
	return nil
}

// proxyRemoveRules removes the rules with a header or cookie condition.
func proxyRemoveRules(names []string, header, cookie string, quiet bool) error {
	if len(names) == 0 {
		return errors.New("usage: alm proxy rm <hostname>[/path] --if-header 'NAME: VALUE'")
	}
	_, err := updateProxyState(func(st *proxyState) error {
		for _, n := range names {
			host, _, cond, err := parseLinkName(n)
			if err == nil {
				err = cond.addFlags(header, cookie)
			}
			if err != nil {
				return err
			}
			if !st.removeRule(host, cond, quiet) && !quiet {
				fmt.Fprintln(os.Stderr, yellow("no rule "+cond.String()+" on "+host))
			}
		}
		return nil
	})
	return err
}

func (st *proxyState) removeRule(host string, c proxyCond, quiet bool) bool {
	i := st.find(host)
	if i < 0 {
		return false
	}
	j := st.Routes[i].ruleAt(c)
	if j < 0 {
		return false
	}
	st.Routes[i].Rules = slices.Delete(st.Routes[i].Rules, j, j+1)
	if !quiet {
		fmt.Println("removed the rule", host, c)
	}
	return true
}

// remove drops the links and rules matching keys and returns the names that
// were in /etc/hosts.
func (st *proxyState) remove(keys []string, source string, quiet bool) (hosts []string) {
	for _, k := range keys {
		if h, _, c, err := parseLinkName(k); err == nil && !c.empty() {
			if !st.removeRule(h, c, quiet) && !quiet {
				fmt.Fprintln(os.Stderr, yellow("nothing linked as "+k))
			}
			continue
		}
		found := false
		h, _, _ := parseHost(k)
		is := func(s, target string) bool {
			return (target == k || ":"+target == k) && (source == "" || s == source)
		}
		st.Routes = slices.DeleteFunc(st.Routes, func(r proxyRoute) bool {
			hit := r.Host == h || is(r.Source, r.Target)
			if hit {
				found = true
				if !quiet {
					sayLost(r.lostRules(r.Group))
				}
				if r.HostsFile {
					hosts = append(hosts, r.Host)
				}
				if !quiet {
					fmt.Println("unlinked", r.Host)
				}
			}
			return hit
		})
		for i := range st.Routes {
			r := &st.Routes[i]
			r.Rules = slices.DeleteFunc(r.Rules, func(x proxyRule) bool {
				hit := is(x.Source, x.Target)
				if hit {
					found = true
					if !quiet {
						fmt.Println("removed the rule", r.Host, x)
					}
				}
				return hit
			})
		}
		if !found && !quiet && source == "" {
			fmt.Fprintln(os.Stderr, yellow("nothing linked as "+k))
		}
	}
	return hosts
}

func proxyOpen(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: alm proxy open <hostname|target>")
	}
	r, err := proxyLookup(args[0], "")
	if err != nil {
		return err
	}
	return openURL(r.URL())
}

func openURL(u string) error {
	for _, c := range [][]string{{"open", u}, {"xdg-open", u}, {"rundll32", "url.dll,FileProtocolHandler", u}} {
		if _, err := exec.LookPath(c[0]); err == nil {
			return exec.Command(c[0], c[1:]...).Start()
		}
	}
	fmt.Println(u)
	return nil
}

// checked is where a target is now and whether it answers.
type checked struct {
	Status string `json:"status,omitempty"`
	Addr   string `json:"addr,omitempty"`
}

func checkRoute(r proxyRoute) checked {
	res, err := resolveRoute(r)
	if errors.Is(err, errGone) {
		return checked{Status: "gone"}
	}
	if err != nil {
		return checked{Status: "down"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	c, err := dialLocal(ctx, "tcp", res.addr)
	if err != nil {
		return checked{"down", res.addr}
	}
	defer c.Close()
	return checked{"up", c.RemoteAddr().String()}
}

// proxyList prints every link, or with group only that group's links and
// rules. A link of someone else that holds a rule of the group is listed
// without being checked.
func proxyList(asJSON bool, group string) error {
	st, err := loadProxyState()
	if err != nil {
		return err
	}
	used := map[string]linkActivity{}
	if d, err := proxyDir(); err == nil && runningProxy().Used {
		used = readActivity(d)
	}
	type ruleRow struct {
		plainRule
		checked
		linkActivity
	}
	type row struct {
		proxyRoute
		URL string `json:"url"`
		checked
		linkActivity
		Rules []*ruleRow `json:"rules,omitempty"` // in place of proxyRoute's
	}
	rows := []*row{}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8) // a container takes a docker command
	check := func(r proxyRoute, to *checked) {
		wg.Go(func() {
			slots <- struct{}{}
			*to = checkRoute(r)
			<-slots
		})
	}
	grouped := false
	for _, r := range st.Routes {
		rw := &row{proxyRoute: r, URL: r.URL(), linkActivity: used[r.activityKey()]}
		mine := group == "" || r.Group == group
		if mine {
			check(r, &rw.checked)
		}
		for _, x := range r.Rules {
			if group == "" || x.Group == group {
				rr := &ruleRow{plainRule: plainRule(x), linkActivity: used[activityKey(r.Host, x.String(), x.Source, x.Target)]}
				check(proxyRoute{Source: x.Source, Target: x.Target}, &rr.checked)
				rw.Rules = append(rw.Rules, rr)
			}
			grouped = grouped || x.Group != ""
		}
		if mine || len(rw.Rules) > 0 {
			rows = append(rows, rw)
		}
		grouped = grouped || r.Group != ""
	}
	wg.Wait()
	if asJSON {
		b, err := json.MarshalIndent(rows, "", "  ")
		fmt.Println(string(b))
		return err
	}
	if len(rows) == 0 {
		if group != "" {
			fmt.Println(dim("nothing in the group " + group))
		} else {
			fmt.Println(dim("nothing linked yet: alm proxy <serve name|container|:port> <hostname>"))
		}
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	now := time.Now()
	line := func(name, source, target, group string, c checked, a linkActivity) {
		st := orDash(c.Status)
		switch c.Status {
		case "up":
			st = green(st)
		case "down":
			st = yellow(st)
		case "gone":
			st = red(st)
		}
		if grouped {
			source = orDash(group) + "\t" + source
		}
		if len(used) > 0 {
			st = a.used(now) + "\t" + st
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", name, source, target, orDash(c.Addr), st)
	}
	head := "URL\tSOURCE\tTARGET\tNOW\tSTATUS"
	if grouped {
		head = strings.Replace(head, "SOURCE", "GROUP\tSOURCE", 1)
	}
	if len(used) > 0 {
		head = strings.Replace(head, "STATUS", "USED\tSTATUS", 1)
	}
	fmt.Fprintln(w, head)
	for _, r := range rows {
		line(r.URL, r.Source, r.Target, r.Group, r.checked, r.linkActivity)
		for _, x := range r.Rules {
			line("  ↳ "+x.String(), x.Source, x.Target, x.Group, x.checked, x.linkActivity)
		}
	}
	w.Flush()
	if !proxyServing() {
		fmt.Fprintln(os.Stderr, yellow("\nthe proxy isn't running: alm proxy restart"))
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// proxyServing reports whether something answers on the HTTPS port.
func proxyServing() bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(proxyHTTPSPort()), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// completeProxy lists subcommands, serve instances and linked names after
// `alm proxy`, and linked names after rm/open/url.
func completeProxy(prev []string, emit func(name, desc string)) {
	sub := ""
	if len(prev) > 0 {
		sub = prev[0]
	}
	st, _ := loadProxyState()
	hosts := func() {
		if st == nil {
			return
		}
		for _, r := range st.Routes {
			emit(r.Host, r.Source+" "+r.Target)
			for _, x := range r.Rules {
				if sub != "open" && sub != "url" && x.Header == nil && x.Cookie == nil {
					emit(r.Host+x.Path, x.Source+" "+x.Target)
				}
			}
		}
	}
	switch sub {
	case "rm", "remove", "unlink", "open", "url":
		hosts()
		return
	case "", "add":
	default:
		if !strings.HasPrefix(sub, "-") {
			return // after a target, the hostname is new
		}
	}
	for _, c := range [][2]string{{"ls", "List links"}, {"rm", "Unlink a name"}, {"apply", "Set a group of links in one step"}, {"open", "Open a name in the browser"}, {"url", "Print a link's URL"}, {"setup", "Trust the certificate, set up DNS, start at login"}, {"status", "Is the proxy running"}, {"logs", "Show the proxy's log"}, {"restart", "Restart the proxy"}, {"stop", "Stop the proxy"}} {
		emit(c[0], c[1])
	}
	if es, err := os.ReadDir(serveInstancesDir()); err == nil {
		for _, e := range es {
			if n, ok := strings.CutSuffix(e.Name(), ".env"); ok {
				emit(n, "serve instance")
			}
		}
	}
}
