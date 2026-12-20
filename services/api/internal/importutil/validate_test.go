package importutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateImportSourcePathForUser(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	const (
		userA = "user-1"
		userB = "user-10" // prefix-collision candidate against user-1
		userC = "user-1-extra"
	)

	dirA, err := CreateUserTempImportDir(userA)
	if err != nil {
		t.Fatalf("CreateUserTempImportDir(userA): %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dirA) })

	dirB, err := CreateUserTempImportDir(userB)
	if err != nil {
		t.Fatalf("CreateUserTempImportDir(userB): %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dirB) })

	if !strings.HasPrefix(filepath.Base(dirA), TempImportDirPrefix) {
		t.Fatalf("temp dir %q must retain %q prefix for orphan cleanup", dirA, TempImportDirPrefix)
	}

	// Owner accepted.
	cleaned, isTemp, err := ValidateImportSourcePathForUser(dirA, userA, nil)
	if err != nil || !isTemp || cleaned != dirA {
		t.Fatalf("own dir: got (%q, %v, %v), want (%q, true, nil)", cleaned, isTemp, err, dirA)
	}

	// Trailing slash accepted for owner.
	cleaned, isTemp, err = ValidateImportSourcePathForUser(dirA+string(filepath.Separator), userA, nil)
	if err != nil || !isTemp || cleaned != dirA {
		t.Fatalf("own dir with trailing slash: got (%q, %v, %v), want (%q, true, nil)", cleaned, isTemp, err, dirA)
	}

	// Other users (including prefix-similar IDs) and empty user rejected.
	for _, other := range []string{userB, userC, ""} {
		if _, _, err := ValidateImportSourcePathForUser(dirA, other, nil); err == nil {
			t.Errorf("other user %q accepted for dirA", other)
		}
	}

	// Nested child of own or other temp dir rejected.
	nestedA := filepath.Join(dirA, "nested")
	if err := os.MkdirAll(nestedA, 0o755); err != nil {
		t.Fatalf("mkdir nestedA: %v", err)
	}
	if _, _, err := ValidateImportSourcePathForUser(nestedA, userA, nil); err == nil {
		t.Errorf("nested child of own temp dir accepted")
	}
	if _, _, err := ValidateImportSourcePathForUser(nestedA, userB, []string{os.TempDir()}); err == nil {
		t.Errorf("nested child of another user's temp dir accepted via TempDir allowedDirs")
	}

	// Unbound legacy skadia-import-* dir rejected with ErrUploadDirUnavailable.
	unbound, err := os.MkdirTemp("", TempImportDirPrefix+"*")
	if err != nil {
		t.Fatalf("MkdirTemp unbound: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(unbound) })
	if _, _, err := ValidateImportSourcePathForUser(unbound, userA, nil); !errors.Is(err, ErrUploadDirUnavailable) {
		t.Errorf("unbound temp dir %q err = %v, want ErrUploadDirUnavailable", unbound, err)
	}
	if _, _, err := ValidateImportSourcePathForUser(unbound, userA, []string{os.TempDir()}); !errors.Is(err, ErrUploadDirUnavailable) {
		t.Errorf("unbound temp dir %q via TempDir allowedDirs err = %v, want ErrUploadDirUnavailable", unbound, err)
	}

	// Vanished own upload dir rejected with ErrUploadDirUnavailable.
	vanished, err := CreateUserTempImportDir(userA)
	if err != nil {
		t.Fatalf("CreateUserTempImportDir(vanished): %v", err)
	}
	if err := os.RemoveAll(vanished); err != nil {
		t.Fatalf("remove vanished: %v", err)
	}
	if _, _, err := ValidateImportSourcePathForUser(vanished, userA, nil); !errors.Is(err, ErrUploadDirUnavailable) {
		t.Errorf("vanished own dir err = %v, want ErrUploadDirUnavailable", err)
	}
	if IsUserTempImportDir(vanished, userA) {
		t.Errorf("IsUserTempImportDir(vanished, userA) = true, want false")
	}

	// Arbitrary non-import subdir in os.TempDir() rejected when not in allowedDirs.
	arbitraryTmp, err := os.MkdirTemp("", "other-service-*")
	if err != nil {
		t.Fatalf("MkdirTemp arbitrary: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(arbitraryTmp) })
	if _, _, err := ValidateImportSourcePathForUser(arbitraryTmp, userA, nil); err == nil {
		t.Errorf("arbitrary temp dir %q accepted without allowedDirs", arbitraryTmp)
	}

	// Bare os.TempDir() rejected even if configured in allowedDirs.
	if _, _, err := ValidateImportSourcePathForUser(os.TempDir(), userA, []string{os.TempDir()}); err == nil {
		t.Errorf("bare os.TempDir() accepted")
	}

	// Relative path rejected.
	if _, _, err := ValidateImportSourcePathForUser(filepath.Base(dirA), userA, nil); err == nil {
		t.Errorf("relative path accepted")
	}

	// Path traversal tricks ("..") rejected.
	for _, p := range []string{
		dirB + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(dirA),
		dirA + string(filepath.Separator) + "nested" + string(filepath.Separator) + "..",
		dirA + string(filepath.Separator) + "..",
		dirA + "/../../etc",
	} {
		if _, _, err := ValidateImportSourcePathForUser(p, userA, nil); err == nil {
			t.Errorf("traversal path %q accepted", p)
		}
		if _, _, err := ValidateImportSourcePathForUser(p, userB, nil); err == nil {
			t.Errorf("traversal path %q accepted for userB", p)
		}
	}

	// Symlinks rejected:
	// 1. Symlink with userB prefix pointing to userA's dir.
	symToOther := filepath.Join(ResolvedOSTempDir(), userTempDirPrefix(userB)+"sym-other")
	if err := os.Symlink(dirA, symToOther); err != nil {
		t.Fatalf("symlink to other: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(symToOther) })
	if _, _, err := ValidateImportSourcePathForUser(symToOther, userB, nil); err == nil {
		t.Errorf("symlink %q to userA dir accepted for userB", symToOther)
	}

	// 2. Symlink with userA prefix pointing to userA's own dir (leaf symlink must still be rejected).
	symToSelf := filepath.Join(ResolvedOSTempDir(), userTempDirPrefix(userA)+"sym-self")
	if err := os.Symlink(dirA, symToSelf); err != nil {
		t.Fatalf("symlink to self: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(symToSelf) })
	if _, _, err := ValidateImportSourcePathForUser(symToSelf, userA, nil); err == nil {
		t.Errorf("leaf symlink %q accepted for userA", symToSelf)
	}

	// 3. Dangling symlink with userA prefix rejected.
	dangling := filepath.Join(ResolvedOSTempDir(), userTempDirPrefix(userA)+"dangling")
	if err := os.Symlink(filepath.Join(ResolvedOSTempDir(), "does-not-exist-target"), dangling); err != nil {
		t.Fatalf("dangling symlink: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(dangling) })
	if _, _, err := ValidateImportSourcePathForUser(dangling, userA, nil); err == nil {
		t.Errorf("dangling symlink %q accepted", dangling)
	}

	// 4. Allowed dir behavior: valid subpath accepted with isTemp=false,
	//    prefix-collision sibling rejected, symlink escaping allowedDir rejected.
	allowedRoot := t.TempDir()
	allowedSub := filepath.Join(allowedRoot, "export")
	if err := os.MkdirAll(allowedSub, 0o755); err != nil {
		t.Fatalf("mkdir allowedSub: %v", err)
	}
	cleaned, isTemp, err = ValidateImportSourcePathForUser(allowedSub, userA, []string{allowedRoot})
	if err != nil || isTemp {
		t.Fatalf("allowedSub: got (%q, %v, %v), want (path, false, nil)", cleaned, isTemp, err)
	}
	if err := RequireExistingDir(cleaned); err != nil {
		t.Fatalf("RequireExistingDir(allowedSub): %v", err)
	}
	if err := RequireExistingDir(filepath.Join(allowedRoot, "does-not-exist")); !errors.Is(err, ErrImportSourceUnavailable) {
		t.Fatalf("RequireExistingDir(missing) = %v, want ErrImportSourceUnavailable", err)
	}

	sibling := allowedRoot + "2"
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatalf("mkdir sibling: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sibling) })
	if _, _, err := ValidateImportSourcePathForUser(sibling, userA, []string{allowedRoot}); err == nil {
		t.Errorf("prefix-collision sibling %q accepted for allowedRoot %q", sibling, allowedRoot)
	}

	escapeLink := filepath.Join(allowedRoot, "escape-to-userA")
	if err := os.Symlink(dirA, escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	if _, _, err := ValidateImportSourcePathForUser(escapeLink, userB, []string{allowedRoot}); err == nil {
		t.Errorf("symlink inside allowedDir pointing to userA temp dir accepted for userB")
	}

	escapeOutside := filepath.Join(allowedRoot, "escape-outside")
	if err := os.Symlink(arbitraryTmp, escapeOutside); err != nil {
		t.Fatalf("symlink escape outside: %v", err)
	}
	if _, _, err := ValidateImportSourcePathForUser(filepath.Join(escapeOutside, "nonexistent"), userA, []string{allowedRoot}); err == nil {
		t.Errorf("symlink inside allowedDir escaping outside with missing tail accepted")
	}

	// RemoveUserTempImportDir refuses to delete another user's directory.
	RemoveUserTempImportDir(dirA, userB)
	if _, err := os.Stat(dirA); err != nil {
		t.Fatalf("RemoveUserTempImportDir deleted userA dir when called with userB: %v", err)
	}
	RemoveUserTempImportDir(dirA, userA)
	if _, err := os.Stat(dirA); !os.IsNotExist(err) {
		t.Fatalf("RemoveUserTempImportDir did not remove userA dir when called with userA: err=%v", err)
	}
}

func TestDirSourceConfinesGlobAndReadsToRoot(t *testing.T) {
	parent := t.TempDir()

	// Sibling directory containing sensitive data that a glob over the base dir
	// would match if s.Dir were concatenated into filepath.Glob.
	sibling := filepath.Join(parent, "export-secret")
	if err := os.MkdirAll(filepath.Join(sibling, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sibling: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "sub", "data.json"), []byte(`{"secret":true}`), 0o644); err != nil {
		t.Fatalf("write sibling data: %v", err)
	}

	// Literal directory whose name contains glob metacharacters ("*").
	globRoot := filepath.Join(parent, "export-*")
	if err := os.MkdirAll(filepath.Join(globRoot, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir globRoot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(globRoot, "sub", "own.json"), []byte(`{"own":true}`), 0o644); err != nil {
		t.Fatalf("write own data: %v", err)
	}

	src := NewDirSource(globRoot)

	matches, err := src.FindFiles("sub/*.json")
	if err != nil {
		t.Fatalf("FindFiles inside globRoot: %v", err)
	}
	if len(matches) != 1 || matches[0] != filepath.Join("sub", "own.json") {
		t.Fatalf("FindFiles matched %v, want [sub/own.json] only (must not glob sibling dirs)", matches)
	}

	// Non-local patterns must be rejected.
	for _, bad := range []string{"../export-secret/sub/*.json", "/etc/*", "", "."} {
		if _, err := src.FindFiles(bad); err == nil {
			t.Errorf("FindFiles(%q) succeeded, want error", bad)
		}
	}

	// Exists and OpenContained reject traversal and symlink escapes.
	if src.Exists("../export-secret/sub/data.json") {
		t.Error("Exists accepted parent traversal")
	}
	if _, err := src.OpenContained("../export-secret/sub/data.json"); err == nil {
		t.Error("OpenContained accepted parent traversal")
	}

	escapeLink := filepath.Join(globRoot, "sub", "escape.json")
	if err := os.Symlink(filepath.Join(sibling, "sub", "data.json"), escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	if _, err := src.OpenContained("sub/escape.json"); err == nil {
		t.Error("OpenContained followed symlink outside root")
	}
}

func TestPinnedUploadSurvivesReplacement(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := CreateUserTempImportDir("owner")
	if err != nil {
		t.Fatal(err)
	}
	src, err := OpenImportSource(dir, "owner", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := OpenImportSource(dir, "owner", true, nil); !errors.Is(err, ErrUploadDirUnavailable) {
		t.Fatal("second claim succeeded")
	}
	if err := src.Root.WriteFile("original", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if IsUserTempImportDir(dir, "owner") {
		t.Fatal("accepted name alone")
	}
	marker, err := src.Root.ReadFile(ownerMarker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ownerMarker), marker, 0600); err != nil {
		t.Fatal(err)
	}
	if IsUserTempImportDir(dir, "owner") || !src.Exists("original") {
		t.Fatal("followed replacement")
	}
	if !errors.Is(src.RemoveUpload(), ErrUploadDirUnavailable) {
		t.Fatal("removed replacement")
	}
	if _, err := os.Stat(filepath.Join(dir, ownerMarker)); err != nil {
		t.Fatal(err)
	}
}
