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
	if err := RequireExistingDir(cleaned, []string{allowedRoot}); err != nil {
		t.Fatalf("RequireExistingDir(allowedSub): %v", err)
	}
	if err := RequireExistingDir(filepath.Join(allowedRoot, "does-not-exist"), []string{allowedRoot}); !errors.Is(err, ErrImportSourceUnavailable) {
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
	if _, err := OpenImportSource(dir, "owner", true, nil); !errors.Is(err, ErrUploadDirBusy) {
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

func TestConfiguredImportRootAliasesAndRelativeLinks(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "export"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "export", "summary.json"), []byte(`{"samples":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("export", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "configured")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"reports/latest":   "../export",
		"fixed":            filepath.Join(root, "export"),
		"configured-fixed": filepath.Join(alias, "export"),
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	allowed := []string{alias}
	for _, tc := range []struct {
		name, path, want string
	}{
		{"configured root", alias, root},
		{"canonical root", root, root},
		{"direct child", filepath.Join(alias, "export"), filepath.Join(root, "export")},
		{"relative internal link", filepath.Join(alias, "current"), filepath.Join(root, "export")},
		{"parent relative link", filepath.Join(alias, "reports/latest"), filepath.Join(root, "export")},
		{"absolute internal link", filepath.Join(alias, "fixed"), filepath.Join(root, "export")},
		{"absolute configured alias link", filepath.Join(alias, "configured-fixed"), filepath.Join(root, "export")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleaned, temp, err := ValidateImportSourcePathForUser(tc.path, "owner", allowed)
			if err != nil || temp || cleaned != tc.want {
				t.Fatalf("selection = %q, %v, %v; want %q", cleaned, temp, err, tc.want)
			}
			if err := RequireExistingDir(cleaned, allowed); err != nil {
				t.Fatal(err)
			}
			src, err := OpenImportSource(tc.path, "owner", false, allowed)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			if src.Root == nil {
				t.Fatal("configured source did not retain its authorized root")
			}
			name := "summary.json"
			if tc.want == root {
				name = "export/summary.json"
			}
			data, err := src.Root.ReadFile(name)
			if err != nil || string(data) != `{"samples":[]}` {
				t.Fatalf("selected export contents = %q, %v", data, err)
			}
		})
	}
	missing := filepath.Join(alias, "next-export")
	cleaned, temp, err := ValidateImportSourcePathForUser(missing, "owner", allowed)
	if err != nil || temp || cleaned != filepath.Join(root, "next-export") {
		t.Fatalf("missing configured selection = %q, %v, %v", cleaned, temp, err)
	}
	if err := RequireExistingDir(cleaned, allowed); !errors.Is(err, ErrImportSourceUnavailable) {
		t.Fatalf("missing directory = %v", err)
	}
	// An ordinary directory not in the configured roots is not an import source.
	unconfigured := t.TempDir()
	if _, _, err := ValidateImportSourcePathForUser(unconfigured, "owner", allowed); err == nil {
		t.Fatal("unconfigured directory accepted")
	}
	if _, ok := allowedRelativePath(unconfigured, alias, root); ok {
		t.Fatal("unconfigured path classified inside the authorized root")
	}
}

func TestOwnedUploadWithConfiguredTempAlias(t *testing.T) {
	if !uploadDirectorySupported {
		t.Skip("upload directory locking is unavailable on this platform")
	}
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "temporary")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", alias)
	dir, err := CreateUserTempImportDir("owner")
	if err != nil {
		t.Fatal(err)
	}
	aliasPath := filepath.Join(alias, filepath.Base(dir))
	cleaned, temp, err := ValidateImportSourcePathForUser(aliasPath, "owner", nil)
	if err != nil || !temp || cleaned != dir || !IsUserTempImportDir(aliasPath, "owner") {
		t.Fatalf("owned temporary alias = %q, %v, %v", cleaned, temp, err)
	}
	src, err := OpenImportSource(aliasPath, "owner", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if src.parent == nil || src.Root == nil || src.name != filepath.Base(dir) {
		t.Fatal("upload did not retain its parent and child authority")
	}
	if err := src.Root.WriteFile("summary.json", []byte(`{"samples":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := src.RemoveUpload(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed upload retained: %v", err)
	}
}

func TestAbandonedImportUsesExplicitTempParent(t *testing.T) {
	if !uploadDirectorySupported {
		t.Skip("upload directory locking is unavailable on this platform")
	}
	base := t.TempDir()
	name := TempImportDirPrefix + "completed-export"
	if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
		t.Fatal(err)
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveAbandonedImportDir(parent, name, info); err != nil {
		t.Fatal(err)
	}
	if _, err := parent.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed legacy directory retained: %v", err)
	}
	if _, err := parent.Stat("."); err != nil {
		t.Fatalf("cleanup closed its caller's parent: %v", err)
	}
}

func TestConfiguredSourceKeepsTempNamespaceSeparate(t *testing.T) {
	base := t.TempDir()
	tmp := filepath.Join(base, "temporary")
	export := filepath.Join(base, "export")
	for _, dir := range []string{tmp, export} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", tmp)
	for _, path := range []string{base, tmp} {
		if _, _, err := ValidateImportSourcePathForUser(path, "owner", []string{base}); err == nil {
			t.Fatalf("general source including temp namespace accepted: %s", path)
		}
		if src, err := OpenImportSource(path, "owner", false, []string{base}); err == nil {
			src.Close()
			t.Fatal("general source opened the temp namespace")
		}
	}
	if _, _, err := ValidateImportSourcePathForUser(export, "owner", []string{base}); err != nil {
		t.Fatalf("disjoint export rejected: %v", err)
	}
	src, err := OpenImportSource(export, "owner", false, []string{base})
	if err != nil {
		t.Fatal(err)
	}
	src.Close()
}

func TestRelativeLinkTargetDoesNotCleanUnresolvedParent(t *testing.T) {
	root := t.TempDir()
	if _, err := relativeLinkTarget("reports", "year/../export", root, root); err == nil {
		t.Fatal("ambiguous unresolved parent was silently normalized")
	}
	got, err := relativeLinkTarget("reports", "../export", root, root)
	if err != nil || got != "export" {
		t.Fatalf("ordinary sibling link = %q, %v", got, err)
	}
}

func TestUnpublishedUploadRollback(t *testing.T) {
	if !uploadDirectorySupported {
		t.Skip("upload directory locking is unavailable on this platform")
	}
	t.Setenv("TMPDIR", t.TempDir())
	for _, tc := range []struct {
		name              string
		lockErr           error
		nonempty, remains bool
	}{
		{"locking unavailable", ErrImportLockUnavailable, false, false},
		{"busy", ErrUploadDirBusy, false, true},
		{"nonempty", ErrImportLockUnavailable, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", userTempDirPrefix("owner"))
			if err != nil {
				t.Fatal(err)
			}
			src, err := openDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			if tc.nonempty {
				if err := src.Root.WriteFile("summary.json", []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			discardUnpublishedUpload(src, tc.lockErr)
			_, err = src.parent.Lstat(src.name)
			if tc.remains && err != nil {
				t.Fatalf("unpublished upload unexpectedly removed: %v", err)
			}
			if !tc.remains && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("empty unpublished upload retained: %v", err)
			}
		})
	}
}
