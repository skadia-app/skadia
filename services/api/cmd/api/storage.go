package main

import (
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
