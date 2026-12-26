package app

import (
	"syscall"
	"unsafe"
)

var getDiskFreeSpace = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func diskCapacity(path string) capacity {
	buffer, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return capacity{Present: true}
	}
	var free, total uint64
	result, _, _ := getDiskFreeSpace.Call(
		uintptr(unsafe.Pointer(buffer)),
		uintptr(unsafe.Pointer(&free)),
		uintptr(unsafe.Pointer(&total)),
		0,
	)
	if result == 0 {
		return capacity{Present: true}
	}
	return capacity{Total: total, Free: free, Present: true}
}
