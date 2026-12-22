//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !solaris

package importutil

import (
	"errors"
	"os"
	"testing"
)

func TestUnsupportedUploadDoesNotCreateDirectory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	path, err := CreateUserTempImportDir("owner")
	if path != "" || !errors.Is(err, ErrImportLockUnavailable) {
		t.Fatalf("unsupported upload = %q, %v", path, err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unsupported upload left %d temporary entries", len(entries))
	}
}
