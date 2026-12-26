//go:build linux || darwin

package app

import "syscall"

func diskCapacity(path string) capacity {
	var stat syscall.Statfs_t
	if syscall.Statfs(path, &stat) != nil {
		return capacity{Present: true}
	}
	return capacity{
		Total:   uint64(stat.Blocks) * uint64(stat.Bsize),
		Free:    uint64(stat.Bavail) * uint64(stat.Bsize),
		Present: true,
	}
}
