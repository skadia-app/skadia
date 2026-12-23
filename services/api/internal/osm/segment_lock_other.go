//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !solaris

package osm

import "os"

// Without flock(2) segments are changed without a lock.
func openSegmentLock(string) (*os.File, error) { return nil, errSegmentLockUnsupported }

func tryLockSegment(*os.File) (bool, error) { return false, errSegmentLockUnsupported }
