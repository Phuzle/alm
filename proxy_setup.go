package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Operating-system parts live in proxy_<os>.go:
//   caTrusted, trustCA, dnsManaged, setupDNS, hostsFileAdd, hostsFileRemove,
//   serviceStart, serviceStop, serviceInfo.

// proxyEnsure makes a new link work: the certificate authority exists and is
// trusted, the name resolves, and the background proxy is running.
func proxyEnsure(st *proxyState, host string, quiet bool) error {
	if os.Getenv("ALM_PROXY_NO_SYSTEM") != "" { // tests: no keychain, DNS or service
		return nil
	}
	if err := ensureCA(quiet); err != nil {
		return err
	}
	if err := ensureDNS(st, host, quiet); err != nil {
		return err
	}
	return ensureProxyRuns(false, quiet)
}

func ensureCA(quiet bool) error {
	_, _, err := loadOrCreateCA()
	if err != nil {
		return err
	}
	certFile, _, _ := caPaths()
	if caTrusted(certFile) {
		return nil
	}
	if !quiet {
		fmt.Fprintln(os.Stderr, dim("trusting alm's local certificate authority, so browsers accept its https certificates (asks for your password once)"))
	}
	if err := trustCA(certFile); err != nil {
		return fmt.Errorf("couldn't trust the certificate (%v); https will show a warning until you run: alm proxy setup", err)
	}
	return nil
}

// ensureDNS points the name at this machine. *.localhost already does. Made-up
// endings (.git, .db, .test) get a resolver for the whole ending, once; names
// under real endings (.com, .dev) go in /etc/hosts one by one.
func ensureDNS(st *proxyState, host string, quiet bool) error {
	inHosts, err := ensureName(host, quiet)
	if i := st.find(host); err != nil || !inHosts || i < 0 || st.Routes[i].HostsFile {
		return err
	}
	_, err = updateProxyState(func(now *proxyState) error {
		if j := now.find(host); j >= 0 {
			now.Routes[j].HostsFile = true
		}
		return nil
	})
	return err
}

// ensureName does the work, and reports whether the name went in /etc/hosts.
func ensureName(host string, quiet bool) (inHosts bool, err error) {
	if strings.HasSuffix(host, ".localhost") {
		return false, nil
	}
	if addrs, err := net.LookupHost(host); err == nil && len(addrs) > 0 && isLocalAddr(addrs[0]) {
		return false, nil
	}
	tld := tldOf(host)
	real, err := isRealTLD(tld)
	if err != nil {
		return false, err
	}
	if real {
		if !quiet {
			fmt.Fprintf(os.Stderr, yellow(".%s is a real domain ending, so %s goes in /etc/hosts and hides the real site on this Mac (asks for your password)\n"), tld, host)
		}
		err := hostsFileAdd(host)
		return err == nil, err
	}
	if dnsManaged(tld) {
		return false, nil
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, dim("setting up .%s names to point at this Mac (asks for your password once for .%s)\n"), tld, tld)
	}
	return false, setupDNS(tld)
}

func isLocalAddr(a string) bool {
	ip := net.ParseIP(a)
	return ip != nil && ip.IsLoopback()
}

// isRealTLD asks the root servers whether an ending exists, so a resolver is
// never put over .com. When it can't tell (offline), it refuses to guess.
func isRealTLD(tld string) (bool, error) {
	if knownFakeTLD[tld] {
		return false, nil
	}
	if knownRealTLD[tld] {
		return true, nil
	}
	_, err := net.LookupNS(tld + ".")
	if err == nil {
		return true, nil
	}
	var de *net.DNSError
	if errors.As(err, &de) && de.IsNotFound {
		return false, nil
	}
	return false, fmt.Errorf("can't check whether .%s is a real domain ending (%v); try again online, or use a name ending in .localhost or .test", tld, err)
}

var knownFakeTLD = map[string]bool{"test": true, "example": true, "invalid": true, "git": true, "db": true, "lan": true, "internal": true, "home": true, "corp": true, "dev-local": true}

var knownRealTLD = map[string]bool{"com": true, "net": true, "org": true, "io": true, "dev": true, "app": true, "co": true, "ai": true, "in": true, "me": true, "sh": true}

const resolverMark = "# alm proxy"

func resolverContent() string {
	return fmt.Sprintf("%s: names in this ending point at this Mac\nnameserver 127.0.0.1\nport %d\n", resolverMark, proxyDNSPort())
}

// serviceExe is the alm the background proxy runs: the stable Homebrew/bin
// path when it is this binary, so upgrades carry over.
func serviceExe() string {
	exe, err := os.Executable()
	if err != nil {
		return "alm"
	}
	real, _ := filepath.EvalSymlinks(exe)
	if p := almPath(); p != "" {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == real {
			return p
		}
	}
	return real
}

func proxyRestart(quiet bool) error {
	if err := ensureCA(quiet); err != nil && !quiet {
		fmt.Fprintln(os.Stderr, yellow(err.Error()))
	}
	if err := serviceStart(); err != nil {
		return err
	}
	for i := 0; i < 50; i++ {
		if proxyServing() {
			if !quiet {
				fmt.Println(green("proxy running") + dim(" (https :"+strconv.Itoa(proxyHTTPSPort())+", http :"+strconv.Itoa(proxyHTTPPort())+")"))
			}
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	d, _ := proxyDir()
	tail, _ := exec.Command("tail", "-n", "5", filepath.Join(d, "proxy.log")).Output()
	return fmt.Errorf("the proxy didn't start; its log says:\n%s", strings.TrimSpace(string(tail)))
}

func proxyStop() error {
	if err := serviceStop(); err != nil {
		return err
	}
	fmt.Println("proxy stopped (it starts again at login, or with: alm proxy restart)")
	return nil
}

func proxySetup(quiet bool) error {
	if err := ensureCA(quiet); err != nil {
		return err
	}
	st, err := loadProxyState()
	if err != nil {
		return err
	}
	// Every new made-up ending in one password dialog; the rest one by one.
	var fresh []string
	seen := map[string]bool{}
	for _, r := range st.Routes {
		t := tldOf(r.Host)
		if strings.HasSuffix(r.Host, ".localhost") || seen[t] || dnsManaged(t) {
			continue
		}
		seen[t] = true
		if real, err := isRealTLD(t); err == nil && !real {
			fresh = append(fresh, t)
		}
	}
	if len(fresh) > 0 {
		if !quiet {
			fmt.Fprintf(os.Stderr, dim("pointing .%s names at this Mac (asks for your password)\n"), strings.Join(fresh, ", ."))
		}
		if err := setupDNS(fresh...); err != nil {
			return err
		}
	}
	for _, r := range st.Routes {
		if err := ensureDNS(st, r.Host, quiet); err != nil {
			fmt.Fprintln(os.Stderr, yellow(r.Host+": "+err.Error()))
		}
	}
	if err := proxyRestart(quiet); err != nil {
		return err
	}
	if !quiet {
		certFile, _, _ := caPaths()
		fmt.Println(dim("Firefox, Node and Bun keep their own trust list. For them: NODE_EXTRA_CA_CERTS=" + certFile))
	}
	return nil
}

var proxyStatusFields = &listSpec{cmd: "proxy status", cols: []listCol{
	{name: "Running", head: "RUNNING"}, {name: "Version", head: "VERSION"}, {name: "Certificate", head: "CERTIFICATE"},
	{name: "Links", head: "LINKS"}, {name: "Log", head: "LOG"},
}}

func proxyStatus(p *parsedArgs) error {
	if p.has("json") || p.has("format") {
		d, _ := proxyDir()
		certFile, _, _ := caPaths()
		st, err := loadProxyState()
		if err != nil {
			return err
		}
		var s struct {
			Running     bool   `json:"running"`
			Version     string `json:"version,omitempty"`
			Certificate bool   `json:"certificate"` // trusted
			Links       int    `json:"links"`
			Log         string `json:"log"`
		}
		s.Running, s.Links, s.Log = proxyServing(), len(st.Routes), filepath.Join(d, "proxy.log")
		if s.Running {
			s.Version = runningProxy().Version
		}
		_, err = os.Stat(certFile)
		s.Certificate = err == nil && caTrusted(certFile)
		it := listItem{vals: map[string]string{"Running": strconv.FormatBool(s.Running), "Version": s.Version,
			"Certificate": strconv.FormatBool(s.Certificate), "Links": strconv.Itoa(s.Links), "Log": s.Log}}
		switch p.get("format") {
		case "":
			return printJSON(s)
		case "table":
			proxyStatusFields.printTable([]listItem{it}, &listOpts{})
			return nil
		}
		return proxyStatusFields.printFormat([]listItem{it}, &listOpts{format: p.get("format")})
	}
	d, _ := proxyDir()
	certFile, _, _ := caPaths()
	yes := func(b bool) string {
		if b {
			return green("yes")
		}
		return red("no")
	}
	fmt.Println("running:     ", yes(proxyServing()), dim(serviceInfo()))
	if proxyServing() {
		v := runningProxy().Version
		switch v {
		case getVersion():
		case "":
			v = yellow("older than 0.11.0") + dim(" (alm proxy restart updates it)")
		default:
			v += dim(" (alm is " + getVersion() + "; it switches when no request is open, or now with: alm proxy restart)")
		}
		fmt.Println("version:     ", v)
	}
	_, err := os.Stat(certFile)
	fmt.Println("certificate: ", yes(err == nil && caTrusted(certFile)), dim(certFile))
	st, _ := loadProxyState()
	tlds := map[string]bool{}
	var list []string
	for _, r := range st.Routes {
		t := tldOf(r.Host)
		if !tlds[t] && !strings.HasSuffix(r.Host, ".localhost") && !r.HostsFile {
			tlds[t] = true
			mark := red("✗")
			if dnsManaged(t) {
				mark = green("✓")
			}
			list = append(list, "."+t+" "+mark)
		}
	}
	if len(list) > 0 {
		fmt.Println("endings:     ", strings.Join(list, "  "))
	}
	fmt.Println("links:       ", len(st.Routes), dim(filepath.Join(d, "routes.json")))
	fmt.Println("log:         ", dim(filepath.Join(d, "proxy.log")))
	return nil
}

func proxyLogs(lines int, follow bool) error {
	d, err := proxyDir()
	if err != nil {
		return err
	}
	args := []string{"-n", strconv.Itoa(lines)}
	if follow {
		args = append(args, "-f")
	}
	cmd := exec.Command("tail", append(args, filepath.Join(d, "proxy.log"))...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
