//go:build !darwin && !linux

package main

const pluginServicesWork = false

func pluginServiceStart(plugin, service, log string) error { return nil }
func pluginServiceRemove(plugin, service string)           {}
