package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const pluginServicesWork = true

func pluginUnit(plugin, service string) (unit, file string) {
	unit = "alm-plugin-" + plugin + "-" + service + ".service"
	return unit, filepath.Join(os.Getenv("HOME"), ".config/systemd/user", unit)
}

func pluginServiceStart(plugin, service, log string) error {
	unit, file := pluginUnit(plugin, service)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, []byte(pluginUnitText(serviceExe(), plugin, service, log)), 0o644); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	for _, args := range [][]string{{"enable", unit}, {"restart", unit}} {
		if out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl: %s", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func pluginUnitText(exe, plugin, service, log string) string {
	quote := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(s) + `"`
	}
	var env strings.Builder
	for _, k := range []string{"PATH", "ALM_FILE", "XDG_CONFIG_HOME", "DOCKER_HOST"} {
		if v := os.Getenv(k); v != "" {
			env.WriteString("Environment=" + quote(k+"="+v) + "\n")
		}
	}
	log = strings.ReplaceAll(log, "%", "%%")
	return fmt.Sprintf("[Unit]\nDescription=alm plugin %s: %s\n\n[Service]\nExecStart=%s plugins service %s %s\n%sRestart=always\nRestartSec=5\nStandardOutput=append:%s\nStandardError=append:%s\n\n[Install]\nWantedBy=default.target\n",
		plugin, service, quote(exe), plugin, service, env.String(), log, log)
}

func pluginServiceRemove(plugin, service string) {
	unit, file := pluginUnit(plugin, service)
	_ = exec.Command("systemctl", "--user", "disable", "--now", unit).Run()
	_ = os.Remove(file)
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
}
