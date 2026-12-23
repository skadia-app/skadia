package fileutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveRegular(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := RemoveRegular(file, "file"); err != nil || n != 5 {
		t.Fatalf("file: %d, %v", n, err)
	}
	if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file left: %v", err)
	}
	if n, err := RemoveRegular(file, "file"); err != nil || n != 0 {
		t.Fatalf("missing file: %d, %v", n, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, link} {
		if _, err := RemoveRegular(p, "entry"); !errors.Is(err, ErrNotRegular) || err.Error() != "entry: not a regular file" {
			t.Fatalf("%s: %v", p, err)
		}
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s removed: %v", p, err)
		}
	}
}
