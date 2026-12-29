package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

func TestBuildGDPRArtifactStoreAutoFollowsStorageBackend(t *testing.T) {
	exportsBase, importsBase := privateArtifactDirs(t)
	cfg := &config.Config{
		StorageBackend:      "local",
		GDPRArtifactBackend: "auto",
		ExportsBasePath:     exportsBase,
		ImportsBasePath:     importsBase,
	}
	store, err := buildGDPRArtifactStore(cfg)
	if err != nil {
		t.Fatalf("buildGDPRArtifactStore(local auto): %v", err)
	}
	if _, ok := store.(*gdprartifacts.LocalStore); !ok {
		t.Fatalf("auto/local store = %T, want *gdprartifacts.LocalStore", store)
	}

	cfg.StorageBackend = "s3"
	cfg.S3Endpoint = "http://localhost:3900"
	cfg.S3AccessKey = "key"
	cfg.S3SecretKey = "secret"
	cfg.S3Region = "garage"
	cfg.S3BucketExports = "skadia-exports"
	cfg.S3BucketImports = "skadia-imports"
	cfg.S3ExportsPrefix = "gdpr/exports"
	cfg.S3ImportsPrefix = "gdpr/imports"
	store, err = buildGDPRArtifactStore(cfg)
	if err != nil {
		t.Fatalf("buildGDPRArtifactStore(s3 auto): %v", err)
	}
	if _, ok := store.(*gdprartifacts.S3Store); !ok {
		t.Fatalf("auto/s3 store = %T, want *gdprartifacts.S3Store", store)
	}
}

func TestBuildGDPRArtifactStoreDoesNotUseExportPartTargetForS3UploadChunks(t *testing.T) {
	cfg := &config.Config{
		StorageBackend:              "s3",
		GDPRArtifactBackend:         "auto",
		S3Endpoint:                  "http://localhost:3900",
		S3AccessKey:                 "key",
		S3SecretKey:                 "secret",
		S3Region:                    "garage",
		S3BucketExports:             "skadia-exports",
		S3BucketImports:             "skadia-imports",
		S3ExportsPrefix:             "gdpr/exports",
		S3ImportsPrefix:             "gdpr/imports",
		GDPRExportPartTargetBytes:   2 << 30,
		GDPRArtifactUserActiveBytes: 32 << 30,
	}
	store, err := buildGDPRArtifactStore(cfg)
	if err != nil {
		t.Fatalf("buildGDPRArtifactStore: %v", err)
	}
	s3Store := store.(*gdprartifacts.S3Store)
	if s3Store.MultipartUploadPartSizeBytes() != 64<<20 {
		t.Fatalf("S3 artifact part size = %d, want bounded default", s3Store.MultipartUploadPartSizeBytes())
	}
}

func TestBuildGDPRArtifactStoreRejectsS3WithoutCredentials(t *testing.T) {
	cfg := &config.Config{
		StorageBackend:      "local",
		GDPRArtifactBackend: "s3",
		S3Endpoint:          "http://localhost:3900",
		S3BucketExports:     "skadia-exports",
		S3BucketImports:     "skadia-imports",
		S3ExportsPrefix:     "gdpr/exports",
		S3ImportsPrefix:     "gdpr/imports",
	}
	if _, err := buildGDPRArtifactStore(cfg); err == nil {
		t.Fatal("buildGDPRArtifactStore accepted S3 artifacts without credentials")
	}
}

func TestStartupRejectsUnwritableLocalArtifactDirs(t *testing.T) {
	root := t.TempDir()
	exportsBase := filepath.Join(root, "exports")
	importsBase := filepath.Join(root, "imports")
	for _, dir := range []string{exportsBase, importsBase} {
		if err := os.Mkdir(dir, 0o500); err != nil {
			t.Fatalf("Mkdir(%s): %v", dir, err)
		}
	}
	cfg := &config.Config{
		StorageBackend:      "local",
		GDPRArtifactBackend: "local",
		ExportsBasePath:     exportsBase,
		ImportsBasePath:     importsBase,
	}
	if _, err := buildGDPRArtifactStore(cfg); err == nil {
		t.Fatal("buildGDPRArtifactStore accepted unwritable local artifact dirs")
	}
}

func privateArtifactDirs(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	exportsBase := filepath.Join(root, "exports")
	importsBase := filepath.Join(root, "imports")
	for _, dir := range []string{exportsBase, importsBase} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("Mkdir(%s): %v", dir, err)
		}
	}
	return exportsBase, importsBase
}

func TestArtifactStorageSharedBucket(t *testing.T) {
	const account = "10000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name, exportBucket, exportPrefix, importBucket, importPrefix, problem string
	}{
		{"siblings", "files", "a/../outgoing", "files", "./incoming", ""},
		{"same after cleaning", "shared", "./out", "shared", "a/../out", "S3_EXPORTS_PREFIX"},
		{"empty after cleaning", "shared", "a/..", "shared", "in", "S3_EXPORTS_PREFIX"},
		{"export inside import", "shared", "in/" + account + "/out", "shared", "in", "S3_EXPORTS_PREFIX"},
		{"import inside export", "shared", "out", "shared", "out/" + account, "S3_IMPORTS_PREFIX"},
		{"empty library prefix", "files", "a/..", "in", "in", "S3_EXPORTS_PREFIX"},
		{"legacy directory", "activity", "a/../gear", "in", "in", "S3_EXPORTS_PREFIX"},
		{"legacy account", "out", "out", "media", "gear/" + account + "/in", "S3_IMPORTS_PREFIX"},
		{"legacy sibling", "activity", "_temp/exports", "media", "gear/in", ""},
		{"marker directory", "out", "out", "files", ".skadia/purge", "S3_IMPORTS_PREFIX"},
		{"account directory", "out", "out", "media", "./" + account + "/files", "S3_IMPORTS_PREFIX"},
		{"outside bucket", "out", "out", "files", "../in", "S3_IMPORTS_PREFIX"},
		{"dedicated buckets", "out", "gear", "in", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				StorageBackend: "local", GDPRArtifactBackend: "s3", S3Endpoint: "https://objects.invalid",
				S3AccessKey: "key", S3SecretKey: "secret", S3Bucket: "files", S3BucketActivity: "activity", S3BucketMedia: "media",
				S3BucketExports: tc.exportBucket, S3ExportsPrefix: tc.exportPrefix,
				S3BucketImports: tc.importBucket, S3ImportsPrefix: tc.importPrefix,
				AllowStorageMismatch: true,
			}
			_, err := buildGDPRArtifactStore(cfg)
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || strings.Contains(err.Error(), account) {
					t.Fatalf("want safe error naming %s, got %v", tc.problem, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "siblings" {
				dirs := reservedLibraryDirs(cfg)
				if !dirs.Reserved("outgoing") || !dirs.Reserved("incoming") || dirs.Reserved("a") {
					t.Fatal("library reservations differ from transfer roots")
				}
			}
		})
	}
}

func TestCleanupPathsRejectSymlinkParentWithoutPrintingPath(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(t.TempDir(), "example-link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func(string) error{checkHotfolderPath, validateWritableArtifactDir} {
		err := check(filepath.Join(link, "data"))
		if err == nil || !strings.Contains(err.Error(), "symbolic link") || strings.Contains(err.Error(), "example-link") {
			t.Fatalf("path diagnostic: %v", err)
		}
	}
	if err := checkHotfolderPath(filepath.Join(base, "missing")); err != nil {
		t.Fatal(err)
	}
	err := storageDirectoryError(&os.PathError{Op: "open", Path: "example-parent", Err: os.ErrPermission})
	if !strings.Contains(err.Error(), "permissions") || strings.Contains(err.Error(), "example-parent") {
		t.Fatal(err)
	}
}

func TestStorageDirectoryErrorHidesPath(t *testing.T) {
	err := storageDirectoryError(&os.PathError{Op: "open", Path: "example-parent", Err: syscall.EIO})
	if err.Error() != "cannot open storage directory" {
		t.Fatal(err)
	}
}

func TestStorageWriteErrorHidesPath(t *testing.T) {
	for cause, want := range map[error]string{syscall.ENOSPC: "space", syscall.EIO: "write failed", syscall.EPERM: "ownership", syscall.EROFS: "read-only"} {
		err := storageWriteError(&os.PathError{Path: "example-path", Op: "chmod", Err: cause})
		if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "example-path") {
			t.Fatalf("cause %v: %v", cause, err)
		}
	}
}
