//go:build !linux

package tasks

import "syscall"

// statfsUnit returns the unit of the block counts of fs: the block size,
// which is the fragment size on systems whose statfs has no separate one.
func statfsUnit(fs *syscall.Statfs_t) uint64 {
	//nolint:unconvert // field widths differ per platform
	return uint64(fs.Bsize)
}
