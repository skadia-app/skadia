package osm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Several writers may change the segment of a tile at the same time: the
// geodata jobs (which exclude each other through their resource class), the
// brouter-segments command, which works without the database, and
// scripts/brouter-build-segments.sh, which takes the same lock with flock(1)
// to move a segment into place. Every change of a segment file (install, set
// aside, remove) takes the lock of its tile, so that one writer's check and
// its change are not split by another writer. Downloads and builds run
// outside the lock; before their file is installed, the writer checks under
// the lock that the segment is still the one it decided on. A removal of a
// cell that needs no segment removes whatever is there.
//
// The lock is flock(2) on the hidden file .<tile>.rd5.lock beside the
// segment. The kernel releases it when the process ends, also when it is
// killed, so a stopped writer never blocks a later one. Lock files stay:
// removing one while a writer holds it would let the next writer lock a new
// file next to it. Where the file system refuses file locks (some network
// file systems), writers go on without the lock, as before it existed, and
// the server logs that once per directory. Some network file systems lock
// only on the host that asks: writers on different hosts are then not
// excluded, and nothing reports it.

// ErrSegmentChanged means that the segment of a tile changed while a
// replacement was downloaded or built; the replacement is not installed.
var ErrSegmentChanged = errors.New("segment changed meanwhile by another writer")

// errSegmentLockUnsupported is returned by the system calls of the lock when
// the file system cannot lock files.
var errSegmentLockUnsupported = errors.New("file locks not supported")

// segmentLockPoll is how long a writer waits before it tries a held lock
// again. Writers hold it only to rename, link, copy or remove one file.
const segmentLockPoll = 50 * time.Millisecond

// trySegmentLock is tryLockSegment; tests replace it.
var trySegmentLock = tryLockSegment

// segmentLockWarned holds the directories where locking is not possible and
// a warning was logged.
var segmentLockWarned sync.Map

// segmentLockFile returns the lock file of tile's segment in dir.
func segmentLockFile(dir, tile string) string {
	return filepath.Join(dir, "."+tile+".rd5.lock")
}

// lockSegment takes the lock of tile's segment in dir and returns the
// function that releases it. It waits until the lock is free or ctx ends.
func lockSegment(ctx context.Context, dir, tile string) (unlock func(), err error) {
	if _, _, ok := ParseBRouterTileID(tile); !ok {
		return nil, fmt.Errorf("lock segment: invalid tile %q", tile)
	}
	path := segmentLockFile(dir, tile)
	f, err := openSegmentLock(path)
	if err == nil {
		for {
			var locked bool
			locked, err = trySegmentLock(f)
			if err != nil || locked {
				break
			}
			t := time.NewTimer(segmentLockPoll)
			select {
			case <-ctx.Done():
				t.Stop()
				_ = f.Close()
				return nil, fmt.Errorf("lock segment %s: %w", tile, context.Cause(ctx))
			case <-t.C:
			}
		}
		if err == nil {
			// Closing the file releases the lock.
			return func() { _ = f.Close() }, nil
		}
		_ = f.Close()
	}
	if errors.Is(err, errSegmentLockUnsupported) {
		if _, warned := segmentLockWarned.LoadOrStore(filepath.Clean(dir), true); !warned {
			slog.Warn("brouter: the segment directory cannot lock files; segments are changed without a lock",
				"dir", dir, "error", err)
		}
		return func() {}, nil
	}
	return nil, fmt.Errorf("lock segment %s: %w", tile, err)
}

// segmentState is what a writer found at the path of a segment.
type segmentState struct {
	info fs.FileInfo // nil: nothing there
}

// statSegment returns the state of the segment at path; the entry itself
// counts, not what a symbolic link points to.
func statSegment(path string) (segmentState, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return segmentState{}, nil
	}
	if err != nil {
		return segmentState{}, err
	}
	return segmentState{info: fi}, nil
}

// same reports whether s and o are the same entry with the same content as
// far as size and modification time tell; a change of permissions does not
// count.
func (s segmentState) same(o segmentState) bool {
	if s.info == nil || o.info == nil {
		return s.info == nil && o.info == nil
	}
	return os.SameFile(s.info, o.info) && s.info.Mode().Type() == o.info.Mode().Type() &&
		s.info.Size() == o.info.Size() && s.info.ModTime().Equal(o.info.ModTime())
}

// readableSegment returns the size of the segment at path and whether a
// router with lookup version want can read it. Writers use it for a segment
// another writer changed meanwhile (ErrSegmentChanged).
func readableSegment(path string, want int) (int64, bool) {
	fi, err := os.Stat(path)
	if err != nil || CheckSegmentFile(path, want) != nil {
		return 0, false
	}
	return fi.Size(), true
}
