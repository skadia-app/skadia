package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

func buildGDPRArtifactStore(cfg *config.Config) (gdprartifacts.Store, error) {
	backend := cfg.GDPRArtifactBackend
	if backend == "" || backend == "auto" {
		backend = cfg.StorageBackend
	}
	switch backend {
	case "local":
		if err := validateWritableArtifactDir(cfg.ExportsBasePath); err != nil {
			return nil, fmt.Errorf("exports artifact directory: %w", err)
		}
		if err := validateWritableArtifactDir(cfg.ImportsBasePath); err != nil {
			return nil, fmt.Errorf("imports artifact directory: %w", err)
		}
		store, err := gdprartifacts.NewLocalStoreWithOptions(cfg.ExportsBasePath, cfg.ImportsBasePath, gdprartifacts.LocalCapacityOptions{
			QuotaBytes:   cfg.GDPRArtifactLocalQuotaBytes,
			MinFreeBytes: cfg.GDPRArtifactLocalMinFreeBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("prepare transfer directories: %w", storageWriteError(err))
		}
		return store, nil
	case "s3":
		if cfg.S3AccessKey == "" || cfg.S3SecretKey == "" {
			return nil, fmt.Errorf("S3_ACCESS_KEY and S3_SECRET_KEY are required when GDPR_ARTIFACT_BACKEND resolves to s3")
		}
		return gdprartifacts.NewS3Store(gdprartifacts.S3Config{
			Endpoint:        cfg.S3Endpoint,
			AccessKey:       cfg.S3AccessKey,
			SecretKey:       cfg.S3SecretKey,
			Region:          cfg.S3Region,
			ForcePathStyle:  cfg.S3ForcePathStyle,
			LibraryBuckets:  []string{cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia},
			ExportBucket:    cfg.S3BucketExports,
			ImportBucket:    cfg.S3BucketImports,
			ExportPrefix:    cfg.S3ExportsPrefix,
			ImportPrefix:    cfg.S3ImportsPrefix,
			ReadBlockBytes:  8 << 20,
			ReadCacheBlocks: 4,
		})
	default:
		return nil, fmt.Errorf("unsupported GDPR artifact backend %q", backend)
	}
}

func ensureGDPRArtifactLifecycle(ctx context.Context, store gdprartifacts.Store) error {
	ensurer, ok := store.(gdprartifacts.LifecycleEnsurer)
	if !ok {
		return nil
	}
	if err := ensurer.EnsureLifecycle(ctx); err != nil {
		return err
	}
	return nil
}

func storageDirectoryError(err error) error {
	if storagecleanup.Denied(err) {
		return errors.New("check read and search permissions on the directory and all its parents")
	}
	if cause, ok := errors.AsType[storagecleanup.Failure](err); ok {
		return fmt.Errorf("cannot open storage directory: %w", cause)
	}
	return errors.New("cannot open storage directory")
}

func checkHotfolderPath(path string) error {
	if path == "" {
		return nil
	}
	root, err := storagecleanup.OpenBase(path)
	if errors.Is(err, storagecleanup.ErrMissingBase) {
		return nil
	}
	if err != nil {
		return storageDirectoryError(err)
	}
	if err := root.Close(); err != nil {
		return errors.New("cannot close storage directory")
	}
	return nil
}

func storageWriteError(err error) error {
	switch {
	case storagecleanup.Denied(err):
		return errors.New("check directory ownership and write permissions")
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return errors.New("insufficient space or quota")
	case errors.Is(err, syscall.EROFS):
		return errors.New("read-only filesystem")
	default:
		return errors.New("storage directory write failed")
	}
}

func validateWritableArtifactDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("path is required")
	}
	clean := filepath.Clean(dir)
	root, err := storagecleanup.OpenBase(clean)
	if err != nil {
		return storageDirectoryError(err)
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return errors.New("cannot inspect storage directory")
	}
	if info.Mode().Perm()&0o200 == 0 {
		return fmt.Errorf("owner write bit is required")
	}
	probe, err := os.CreateTemp(clean, ".skadia-artifact-probe-*")
	if err != nil {
		return storageWriteError(err)
	}
	probeName := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(probeName)
		return storageWriteError(err)
	}
	renamed := probeName + ".renamed"
	if err := os.Rename(probeName, renamed); err != nil {
		_ = os.Remove(probeName)
		return storageWriteError(err)
	}
	if err := os.Remove(renamed); err != nil {
		return storageWriteError(err)
	}
	return nil
}
