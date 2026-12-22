//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package importutil

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const uploadDirectorySupported = true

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

// Remove only a direct directory entry relative to the retained parent handle.
// This does not claim that a preceding identity check and unlink are atomic.
func removeUploadDirectory(parent *os.Root, name string) error {
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return unix.Unlinkat(int(dir.Fd()), name, unix.AT_REMOVEDIR)
}
