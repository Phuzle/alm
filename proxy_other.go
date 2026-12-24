//go:build !darwin && !linux

package main

import "errors"

var errProxyOS = errors.New("alm proxy setup isn't supported on this system yet (alm proxy run works in the foreground)")

func caTrusted(string) bool          { return false }
func trustCA(string) error           { return errProxyOS }
func dnsManaged(string) bool         { return false }
func setupDNS(...string) error       { return errProxyOS }
func hostsFileAdd(string) error      { return errProxyOS }
func hostsFileRemove([]string) error { return errProxyOS }
func serviceStart() error            { return errProxyOS }
func serviceStop() error             { return errProxyOS }
func serviceInfo() string            { return "(not supported here)" }

func canServe(string) error { return nil }
