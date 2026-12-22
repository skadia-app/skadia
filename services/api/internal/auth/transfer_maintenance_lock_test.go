//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLocalTransferFileCleanupRespectsActiveImport(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, importTempPrefix+"test")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-26 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().Add(-localTransferFileMaxAge)
	if err := sweepTransferTempDir(t.Context(), tmp, cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("maintenance removed an active upload")
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sweepTransferTempDir(t.Context(), tmp, cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("abandoned upload retained: %v", err)
	}
}
