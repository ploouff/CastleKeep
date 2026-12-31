//go:build windows

package health

import (
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpace = kernel32.NewProc("GetDiskFreeSpaceExW")
	getMemoryStatus  = kernel32.NewProc("GlobalMemoryStatusEx")
)

// DiskSpace is how much of the disk holding path is free (for this program's
// user) and its size, in bytes.
func DiskSpace(path string) (free, total uint64, ok bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	var avail, size, allFree uint64
	r, _, _ := getDiskFreeSpace.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&allFree)))
	return avail, size, r != 0
}

type memoryStatusEx struct {
	Length, MemoryLoad                       uint32
	TotalPhys, AvailPhys                     uint64
	TotalPageFile, AvailPageFile             uint64
	TotalVirtual, AvailVirtual, AvailExtVirt uint64
}

// SysMemory is the memory available on the computer and its total, in bytes.
func SysMemory() (avail, total uint64, ok bool) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := getMemoryStatus.Call(uintptr(unsafe.Pointer(&m)))
	return m.AvailPhys, m.TotalPhys, r != 0
}
