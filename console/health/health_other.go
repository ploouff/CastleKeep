//go:build !linux && !darwin && !freebsd && !windows

package health

// Disk space and memory aren't known here (the browser wallet, which never
// shows them).
func DiskSpace(string) (free, total uint64, ok bool) { return 0, 0, false }
func SysMemory() (avail, total uint64, ok bool)      { return 0, 0, false }
