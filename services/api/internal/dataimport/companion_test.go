package dataimport

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestImportCompanion_WritesMetaSidecar(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "a.fit.meta"), []byte(`{"k":"v"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	fs := newMockShadowFS()
	e := &Engine{ShadowFS: fs}
	if err := e.importCompanion(context.Background(), NewDirSource(dir), "user-1", "file-1", "files/a.fit.meta"); err != nil {
		t.Fatalf("importCompanion: %v", err)
	}
	if got := string(fs.companions["file-1.meta"]); got != `{"k":"v"}` {
		t.Fatalf("companion file-1.meta = %q, want the sidecar content", got)
	}
}
