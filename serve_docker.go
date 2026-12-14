package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// prepareCompose writes the instance's compose file: the project's own,
// resolved by `docker compose config`, with every published port moved to a
// free one (the main service's first port to the instance's port), bound to
// 127.0.0.1. Two copies of one project, or two projects that both publish
// 5432, then never fight over a port.
func prepareCompose(s *serveInst) (string, error) {
	c := exec.Command("docker", "compose", "-f", composeFile(s.Dir), "config", "--format", "json")
	c.Dir = s.Dir
	out, err := c.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("docker compose config failed: %s", orDash(msg))
	}
	var cfg map[string]any
	if err := json.Unmarshal(out, &cfg); err != nil {
		return "", err
	}
	services, _ := cfg["services"].(map[string]any)
	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)
	sort.SliceStable(names, func(i, j int) bool {
		return composeRank(names[i], services[names[i]]) < composeRank(names[j], services[names[j]])
	})

	taken := map[int]bool{s.port(): true}
	next := func() int {
		p := freePortFrom(s.port()+1, taken)
		taken[p] = true
		return p
	}
	var extra []string
	first := true
	for _, n := range names {
		svc, _ := services[n].(map[string]any)
		ports, _ := svc["ports"].([]any)
		for _, pv := range ports {
			p, _ := pv.(map[string]any)
			if p == nil {
				continue
			}
			target := fmt.Sprint(p["target"])
			var host int
			if first {
				host, first = s.port(), false
			} else {
				host = next()
			}
			p["published"] = strconv.Itoa(host)
			p["host_ip"] = "127.0.0.1"
			extra = append(extra, fmt.Sprintf("%s:%s=%d", n, target, host))
		}
	}
	if first {
		return "", fmt.Errorf("no service in %s publishes a port", composeFile(s.Dir))
	}
	delete(cfg, "name")
	b, _ := json.MarshalIndent(cfg, "", "  ")
	dir := filepath.Join(serveDir(), "compose")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f := filepath.Join(dir, s.Name+".json")
	if err := os.WriteFile(f, b, 0o600); err != nil {
		return "", err
	}
	s.Extra = strings.Join(extra, ",")
	return f, nil
}

// composeRank orders services so the app comes first: one named like an
// app, then one built from this repo, then the rest.
func composeRank(name string, v any) int {
	svc, _ := v.(map[string]any)
	if ports, _ := svc["ports"].([]any); len(ports) == 0 {
		return 9
	}
	switch strings.ToLower(name) {
	case "app", "web", "frontend", "server", "api", "site", "ui":
		return 0
	}
	if _, ok := svc["build"]; ok {
		return 1
	}
	return 2
}

// dockerCleanup removes what a docker, compose or sandbox instance leaves.
func dockerCleanup(s *serveInst) {
	if !have("docker") {
		return
	}
	switch {
	case s.Mode == "compose":
		f := filepath.Join(serveDir(), "compose", s.Name+".json")
		if isFile(f) {
			exec.Command("docker", "compose", "-p", s.docker(), "-f", f, "down", "--remove-orphans").Run()
		}
	case s.Mode == "docker" || s.Sandbox == "1":
		exec.Command("docker", "rm", "-f", s.docker()).Run()
	}
}

// sandboxWrap turns cmd into a docker run of the image that has its tools,
// with only the checkout mounted and only the port published.
func sandboxWrap(s *serveInst, cmd, install string) (string, error) {
	img := sandboxImage(cmd)
	if install != "" {
		if i := sandboxImage(install); i != "" {
			img = i
		}
	}
	if img == "" {
		return "", fmt.Errorf("--sandbox doesn't know an image for %q", runtimeOf(cmd))
	}
	inner := cmd
	if install != "" {
		inner = install + " && " + cmd
	}
	return fmt.Sprintf(`docker rm -f "$SERVE_DOCKER" >/dev/null 2>&1; exec docker run --rm --init --name "$SERVE_DOCKER" --env-file "$SERVE_ENV_FILE" -e PORT=$PORT -e HOST=0.0.0.0 -e BUNDLE_PATH=vendor/bundle -v %s:/app -w /app -p 127.0.0.1:$PORT:$PORT %s sh -c %s`,
		shellQuote(s.Dir), img, shellQuote(inner)), nil
}
