package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func reservedLibraryDirs(cfg *config.Config) shadowfs.LibraryDirs {
	return append(offlinemap.StoragePrefixes(), cfg.S3ExportsPrefix, cfg.S3ImportsPrefix)
}

type storageBackends struct {
	local, s3 shadowfs.StorageBackend
}

func newStorageBackends(cfg *config.Config) storageBackends {
	var b storageBackends
	if cfg.LibraryBasePath != "" {
		b.local = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
	}
	if cfg.S3Endpoint != "" {
		b.s3 = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
			cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
	}
	return b
}

func (b storageBackends) store(pool *pgxpool.Pool, cfg *config.Config, target string, settingsStore *settings.SettingsStore) *shadowfs.UnifiedShadowFS {
	store := shadowfs.NewUnifiedShadowFS(pool, b.local, b.s3, target,
		cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), settingsStore,
		cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
		cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)
	store.LibraryDirs = reservedLibraryDirs(cfg)
	store.AllowStorageMismatch = cfg.AllowStorageMismatch
	return store
}

func seedLibraryDefaults(ctx context.Context, settingsStore *settings.SettingsStore) {
	seedRenderer := shadowfs.NewSchemaRenderer()
	librarySeedDefaults := make(map[string]string, len(shadowfs.UserFacingFileTypes))
	for _, ft := range shadowfs.UserFacingFileTypes {
		librarySeedDefaults["library.default_schema."+ft] = seedRenderer.DefaultSchema(ft)
	}
	if err := settings.ApplySeedsIfMissing(ctx, settingsStore, librarySeedDefaults); err != nil {
		slog.Error("startup: ApplySeedsIfMissing failed", "error", err)
	}
}

func storageCheckOptions(cfg *config.Config) (shadowfs.StorageCheck, error) {
	volumes, err := tasks.ParseVolumes(cfg.TaskVolumes)
	if err != nil {
		return shadowfs.StorageCheck{}, err
	}
	return shadowfs.StorageCheck{SkipLocal: !slices.Contains(volumes, tasks.VolumeLibrary), AllowMismatch: cfg.AllowStorageMismatch}, nil
}

// The server and offline import must agree before either can write files.
func storageReady(ctx context.Context, cfg *config.Config, store *shadowfs.UnifiedShadowFS) error {
	opts, err := storageCheckOptions(cfg)
	if err != nil {
		return err
	}
	return store.CheckStorage(ctx, opts)
}

func storageFailure(cfg *config.Config, err error, retry string) error {
	if !errors.Is(err, shadowfs.ErrBucketUnreachable) || cfg.StorageMode != "s3-local-garage" {
		return err
	}
	return fmt.Errorf("%w. For a fresh bundled installation, run ./scripts/init-garage.sh --start, then %s", err, retry)
}
