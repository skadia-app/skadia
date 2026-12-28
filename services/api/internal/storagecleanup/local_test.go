package storagecleanup

import (
	"errors"
	"github.com/google/uuid"
	"os"
	"syscall"
	"testing"
)

func TestRemovalRetriesDirectorySync(t *testing.T) {
	base := t.TempDir()
	user, job := uuid.NewString(), uuid.NewString()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(user+"/"+job, 0700); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	syncDir := func(r *os.Root) error {
		attempts++
		if attempts < 3 {
			return syscall.EIO
		}
		return syncDirectory(r)
	}
	for i := 1; i <= 3; i++ {
		err := removeJob(base, user, job, syncDir)
		if (i < 3 && !errors.Is(err, syscall.EIO)) || (i == 3 && err != nil) || attempts != i {
			t.Fatalf("attempt %d, syncs %d: %v", i, attempts, err)
		}
	}
	if err := root.Remove(user); err != nil {
		t.Fatal(err)
	}
	if err := removeJob(base, user, job, func(*os.Root) error { return syscall.EIO }); !errors.Is(err, syscall.EIO) {
		t.Fatalf("missing account: %v", err)
	}
}

func TestBusyRemovalRequiresEmptySyncedDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("mounted", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("mounted/remaining", []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	busy := &os.PathError{Op: "remove", Path: "mounted", Err: syscall.EBUSY}
	if err := confirmRemoval(root, "mounted", busy, syncDirectory); !errors.Is(err, syscall.EBUSY) {
		t.Fatalf("nonempty directory: %v", err)
	}
	if err := root.Remove("mounted/remaining"); err != nil {
		t.Fatal(err)
	}
	if err := confirmRemoval(root, "mounted", busy, func(r *os.Root) error {
		if r != root {
			return syscall.EIO
		}
		return nil
	}); !errors.Is(err, syscall.EIO) {
		t.Fatalf("mount sync: %v", err)
	}
	if err := confirmRemoval(root, "mounted", busy, func(r *os.Root) error {
		if r == root {
			return syscall.EIO
		}
		return nil
	}); !errors.Is(err, syscall.EIO) {
		t.Fatalf("parent sync: %v", err)
	}
	if err := confirmRemoval(root, "mounted", busy, syncDirectory); err != nil {
		t.Fatal(err)
	}
	if err := confirmRemoval(root, "mounted", syscall.EPERM, syncDirectory); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("unrelated failure: %v", err)
	}
}

func TestDirectorySyncFailureReasons(t *testing.T) {
	for cause, want := range map[error]string{syscall.EINVAL: "directory synchronization unsupported", syscall.ENOTSUP: "directory synchronization unsupported", syscall.EIO: "directory synchronization failed"} {
		err := directorySyncResult(&os.PathError{Op: "sync", Path: "example", Err: cause})
		if err == nil || Reason(err) != want {
			t.Fatalf("%v: %v", cause, err)
		}
	}
}
