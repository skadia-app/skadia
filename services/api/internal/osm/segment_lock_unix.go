//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package osm

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// openSegmentLock opens the lock file at path, creating it. It opens it for
// writing, which an exclusive lock on NFS needs, and only for reading when
// writing is not allowed, as for the lock file of another user (flock(2)
// needs no more on local file systems; on NFS such a file then has no lock,
// see segmentLockUnsupported). A symbolic link there is refused.
func openSegmentLock(path string) (*os.File, error) {
	const flags = unix.O_CREAT | unix.O_CLOEXEC | unix.O_NOFOLLOW
	fd, err := unix.Open(path, unix.O_RDWR|flags, 0o644)
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS) {
		fd, err = unix.Open(path, unix.O_RDONLY|flags, 0o644)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s: not a regular file", path)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// tryLockSegment takes the exclusive lock of f without waiting and reports
// whether it got it.
func tryLockSegment(f *os.File) (bool, error) {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EWOULDBLOCK):
			return false, nil
		case segmentLockUnsupported(err):
			return false, fmt.Errorf("%w: %w", errSegmentLockUnsupported, err)
		default:
			return false, err
		}
	}
}

// segmentLockUnsupported reports whether err of flock(2) means that the file
// system cannot lock the file: no lock manager or no support (ENOLCK,
// EOPNOTSUPP, ENOSYS), or NFS with a file only open for reading (EBADF).
func segmentLockUnsupported(err error) bool {
	return errors.Is(err, unix.ENOLCK) || errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EBADF)
}
