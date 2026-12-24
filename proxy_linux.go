package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Linux: certificates go in the system store, every name goes in /etc/hosts,
// the proxy runs as a systemd user service, and binding 80/443 needs
// cap_net_bind_service on the alm binary (set by alm proxy setup).

func caTrusted(certFile string) bool {
	return isFile("/usr/local/share/ca-certificates/alm-proxy.crt")
}

func trustCA(certFile string) error {
	return runAsAdmin(fmt.Sprintf("cp %s /usr/local/share/ca-certificates/alm-proxy.crt && update-ca-certificates", posixQuote(certFile)), "")
}

func dnsManaged(string) bool { return false }

func setupDNS(tlds ...string) error {
	return fmt.Errorf("on Linux each name goes in /etc/hosts; this one wasn't added")
}

const hostsMark = "# alm proxy"

func hostsFileAdd(host string) error {
	b, _ := os.ReadFile("/etc/hosts")
	line := "127.0.0.1 " + host + " " + hostsMark
	if strings.Contains(string(b), line) {
		return nil
	}
	return runAsAdmin(fmt.Sprintf("printf '%%s\\n' %s >> /etc/hosts", posixQuote(line)), "")
}

func hostsFileRemove(hosts []string) error {
	for _, h := range hosts {
		line := "127.0.0.1 " + h + " " + hostsMark
		if err := runAsAdmin(fmt.Sprintf("sed -i %s /etc/hosts", posixQuote("\\|^"+line+"$|d")), ""); err != nil {
			return err
		}
	}
	return nil
}

func runAsAdmin(script, _ string) error {
	if os.Geteuid() == 0 {
		return exec.Command("/bin/sh", "-c", script).Run()
	}
	cmd := exec.Command("sudo", "/bin/sh", "-c", script)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func unitPath() string {
	return filepath.Join(os.Getenv("HOME"), ".config/systemd/user/alm-proxy.service")
}

func serviceStart() error {
	exe := serviceExe()
	_ = runAsAdmin("setcap cap_net_bind_service=+ep "+posixQuote(exe), "")
	unit := fmt.Sprintf("[Unit]\nDescription=alm proxy\n\n[Service]\nExecStart=%s proxy run\nEnvironment=PATH=%s\nRestart=always\n\n[Install]\nWantedBy=default.target\n", exe, os.Getenv("PATH"))
	if err := os.MkdirAll(filepath.Dir(unitPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath(), []byte(unit), 0o644); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", "alm-proxy").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl: %s", strings.TrimSpace(string(out)))
	}
	return exec.Command("systemctl", "--user", "restart", "alm-proxy").Run()
}

func serviceStop() error {
	return exec.Command("systemctl", "--user", "stop", "alm-proxy").Run()
}

func serviceInfo() string { return "(systemd user service alm-proxy)" }

// canServe reports whether the program at exe may listen on the proxy's ports.
// An upgrade replaces the file, and with it the permission serviceStart gave.
func canServe(exe string) error {
	port := min(proxyHTTPSPort(), proxyHTTPPort())
	first := 1024
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start"); err == nil {
		first, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if port >= first || os.Geteuid() == 0 {
		return nil
	}
	if n, err := syscall.Getxattr(exe, "security.capability", nil); err == nil && n > 0 {
		return nil
	}
	return fmt.Errorf("the new file isn't allowed to use port %d yet (alm proxy restart sets that up)", port)
}
