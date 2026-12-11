//go:build !linux && !darwin && !freebsd && !windows

package main

// Disk space and memory aren't known here (the browser wallet, which never
// shows them).
func diskSpace(string) (free, total uint64, ok bool) { return 0, 0, false }
func sysMemory() (avail, total uint64, ok bool)      { return 0, 0, false }
