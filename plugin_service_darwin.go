package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

const pluginServicesWork = true

func pluginAgent(plugin, service string) (label, plist string) {
	label = "dev.alm.plugin." + plugin + "." + service
	return label, filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents", label+".plist")
}

func pluginServiceStart(plugin, service, log string) error {
	label, plist := pluginAgent(plugin, service)
	return agentStart(label, plist, []string{"plugins", "service", plugin, service}, log, "ALM_FILE", "XDG_CONFIG_HOME", "DOCKER_HOST")
}

func pluginServiceRemove(plugin, service string) {
	label, plist := pluginAgent(plugin, service)
	_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run()
	_ = os.Remove(plist)
}
