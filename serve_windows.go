//go:build windows

package main

import "errors"

// Background servers need process groups and sessions; on Windows alm serve
// can detect how to run a project (alm serve detect) but not run it yet.
const serveSupported = false

var errServeWindows = errors.New("alm serve can't run servers on Windows yet (alm serve detect works)")

func serveSpawn(dir, cmd string, env []string, log string) (int, error) { return 0, errServeWindows }
func serveExecFG(dir, cmd string, env []string) error                   { return errServeWindows }
func groupAlive(pgid int) bool                                          { return false }
func groupStop(pgid int)                                                {}
func listenPorts(pgid int) []int                                        { return nil }

func shellFor() string { return "sh" }
