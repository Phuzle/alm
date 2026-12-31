package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// matchAnswer is what `alm proxy match --json` prints.
type matchAnswer struct {
	URL      string         `json:"url"`
	Host     string         `json:"host"`
	Redirect string         `json:"redirect,omitempty"`
	Link     *matchLink     `json:"link"`
	Rule     *plainRule     `json:"rule"`
	Skipped  []skippedRule  `json:"skipped"`
	Upstream *matchUpstream `json:"upstream"`
	Reason   string         `json:"reason,omitempty"` // no-link | gone | down
	Error    string         `json:"error,omitempty"`
}

type matchLink struct {
	proxyRoute        // without its rules
	URL        string `json:"url"`
}

type skippedRule struct {
	plainRule
	Reason string `json:"reason"` // path | header | cookie | outranked
	Why    string `json:"why"`
}

type matchUpstream struct {
	Source    string `json:"source"`
	Target    string `json:"target"`
	Container string `json:"container,omitempty"`
	Addr      string `json:"addr,omitempty"`
}

// matchRequest makes the request the proxy would get. The scheme is http or
// https.
func matchRequest(raw string, headers, cookies []string) (*http.Request, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	u.Scheme = map[string]string{"http": "http", "ws": "http", "https": "https", "wss": "https"}[strings.ToLower(u.Scheme)]
	if u.Scheme == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%q isn't an address like https://app.localhost/path", raw)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	u.Fragment, u.RawFragment = "", ""
	r := &http.Request{Method: "GET", URL: u, Host: u.Host, Header: http.Header{}}
	for _, h := range headers {
		n, v, ok := strings.Cut(h, ":")
		if n = strings.TrimSpace(n); !ok || !tokenRe.MatchString(n) {
			return nil, fmt.Errorf("--header is 'NAME: VALUE' (got %q)", h)
		}
		if strings.EqualFold(n, "Host") {
			return nil, errors.New("put the hostname in the address, not in --header")
		}
		r.Header.Add(n, strings.TrimSpace(v))
	}
	for _, c := range cookies {
		if n, _, ok := strings.Cut(c, "="); !ok || !tokenRe.MatchString(n) {
			return nil, fmt.Errorf("--cookie is NAME=VALUE (got %q)", c)
		}
		r.Header.Add("Cookie", c)
	}
	return r, nil
}

// whyMissed says in words what miss found.
func (c proxyCond) whyMissed(r *http.Request, miss string) string {
	other := func(what string, vals []string) string {
		if len(vals) == 0 {
			return "no " + what
		}
		return fmt.Sprintf("%s is %q", what, strings.Join(vals, ", "))
	}
	switch miss {
	case "path":
		return "the path isn't in " + c.Path
	case "header":
		return other("header "+c.Header.Name, r.Header.Values(c.Header.Name))
	case "cookie":
		var vals []string
		for _, k := range r.CookiesNamed(c.Cookie.Name) {
			vals = append(vals, k.Value)
		}
		return other("cookie "+c.Cookie.Name, vals)
	}
	return "a more specific rule matched"
}

func (st *proxyState) match(r *http.Request) *matchAnswer {
	a := &matchAnswer{URL: r.URL.String(), Host: linkName(hostOnly(r.Host)), Skipped: []skippedRule{}}
	i := st.find(a.Host)
	if i < 0 {
		a.Reason, a.Error = "no-link", "nothing is linked to "+a.Host
		return a
	}
	rt := st.Routes[i]
	a.Link = &matchLink{proxyRoute: rt, URL: rt.URL()}
	a.Link.Rules = nil
	if r.URL.Scheme == "http" && !rt.HTTP {
		a.Redirect = httpsURL(a.Host, r)
	}
	won := rt.winner(r)
	for j, x := range rt.Rules {
		if j == won {
			w := plainRule(x)
			a.Rule = &w
			continue
		}
		s := skippedRule{plainRule: plainRule(x), Reason: x.miss(r)}
		s.Why = x.whyMissed(r, s.Reason)
		if s.Reason == "" {
			s.Reason = "outranked"
		}
		a.Skipped = append(a.Skipped, s)
	}
	to := rt.pick(r)
	a.Upstream = &matchUpstream{Source: to.Source, Target: to.Target}
	if to.Source == "docker" {
		a.Upstream.Container, _, _ = strings.Cut(to.Target, ":")
	}
	res, err := resolveRoute(to)
	a.Upstream.Addr = res.addr
	if err != nil {
		a.Reason, a.Error = "down", to.name()+": "+err.Error()
		if errors.Is(err, errGone) {
			a.Reason, a.Error = "gone", to.name()+": "+describeResolveErr(to, err)
		}
	}
	return a
}

func proxyMatchCmd(raw string, p *parsedArgs) error {
	r, err := matchRequest(raw, p.opts["header"], p.opts["cookie"])
	if err != nil {
		return err
	}
	st, err := loadProxyState()
	if err != nil {
		return err
	}
	a := st.match(r)
	if p.has("json") {
		e := json.NewEncoder(os.Stdout)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		if err := e.Encode(a); err != nil {
			return err
		}
	} else if a.Link != nil && !p.has("quiet") {
		a.print()
	}
	if a.Error != "" {
		return errors.New(a.Error)
	}
	return nil
}

func (a *matchAnswer) print() {
	line := func(k, v string) { fmt.Printf("%-9s %s\n", k, v) }
	if a.Redirect != "" {
		line("redirect", a.Redirect)
	}
	to := a.Upstream.Source + " " + a.Upstream.Target
	if a.Upstream.Addr != "" {
		to += dim("  (" + a.Upstream.Addr + ")")
	}
	line("goes to", bold(to))
	if a.Rule != nil {
		line("rule", a.Rule.String())
	} else {
		line("rule", "none, the default of "+a.Host)
	}
	for _, s := range a.Skipped {
		line("skipped", s.String()+dim("  ("+s.Why+")"))
	}
}
