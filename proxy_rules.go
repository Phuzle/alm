package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A rule sends some of a link's requests to another target, chosen by path,
// header or cookie. A group is a set of links and rules that `alm proxy apply`
// changes in one step.

type proxyMatch struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// proxyCond says which requests a rule is for. All that is set must match.
type proxyCond struct {
	Path   string      `json:"path,omitempty"` // /api covers /api and /api/x
	Header *proxyMatch `json:"header,omitempty"`
	Cookie *proxyMatch `json:"cookie,omitempty"`
}

type proxyRule struct {
	proxyCond
	Source     string    `json:"source"`
	Target     string    `json:"target"`
	HostHeader string    `json:"hostHeader,omitempty"`
	Group      string    `json:"group,omitempty"`
	Added      time.Time `json:"added"`

	extra map[string]json.RawMessage // see proxyRoute
}

type plainRule proxyRule // without the methods below

func (r *proxyRule) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*plainRule)(r)); err != nil {
		return err
	}
	var err error
	r.extra, err = unknownFields(b, []string{"path", "header", "cookie", "source", "target", "hostHeader", "group", "added"})
	return err
}

func (r proxyRule) MarshalJSON() ([]byte, error) { return withFields(plainRule(r), r.extra) }

func (c proxyCond) empty() bool { return c.Path == "" && c.Header == nil && c.Cookie == nil }

func (c proxyCond) String() string {
	var out []string
	if c.Path != "" {
		out = append(out, c.Path)
	}
	if c.Header != nil {
		out = append(out, c.Header.Name+": "+c.Header.Value)
	}
	if c.Cookie != nil {
		out = append(out, "cookie "+c.Cookie.Name+"="+c.Cookie.Value)
	}
	return strings.Join(out, " + ")
}

func (m *proxyMatch) same(o *proxyMatch) bool {
	return m == o || (m != nil && o != nil && *m == *o)
}

func (c proxyCond) same(o proxyCond) bool {
	return c.Path == o.Path && c.Header.same(o.Header) && c.Cookie.same(o.Cookie)
}

// ties reports whether one request could match both, with neither ahead.
func (c proxyCond) ties(o proxyCond) bool {
	apart := func(a, b *proxyMatch) bool { return a != nil && b != nil && a.Name == b.Name && a.Value != b.Value }
	return c.Path == o.Path && (c.Header == nil) == (o.Header == nil) && (c.Cookie == nil) == (o.Cookie == nil) &&
		!apart(c.Header, o.Header) && !apart(c.Cookie, o.Cookie)
}

// before orders rules: the longest path, then one with a header, then one with
// a cookie.
func (c proxyCond) before(o proxyCond) int {
	has := func(m *proxyMatch) int {
		if m != nil {
			return 1
		}
		return 0
	}
	if d := len(o.Path) - len(c.Path); d != 0 {
		return d
	}
	if d := has(o.Header) - has(c.Header); d != 0 {
		return d
	}
	if d := has(o.Cookie) - has(c.Cookie); d != 0 {
		return d
	}
	return strings.Compare(c.String(), o.String())
}

// miss is the first condition the request doesn't meet: path, header or
// cookie, or "" when the rule matches.
func (c proxyCond) miss(r *http.Request) string {
	if c.Path != "" && r.URL.Path != c.Path && !strings.HasPrefix(r.URL.Path, c.Path+"/") {
		return "path"
	}
	if c.Header != nil && !slices.Contains(r.Header.Values(c.Header.Name), c.Header.Value) {
		return "header"
	}
	if c.Cookie != nil && !slices.ContainsFunc(r.CookiesNamed(c.Cookie.Name), func(k *http.Cookie) bool { return k.Value == c.Cookie.Value }) {
		return "cookie"
	}
	return ""
}

// check validates a condition and puts it in its one stored form.
func (c *proxyCond) check() error {
	if c.Path != "" {
		p, err := url.PathUnescape(c.Path)
		if err != nil || !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?#") {
			return fmt.Errorf("%q isn't a path like /api", c.Path)
		}
		if p = strings.TrimSuffix(p, "/"); p != "" && path.Clean(p) != p {
			return fmt.Errorf("%q isn't a path like /api", c.Path)
		}
		c.Path = p
	}
	if c.Header != nil {
		h := proxyMatch{http.CanonicalHeaderKey(strings.TrimSpace(c.Header.Name)), strings.TrimSpace(c.Header.Value)}
		if !tokenRe.MatchString(h.Name) || h.Value == "" || strings.ContainsAny(h.Value, "\r\n") {
			return errors.New("a header rule is NAME: VALUE")
		}
		if h.Name == "Host" || h.Name == "Cookie" {
			return fmt.Errorf("a rule can't match the %s header", h.Name)
		}
		c.Header = &h
	}
	if c.Cookie != nil {
		k := *c.Cookie
		if !tokenRe.MatchString(k.Name) || k.Value == "" || strings.ContainsAny(k.Value, "\r\n;") {
			return errors.New("a cookie rule is NAME=VALUE")
		}
		c.Cookie = &k
	}
	return nil
}

var tokenRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// parseLinkName splits shop.localhost/api into a hostname and a path.
func parseLinkName(s string) (host string, http bool, cond proxyCond, err error) {
	scheme, rest := "", strings.TrimSpace(s)
	if i := strings.Index(rest, "://"); i >= 0 {
		scheme, rest = rest[:i+3], rest[i+3:]
	}
	name, p, found := strings.Cut(rest, "/")
	if host, http, err = parseHost(scheme + name); err != nil {
		return
	}
	if found && p != "" {
		cond.Path = "/" + p
	}
	return host, http, cond, cond.check()
}

// addFlags adds --if-header and --if-cookie to a condition.
func (c *proxyCond) addFlags(header, cookie string) error {
	if header != "" {
		n, v, _ := strings.Cut(header, ":")
		c.Header = &proxyMatch{n, v}
	}
	if cookie != "" {
		n, v, _ := strings.Cut(cookie, "=")
		c.Cookie = &proxyMatch{n, v}
	}
	return c.check()
}

// checkTarget returns a target as it is stored; a port loses its colon.
func checkTarget(source, target string) (string, error) {
	switch source {
	case "port":
		t := strings.TrimPrefix(target, ":")
		if p, err := strconv.Atoi(t); err != nil || p < 1 || p > 65535 {
			return "", fmt.Errorf("%s isn't a port", target)
		}
		return t, nil
	case "serve", "docker":
		if target == "" || strings.HasPrefix(target, "-") {
			return "", fmt.Errorf("%q isn't a target", target)
		}
		return target, nil
	}
	return "", fmt.Errorf("source is serve, docker or port, not %q", source)
}

// winner is the index of the rule that applies to a request, or -1.
func (r proxyRoute) winner(req *http.Request) int {
	best := -1
	for i, x := range r.Rules {
		if x.miss(req) == "" && (best < 0 || x.before(r.Rules[best].proxyCond) < 0) {
			best = i
		}
	}
	return best
}

// pick returns the route for one request: r itself, or r with the target of
// the rule that matches.
func (r proxyRoute) pick(req *http.Request) proxyRoute {
	if i := r.winner(req); i >= 0 {
		best := r.Rules[i]
		r.Source, r.Target, r.HostHeader, r.rule = best.Source, best.Target, best.HostHeader, best.String()
	}
	return r
}

// name is how error pages call the route.
func (r proxyRoute) name() string {
	if r.rule != "" {
		return r.Host + " (" + r.rule + " → " + r.Source + " " + r.Target + ")"
	}
	return r.Host
}

// addVary keeps a browser from reusing one target's response for another.
func (r proxyRoute) addVary(h http.Header) {
	var names []string
	for _, x := range r.Rules {
		if x.Header != nil {
			names = append(names, x.Header.Name)
		}
		if x.Cookie != nil {
			names = append(names, "Cookie")
		}
	}
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		h.Add("Vary", n)
	}
}

// ruleAt finds a rule by its conditions.
func (r *proxyRoute) ruleAt(c proxyCond) int {
	return slices.IndexFunc(r.Rules, func(x proxyRule) bool { return x.same(c) })
}

// setRule adds a rule, or replaces the one with the same conditions.
func (r *proxyRoute) setRule(n proxyRule) error {
	if i := r.ruleAt(n.proxyCond); i >= 0 {
		n.extra = r.Rules[i].extra
		if o := r.Rules[i]; o.Source == n.Source && o.Target == n.Target {
			n.Added = o.Added
		}
		r.Rules[i] = n
		return nil
	}
	for _, x := range r.Rules {
		if x.ties(n.proxyCond) {
			return fmt.Errorf("%s: a request could match both %q and %q, and neither goes first", r.Host, x, n)
		}
	}
	r.Rules = append(r.Rules, n)
	slices.SortFunc(r.Rules, func(a, b proxyRule) int { return a.before(b.proxyCond) })
	return nil
}

func (s *proxyState) hasRules() bool {
	return slices.ContainsFunc(s.Routes, func(r proxyRoute) bool { return len(r.Rules) > 0 })
}

// proxyAddRule is `alm proxy TARGET HOST/PATH`, or with --if-header or
// --if-cookie.
func proxyAddRule(host string, n proxyRule, quiet bool) error {
	change := func(st *proxyState) error {
		n := n
		i := st.find(host)
		if i < 0 {
			return fmt.Errorf("%s isn't linked yet; give it a default first: alm proxy <target> %s", host, host)
		}
		if j := st.Routes[i].ruleAt(n.proxyCond); j >= 0 {
			n.Group = st.Routes[i].Rules[j].Group
		}
		return st.Routes[i].setRule(n)
	}
	st, err := loadProxyState()
	if err == nil {
		err = change(st) // find mistakes before touching the proxy
	}
	if err != nil {
		return err
	}
	if err := ensureProxyRuns(true, quiet); err != nil {
		return err
	}
	if st, err = updateProxyState(change); err != nil {
		return err
	}
	if !quiet {
		fmt.Printf("%s %s → %s %s\n", green(st.Routes[st.find(host)].URL()), n, n.Source, n.Target)
	}
	return nil
}

// ---------------------------------------------------------------- groups --

var groupRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// groupLink is one entry of `alm proxy apply`: a link or, with a condition, a
// rule.
type groupLink struct {
	Host string `json:"host"`
	proxyCond
	Source     string `json:"source"`
	Target     string `json:"target"`
	HTTP       bool   `json:"http"`
	HostHeader string `json:"hostHeader"`
}

func readGroup(r io.Reader) ([]groupLink, error) {
	var in struct {
		Links *[]groupLink `json:"links"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("the list on stdin isn't right: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("the list on stdin has something after it")
	}
	if in.Links == nil { // an empty list removes the group, so it has to be meant
		return nil, errors.New(`the list on stdin has no "links"`)
	}
	links := *in.Links
	for i := range links {
		l := &links[i]
		host, plain, err := parseHost(l.Host)
		if err == nil && strings.Contains(l.Host, "/") {
			err = fmt.Errorf("%q should be only a hostname", l.Host)
		}
		if err == nil {
			l.Host, l.HTTP = host, l.HTTP || plain
			err = l.check()
		}
		if err == nil {
			l.Target, err = checkTarget(l.Source, l.Target)
		}
		if err == nil && l.HostHeader != "" && l.HostHeader != "target" {
			err = errors.New("hostHeader is target, or left out")
		}
		if err == nil && l.HTTP && !l.empty() {
			err = errors.New("http belongs on the link, not on a rule")
		}
		for _, o := range links[:i] {
			if err == nil && o.Host == l.Host && o.same(l.proxyCond) {
				err = errors.New("it's in the list twice")
			}
		}
		if err != nil {
			return nil, fmt.Errorf("link %d (%s): %w", i+1, strings.TrimSpace(l.Host+" "+l.String()), err)
		}
	}
	return links, nil
}

// groupChange is what applying a group did.
type groupChange struct {
	added, changed, removed int
	lost                    []string // rules of others that went with a removed link
	hosts                   []string // removed names that were in /etc/hosts
}

// applyGroup makes the group exactly links. It takes a name from another
// owner only if it is in take.
func (s *proxyState) applyGroup(group string, links []groupLink, take []string) (groupChange, error) {
	var ch groupChange
	for _, t := range take {
		if !slices.ContainsFunc(links, func(l groupLink) bool { return l.Host == t }) {
			return ch, fmt.Errorf("--take=%s: that name isn't in the list", t)
		}
	}
	mine := func(what, host, owner string) error {
		if owner == group || slices.Contains(take, host) {
			return nil
		}
		by := "was made by hand"
		if owner != "" {
			by = "belongs to the group " + owner
		}
		return fmt.Errorf("%s %s (--take=%s to move it to %s)", what, by, host, group)
	}
	wanted := func(host string, c proxyCond) bool {
		return slices.ContainsFunc(links, func(l groupLink) bool { return l.Host == host && l.same(c) })
	}
	for i := range s.Routes {
		r := &s.Routes[i]
		r.Rules = slices.DeleteFunc(r.Rules, func(x proxyRule) bool {
			gone := x.Group == group && !wanted(r.Host, x.proxyCond)
			if gone {
				ch.removed++
			}
			return gone
		})
	}
	s.Routes = slices.DeleteFunc(s.Routes, func(r proxyRoute) bool {
		if r.Group != group || wanted(r.Host, proxyCond{}) {
			return false
		}
		ch.removed++
		ch.lost = append(ch.lost, r.lostRules(group)...)
		if r.HostsFile {
			ch.hosts = append(ch.hosts, r.Host)
		}
		return true
	})
	now := time.Now().UTC().Truncate(time.Second)
	for _, l := range links {
		if !l.empty() {
			continue
		}
		n := proxyRoute{Host: l.Host, Source: l.Source, Target: l.Target, HTTP: l.HTTP, HostHeader: l.HostHeader, Group: group, Added: now}
		i := s.find(l.Host)
		if i < 0 {
			s.Routes = append(s.Routes, n)
			ch.added++
			continue
		}
		o := s.Routes[i]
		if err := mine(l.Host, l.Host, o.Group); err != nil {
			return ch, err
		}
		n.keep(o)
		if o.Source != n.Source || o.Target != n.Target || o.HTTP != n.HTTP || o.HostHeader != n.HostHeader || o.Group != group {
			ch.changed++
		}
		n.Group = group
		s.Routes[i] = n
	}
	for _, l := range links {
		if l.empty() {
			continue
		}
		i := s.find(l.Host)
		if i < 0 {
			return ch, fmt.Errorf("%s %s: nothing is linked as %s, so the rule has no default", l.Host, l, l.Host)
		}
		r := &s.Routes[i]
		n := proxyRule{proxyCond: l.proxyCond, Source: l.Source, Target: l.Target, HostHeader: l.HostHeader, Group: group, Added: now}
		if j := r.ruleAt(l.proxyCond); j >= 0 {
			o := r.Rules[j]
			if err := mine(l.Host+" "+l.String(), l.Host, o.Group); err != nil {
				return ch, err
			}
			if o.Source != n.Source || o.Target != n.Target || o.HostHeader != n.HostHeader || o.Group != group {
				ch.changed++
			}
		} else {
			ch.added++
		}
		if err := r.setRule(n); err != nil {
			return ch, err
		}
	}
	return ch, nil
}

// keep takes over what changing a link's target must not lose.
func (r *proxyRoute) keep(old proxyRoute) {
	r.Added, r.HostsFile, r.Rules, r.Group, r.extra = old.Added, old.HostsFile, old.Rules, old.Group, old.extra
}

// lostRules names the rules that go with this link and aren't group's.
func (r proxyRoute) lostRules(group string) (out []string) {
	for _, x := range r.Rules {
		if x.Group != group {
			by := ""
			if x.Group != "" {
				by = " of the group " + x.Group
			}
			out = append(out, r.Host+" "+x.String()+by)
		}
	}
	return out
}

func sayLost(lost []string) {
	for _, l := range lost {
		fmt.Fprintln(os.Stderr, yellow("also removed the rule "+l))
	}
}

// proxyApply is `alm proxy apply GROUP < links.json`.
func proxyApply(group string, in io.Reader, take []string, quiet bool) error {
	if !groupRe.MatchString(group) {
		return fmt.Errorf("%q isn't a group name (lower-case letters, digits, dots and dashes)", group)
	}
	links, err := readGroup(in)
	if err != nil {
		return err
	}
	for i, t := range take {
		if take[i], _, err = parseHost(t); err != nil {
			return err
		}
	}
	return proxySetGroup(group, links, take, quiet)
}

func proxySetGroup(group string, links []groupLink, take []string, quiet bool) error {
	// Try it on a copy first: mistakes show before a password dialog does, and
	// a cancelled dialog leaves every link as it was.
	st, err := loadProxyState()
	if err != nil {
		return err
	}
	if _, err := st.applyGroup(group, links, take); err != nil {
		return err
	}
	inHosts := map[string]bool{}
	if len(links) > 0 && os.Getenv("ALM_PROXY_NO_SYSTEM") == "" {
		if err := ensureCA(quiet); err != nil {
			return err
		}
		for _, l := range links {
			if l.empty() {
				if inHosts[l.Host], err = ensureName(l.Host, quiet); err != nil {
					return err
				}
			}
		}
		rules := slices.ContainsFunc(links, func(l groupLink) bool { return !l.empty() })
		if err := ensureProxyRuns(rules, quiet); err != nil {
			return err
		}
	}
	var ch groupChange
	_, err = updateProxyState(func(st *proxyState) error {
		if ch, err = st.applyGroup(group, links, take); err != nil {
			return err
		}
		for i := range st.Routes {
			st.Routes[i].HostsFile = st.Routes[i].HostsFile || inHosts[st.Routes[i].Host]
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !quiet {
		sayLost(ch.lost)
		fmt.Printf("%s: %d added, %d changed, %d removed\n", bold(group), ch.added, ch.changed, ch.removed)
	}
	if len(ch.hosts) > 0 {
		return hostsFileRemove(ch.hosts)
	}
	return nil
}

// ------------------------------------------------------ the running proxy --

// proxyInfo is what the background proxy writes when it starts. An upgrade
// doesn't restart it, so it can be older than this alm.
type proxyInfo struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Rules   bool   `json:"rules"`
	Used    bool   `json:"used"` // keeps activity.json
}

func proxyInfoFile(d string) string { return filepath.Join(d, "running.json") }

func writeProxyInfo(d string) (remove func()) {
	b, _ := json.Marshal(proxyInfo{os.Getpid(), getVersion(), true, true})
	_ = replaceFile(proxyInfoFile(d), b, 0o600)
	return func() {
		if i := runningProxy(); i.PID == os.Getpid() { // not the next one's
			os.Remove(proxyInfoFile(d))
		}
	}
}

// runningProxy describes the running proxy; it is empty for alm 0.10 and older.
func runningProxy() (i proxyInfo) {
	d, err := proxyDir()
	if err != nil {
		return i
	}
	b, err := readShared(proxyInfoFile(d))
	if err != nil || json.Unmarshal(b, &i) != nil || !processAlive(i.PID) {
		return proxyInfo{}
	}
	return i
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid) // on Windows this finds only running ones
	return pid > 0 && err == nil && (runtime.GOOS == "windows" || p.Signal(syscall.Signal(0)) == nil)
}

// ensureProxyRuns starts the background proxy if it isn't running, and
// restarts one that is too old for rules when they are needed.
func ensureProxyRuns(rules, quiet bool) error {
	if os.Getenv("ALM_PROXY_NO_SYSTEM") != "" {
		return nil
	}
	if !proxyServing() {
		return proxyRestart(quiet)
	}
	if !rules || runningProxy().Rules {
		return nil
	}
	fmt.Fprintln(os.Stderr, dim("restarting the background proxy: it's from an older alm, which doesn't know rules"))
	if err := proxyRestart(true); err != nil {
		return err
	}
	for range 50 {
		if runningProxy().Rules && proxyServing() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the background proxy is still an older alm, which doesn't know rules (see: alm proxy status)")
}
