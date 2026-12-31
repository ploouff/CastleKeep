//go:build linux || darwin || freebsd

package health

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// DiskSpace is how much of the disk holding path is free (for this program's
// user) and its size, in bytes.
func DiskSpace(path string) (free, total uint64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize), true
}

// SysMemory is the memory available on the computer and its total, in bytes
// (Linux; elsewhere not known).
func SysMemory() (avail, total uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		k, v, _ := strings.Cut(s.Text(), ":")
		n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
		if err != nil {
			continue
		}
		switch k {
		case "MemTotal":
			total = n * 1024
		case "MemAvailable":
			avail = n * 1024
		}
	}
	return avail, total, total > 0
}
