//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package main

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestImportCleanupRespectsActiveDirectory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := os.MkdirTemp("", "skadia-import-*")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err = os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	cleanupImportDirs()
	if _, err = os.Stat(dir); err != nil {
		t.Fatal("active directory removed")
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	cleanupImportDirs()
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("orphan directory retained")
	}
}
