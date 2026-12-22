//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package osm

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

// stateOf is the state of the segment at path.
func stateOf(t *testing.T, path string) segmentState {
	t.Helper()
	s, err := statSegment(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// holdSegmentLock takes the lock of tile in dir for the test.
func holdSegmentLock(t *testing.T, dir, tile string) func() {
	t.Helper()
	unlock, err := lockSegment(t.Context(), dir, tile)
	if err != nil {
		t.Fatal(err)
	}
	return unlock
}

// waiting reports whether done is still open after a while.
func waiting(done <-chan struct{}) bool {
	select {
	case <-done:
		return false
	case <-time.After(200 * time.Millisecond):
		return true
	}
}

// A writer that sets a segment aside holds the lock between its check and
// the removal: an install waits for it and then finds the segment changed
// instead of reporting a file that the other writer removed.
func TestInstallWaitsForTheLockAndKeepsAChangedSegment(t *testing.T) {
	dir := t.TempDir()
	out, tmp := filepath.Join(dir, "E5_N45.rd5"), filepath.Join(dir, "new")
	putFile(t, out, osmtest.SegmentBody(10, 300, 'o'))
	putFile(t, tmp, osmtest.SegmentBody(11, 300, 'n'))
	before := stateOf(t, out)

	unlock := holdSegmentLock(t, dir, "E5_N45")
	done := make(chan struct{})
	var err error
	go func() { err = installSegmentFile(t.Context(), tmp, out, before); close(done) }()
	if !waiting(done) {
		unlock()
		t.Fatalf("installed while another writer held the lock: %v", err)
	}
	if moved, serr := setAsideSegment(dir, "E5_N45", 11); serr != nil || !moved {
		t.Fatalf("set aside: %v, %v", moved, serr)
	}
	unlock()
	<-done
	if !errors.Is(err, ErrSegmentChanged) {
		t.Fatalf("install: %v, want ErrSegmentChanged", err)
	}
	if _, serr := os.Lstat(out); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("segment installed over a change: %v", serr)
	}
	wantVersion(t, tmp, 11) // the caller removes its file
}

// Setting a segment aside waits for a writer that holds the lock and then
// keeps the readable segment that writer installed.
func TestSetAsideWaitsForTheLockAndKeepsAReadableSegment(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "E5_N45.rd5")
	putFile(t, out, osmtest.SegmentBody(10, 300, 'o'))

	unlock := holdSegmentLock(t, dir, "E5_N45")
	done := make(chan struct{})
	var moved bool
	var err error
	go func() { moved, err = SetAsideSegment(t.Context(), dir, "E5_N45", 11); close(done) }()
	if !waiting(done) {
		unlock()
		t.Fatalf("set aside while another writer held the lock: %v, %v", moved, err)
	}
	putFile(t, out, osmtest.SegmentBody(11, 300, 'n')) // the other writer's change
	unlock()
	<-done
	if err != nil || moved {
		t.Fatalf("set aside: %v, %v", moved, err)
	}
	wantVersion(t, out, 11)
}

// A segment another writer installs during a download stays; the download
// is dropped and the tile counts as found on disk.
func TestDownloadKeepsASegmentInstalledMeanwhile(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "E5_N45.rd5")
	theirs := osmtest.SegmentBody(testLookupVersion, 300, 't')
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		putFile(t, out, theirs) // the other writer is faster
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion, 4600, 'n'))
	})
	res, err := DownloadSegments(t.Context(), []string{"E5_N45"}, dir,
		SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if o := res[0]; o.Outcome != CellSkipped || !o.Changed || o.Bytes != int64(len(theirs)) || o.KnownMissing {
		t.Fatalf("%+v", o)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != string(theirs) {
		t.Fatalf("segment replaced: %v", err)
	}
	if temps, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(temps) != 0 {
		t.Fatalf("temporary files left: %v", temps)
	}
}

// A file the router cannot read that another writer put there during a
// download makes the tile fail; it is not overwritten.
func TestDownloadFailsWhenAnUnreadableSegmentArrivesMeanwhile(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "E5_N45.rd5")
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		putFile(t, out, []byte("being copied"))
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion, 4600, 'n'))
	})
	res, err := DownloadSegments(t.Context(), []string{"E5_N45"}, dir,
		SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if o := res[0]; o.Outcome != CellFailed || !o.Changed || !errors.Is(o.Err, ErrSegmentChanged) || !o.ExistingInvalid {
		t.Fatalf("%+v", o)
	}
	if got, _ := os.ReadFile(out); string(got) != "being copied" {
		t.Fatal("segment replaced")
	}
}

// A writer waiting for the lock stops with its context.
func TestLockSegmentStopsWithTheContext(t *testing.T) {
	dir := t.TempDir()
	unlock := holdSegmentLock(t, dir, "E5_N45")
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := lockSegment(ctx, dir, "E5_N45"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock: %v", err)
	}
}

// The lock of a killed writer does not block the next one.
func TestLockOfAKilledProcessIsReleased(t *testing.T) {
	if dir := os.Getenv("SKADIA_TEST_HOLD_SEGMENT_LOCK"); dir != "" {
		if _, err := lockSegment(context.Background(), dir, "E5_N45"); err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		os.Exit(3)
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockOfAKilledProcessIsReleased$")
	cmd.Env = append(os.Environ(), "SKADIA_TEST_HOLD_SEGMENT_LOCK="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper: %q, %v", line, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err = lockSegment(ctx, dir, "E5_N45")
	cancel()
	if err == nil {
		_ = cmd.Process.Kill()
		t.Fatal("locked while the other process held the lock")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	unlock, err := lockSegment(ctx, dir, "E5_N45")
	if err != nil {
		t.Fatalf("lock after the holder was killed: %v", err)
	}
	unlock()
}

// Where the file system cannot lock files, segments are changed without the
// lock.
func TestSegmentsChangeWithoutFileLocks(t *testing.T) {
	prev := trySegmentLock
	trySegmentLock = func(*os.File) (bool, error) { return false, errSegmentLockUnsupported }
	t.Cleanup(func() { trySegmentLock = prev })
	dir := t.TempDir()
	out := filepath.Join(dir, "E5_N45.rd5")
	body := osmtest.SegmentBody(11, 300, 'o')
	putFile(t, out, body)
	freed, removed, err := RemoveSegment(t.Context(), dir, "E5_N45", 11)
	if err != nil || !removed || freed != int64(len(body)) {
		t.Fatalf("remove: %d, %v, %v", freed, removed, err)
	}
}

// A lock file that is a symbolic link is not followed; the change fails.
func TestSegmentLockRefusesALink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Symlink(target, segmentLockFile(dir, "E5_N45")); err != nil {
		t.Fatal(err)
	}
	if _, err := lockSegment(t.Context(), dir, "E5_N45"); err == nil {
		t.Fatal("locked through a symbolic link")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link followed: %v", err)
	}
}

// Removing a segment waits for a writer that holds the lock and then removes
// what is there: the cell is empty, whoever wrote last.
func TestRemoveSegmentWaitsForTheLock(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "E5_N45.rd5")
	putFile(t, out, osmtest.SegmentBody(10, 300, 'o'))

	unlock := holdSegmentLock(t, dir, "E5_N45")
	done := make(chan struct{})
	var removed bool
	var err error
	go func() { _, removed, err = RemoveSegment(t.Context(), dir, "E5_N45", 11); close(done) }()
	if !waiting(done) {
		unlock()
		t.Fatalf("removed while another writer held the lock: %v, %v", removed, err)
	}
	putFile(t, out, osmtest.SegmentBody(11, 300, 'n')) // the other writer's change
	unlock()
	<-done
	if err != nil || !removed {
		t.Fatalf("remove: %v, %v", removed, err)
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("segment left: %v", err)
	}
	if kept, _ := filepath.Glob(filepath.Join(dir, "rollback-*", "*")); len(kept) != 0 {
		t.Fatalf("a readable segment was kept for a rollback: %v", kept)
	}
}

// The build script takes the same lock with flock(1).
func TestLockSegmentWaitsForTheFlockCommand(t *testing.T) {
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock(1) not installed")
	}
	dir := t.TempDir()
	// -o: the command does not inherit the lock, so killing flock frees it.
	cmd := exec.Command(flock, "-o", segmentLockFile(dir, "E5_N45"), "sh", "-c", "echo locked; exec sleep 60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // killed as a group below
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killGroup := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	t.Cleanup(func() { _ = killGroup(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("flock: %q, %v", line, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err = lockSegment(ctx, dir, "E5_N45")
	cancel()
	if err == nil {
		t.Fatal("locked while flock(1) held the lock")
	}
	if err := killGroup(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	unlock, err := lockSegment(ctx, dir, "E5_N45")
	if err != nil {
		t.Fatalf("lock after flock(1) ended: %v", err)
	}
	unlock()
}

// Errors of flock(2) that mean "no locks here" let writers go on without
// the lock; others stop the change.
func TestSegmentLockUnsupportedErrors(t *testing.T) {
	for _, err := range []error{unix.ENOLCK, unix.EOPNOTSUPP, unix.ENOSYS, unix.EBADF} {
		if !segmentLockUnsupported(err) {
			t.Errorf("%v: not taken for missing lock support", err)
		}
	}
	for _, err := range []error{unix.EIO, unix.EACCES, unix.EWOULDBLOCK} {
		if segmentLockUnsupported(err) {
			t.Errorf("%v: taken for missing lock support", err)
		}
	}
}

// A lock file of another user that allows only reading still locks.
func TestSegmentLockOpensAReadOnlyLockFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write every file")
	}
	dir := t.TempDir()
	putFile(t, segmentLockFile(dir, "E5_N45"), nil)
	if err := os.Chmod(segmentLockFile(dir, "E5_N45"), 0o444); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockSegment(t.Context(), dir, "E5_N45")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
