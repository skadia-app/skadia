//go:build linux

package tasks

import "syscall"

// statfsUnit returns the unit of the block counts of fs: the fragment size,
// or the block size on file systems that report no fragment size.
func statfsUnit(fs *syscall.Statfs_t) uint64 {
	//nolint:unconvert // field widths differ per platform
	if unit := uint64(fs.Frsize); unit != 0 {
		return unit
	}
	//nolint:unconvert // field widths differ per platform
	return uint64(fs.Bsize)
}
