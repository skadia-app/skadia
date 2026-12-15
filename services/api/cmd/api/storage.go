package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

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
	return shadowfs.NewUnifiedShadowFS(pool, b.local, b.s3, target,
		cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), settingsStore,
		cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
		cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)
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

// Fail before imports can write to an unreachable target and lose media.
func storageReady(cfg *config.Config, store *shadowfs.UnifiedShadowFS) bool {
	slog.Info("shadowfs: unified backend active", "target", cfg.StorageBackend)
	if cfg.StorageBackend == "s3" && store.S3Configured() {
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer pingCancel()
		if err := store.PingS3(pingCtx); err != nil {
			slog.Error("STORAGE_BACKEND=s3 but S3 is unreachable — refusing to start (would cause silent data loss on imports)", "error", err)
			if cfg.StorageMode == "s3-local-garage" {
				slog.Error("local Garage S3 is selected: a fresh Garage has no layout, buckets, or access key until it is initialized — run ./scripts/init-garage.sh --start, then restart the api service")
			}
			return false
		}
		slog.Info("shadowfs: S3 connectivity verified", "endpoint", cfg.S3Endpoint, "bucket", cfg.S3Bucket)
	}
	return true
}
