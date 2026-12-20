//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package importutil

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Bind the marker to the private directory inode, account and basename.
func uploadIdentity(info os.FileInfo, name string) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0077 != 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d", name, st.Ino)
}
func lockUpload(dir *os.File) error {
	return uploadLockError(unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB))
}

func uploadLockError(err error) error {
	if err != nil {
		if err == unix.EWOULDBLOCK {
			return ErrUploadDirBusy
		}
		return ErrImportLockUnavailable
	}
	return nil
}
