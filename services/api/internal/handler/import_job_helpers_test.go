package handler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestIsUserTempImportDirStrictPrefix(t *testing.T) {
	const userA = "00000000-0000-0000-0000-000000000001"
	const userB = "00000000-0000-0000-0000-000000000002"

	tmpRoot := os.TempDir()
	if importutil.IsUserTempImportDir(tmpRoot, userA) {
		t.Fatalf("IsUserTempImportDir(%q) = true, must never match OS temp root itself", tmpRoot)
	}
	if importutil.IsUserTempImportDir(filepath.Join(tmpRoot, "other-dir"), userA) {
		t.Fatal("IsUserTempImportDir matched unrelated temp subdirectory")
	}

	dirA, err := importutil.CreateUserTempImportDir(userA)
	if err != nil {
		t.Fatalf("CreateUserTempImportDir: %v", err)
	}
	defer os.RemoveAll(dirA)

	if !importutil.IsUserTempImportDir(dirA, userA) {
		t.Fatalf("IsUserTempImportDir(%q, userA) = false, want true", dirA)
	}
	if importutil.IsUserTempImportDir(dirA, userB) {
		t.Fatalf("IsUserTempImportDir(%q, userB) = true, want false", dirA)
	}
	if importutil.IsUserTempImportDir(dirA, "") {
		t.Fatalf("IsUserTempImportDir(%q, empty) = true, want false", dirA)
	}
	if importutil.IsUserTempImportDir(filepath.Join(dirA, "nested"), userA) {
		t.Fatal("IsUserTempImportDir matched nested child instead of direct temp dir")
	}

	if _, _, err := importutil.ValidateImportSourcePathForUser(tmpRoot, userA, nil); err == nil {
		t.Fatalf("ValidateImportSourcePathForUser(%q) succeeded, must reject bare OS temp root", tmpRoot)
	}
	cleaned, isTemp, err := importutil.ValidateImportSourcePathForUser(dirA, userA, nil)
	if err != nil || !isTemp || cleaned == "" {
		t.Fatalf("ValidateImportSourcePathForUser(%q, userA) = (%q, %v, %v), want valid temp dir", dirA, cleaned, isTemp, err)
	}
	if _, _, err := importutil.ValidateImportSourcePathForUser(dirA, userB, nil); err == nil {
		t.Fatalf("ValidateImportSourcePathForUser(%q, userB) succeeded, want error", dirA)
	}
}
