package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const launchdLabel = "dev.alm.proxy"

func caTrusted(certFile string) bool {
	return exec.Command("security", "verify-cert", "-q", "-c", certFile, "-p", "ssl").Run() == nil ||
		exec.Command("security", "verify-cert", "-q", "-c", certFile).Run() == nil
}

// trustCA adds the authority to the login keychain as trusted for TLS. macOS
// shows its own password dialog for the trust change.
func trustCA(certFile string) error {
	kc := filepath.Join(os.Getenv("HOME"), "Library/Keychains/login.keychain-db")
	out, err := exec.Command("security", "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", kc, certFile).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

func dnsManaged(tld string) bool {
	b, err := os.ReadFile("/etc/resolver/" + tld)
	return err == nil && string(b) == resolverContent()
}

func setupDNS(tlds ...string) error {
	var cmds []string
	for _, tld := range tlds {
		f := "/etc/resolver/" + tld
		if b, err := os.ReadFile(f); err == nil && !strings.HasPrefix(string(b), resolverMark) {
			return fmt.Errorf("%s already exists and isn't alm's; leaving it alone", f)
		}
		cmds = append(cmds, fmt.Sprintf("printf %%s %s > %s && chmod 644 %s", posixQuote(resolverContent()), posixQuote(f), posixQuote(f)))
	}
	if len(cmds) == 0 {
		return nil
	}
	script := "mkdir -p /etc/resolver && " + strings.Join(cmds, " && ") + " && killall -HUP mDNSResponder 2>/dev/null; true"
	return runAsAdmin(script, fmt.Sprintf("alm proxy wants to point .%s names at this Mac.", strings.Join(tlds, ", .")))
}

const hostsMark = "# alm proxy"

func hostsFileAdd(host string) error {
	b, _ := os.ReadFile("/etc/hosts")
	if strings.Contains(string(b), "127.0.0.1 "+host+" "+hostsMark) {
		return nil
	}
	line := fmt.Sprintf("127.0.0.1 %s %s", host, hostsMark)
	script := fmt.Sprintf("printf '%%s\\n' %s >> /etc/hosts && dscacheutil -flushcache; killall -HUP mDNSResponder 2>/dev/null; true", posixQuote(line))
	return runAsAdmin(script, fmt.Sprintf("alm proxy wants to point %s at this Mac in /etc/hosts.", host))
}

func hostsFileRemove(hosts []string) error {
	b, _ := os.ReadFile("/etc/hosts")
	var keep []string
	changed := false
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		drop := false
		for _, h := range hosts {
			if line == "127.0.0.1 "+h+" "+hostsMark {
				drop = true
			}
		}
		if drop {
			changed = true
			continue
		}
		keep = append(keep, line)
	}
	if !changed {
		return nil
	}
	tmp, err := os.CreateTemp("", "alm-hosts-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(strings.Join(keep, "\n") + "\n")
	tmp.Close()
	script := fmt.Sprintf("cat %s > /etc/hosts && dscacheutil -flushcache; killall -HUP mDNSResponder 2>/dev/null; true", posixQuote(tmp.Name()))
	return runAsAdmin(script, "alm proxy wants to remove "+strings.Join(hosts, ", ")+" from /etc/hosts.")
}

// runAsAdmin runs a root shell command: directly when already root, through
// macOS's password dialog when there's a screen (works from Siri too), or
// through sudo in a terminal.
func runAsAdmin(script, reason string) error {
	if os.Geteuid() == 0 {
		return exec.Command("/bin/sh", "-c", script).Run()
	}
	as := fmt.Sprintf("do shell script %s with prompt %s with administrator privileges", appleString(script), appleString(reason))
	out, err := exec.Command("osascript", "-e", as).CombinedOutput()
	if err == nil {
		return nil
	}
	if strings.Contains(string(out), "-128") {
		return errors.New("cancelled at the password dialog")
	}
	if isTTY(os.Stdin) {
		cmd := exec.Command("sudo", "/bin/sh", "-c", script)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	return fmt.Errorf("needs your password: %s", strings.TrimSpace(string(out)))
}

func appleString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func plistPath() string {
	return filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents", launchdLabel+".plist")
}

func serviceStart() error {
	d, err := proxyDir()
	if err != nil {
		return err
	}
	return agentStart(launchdLabel, plistPath(), []string{"proxy", "run"}, filepath.Join(d, "proxy.log"),
		"ALM_FILE", "XDG_CONFIG_HOME", "ALM_PROXY_DIR", "ALM_PROXY_HTTPS_PORT", "ALM_PROXY_HTTP_PORT", "ALM_PROXY_DNS_PORT", "DOCKER_HOST")
}

// agentStart (re)starts a login service that runs `alm ARGS…` and keeps it
// running. It passes on PATH and those of keep that are set.
func agentStart(label, plistFile string, args []string, log string, keep ...string) error {
	var envXML, argXML strings.Builder
	for _, k := range append([]string{"PATH"}, keep...) {
		if v := os.Getenv(k); v != "" {
			fmt.Fprintf(&envXML, "\t\t<key>%s</key><string>%s</string>\n", xmlEscape(k), xmlEscape(v))
		}
	}
	for _, a := range append([]string{serviceExe()}, args...) {
		fmt.Fprintf(&argXML, "<string>%s</string>", xmlEscape(a))
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array>%s</array>
	<key>EnvironmentVariables</key>
	<dict>
%s	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>5</integer>
	<key>StandardOutPath</key><string>%s</string>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, xmlEscape(label), argXML.String(), envXML.String(), xmlEscape(log), xmlEscape(log))
	if err := os.MkdirAll(filepath.Dir(plistFile), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plistFile, []byte(plist), 0o644); err != nil {
		return err
	}
	return agentLoad(label, plistFile)
}

func launchdDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// agentLoad starts the service, after stopping the one that runs.
func agentLoad(label, plistFile string) error {
	if err := agentStop(label); err != nil {
		return err
	}
	out, err := exec.Command("launchctl", "bootstrap", launchdDomain(), plistFile).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// agentStop stops the service and waits until it's gone. bootout returns before
// that, and until then launchd refuses to start it again (error 5). launchd
// itself kills a service that takes too long to stop.
func agentStop(label string) error {
	service := launchdDomain() + "/" + label
	_ = exec.Command("launchctl", "bootout", service).Run()
	for end := time.Now().Add(30 * time.Second); exec.Command("launchctl", "print", service).Run() == nil; {
		if time.Now().After(end) {
			return fmt.Errorf("%s is still stopping; try again in a moment", label)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

func serviceStop() error { return agentStop(launchdLabel) }

func serviceInfo() string {
	if isFile(plistPath()) {
		return "(starts at login: " + plistPath() + ")"
	}
	return "(not set up: alm proxy setup)"
}

func canServe(string) error { return nil }
