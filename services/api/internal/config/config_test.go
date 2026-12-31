package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

func withBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://skadia:skadia@localhost:5432/skadia_test?sslmode=disable")
	t.Setenv("APP_URL", "http://localhost:5173")
	t.Setenv("JWT_SECRET", strings.Repeat("test-jwt-secret-", 3))
	t.Setenv("STORAGE_BACKEND", "local")
	t.Setenv("SKADIA_STORAGE_MODE", "")
	t.Setenv("SKADIA_DEPLOYMENT_PROFILE", "")
	t.Setenv("SKADIA_S3_PROVIDER", "")
	t.Setenv("SKADIA_REPLICA_COUNT", "")
	t.Setenv("SKADIA_SHARED_STORAGE", "")
	t.Setenv("GDPR_ARTIFACT_BACKEND", "")
	t.Setenv("EXPORTS_BASE_PATH", "")
	t.Setenv("IMPORTS_BASE_PATH", "")
	t.Setenv("S3_BUCKET_EXPORTS", "")
	t.Setenv("S3_BUCKET_IMPORTS", "")
	t.Setenv("S3_EXPORTS_PREFIX", "")
	t.Setenv("S3_IMPORTS_PREFIX", "")
	t.Setenv("S3_ENDPOINT", "")
	t.Setenv("S3_ACCESS_KEY", "")
	t.Setenv("S3_ACCESS_KEY_FILE", "")
	t.Setenv("S3_SECRET_KEY", "")
	t.Setenv("S3_SECRET_KEY_FILE", "")
	t.Setenv("GARAGE_ACCESS_KEY", "")
	t.Setenv("GARAGE_ACCESS_KEY_FILE", "")
	t.Setenv("GARAGE_SECRET_KEY", "")
	t.Setenv("GARAGE_SECRET_KEY_FILE", "")
	t.Setenv("S3_REGION", "")
	t.Setenv("S3_FORCE_PATH_STYLE", "")
	t.Setenv("GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES", "")
	t.Setenv("GDPR_EXPORT_PART_TARGET_BYTES", "")
	t.Setenv("GDPR_EXPORT_PART_WARN_BYTES", "")
	t.Setenv("GDPR_MULTIPART_MAX_PARTS", "")
	t.Setenv("GDPR_ARTIFACT_LOCAL_QUOTA_BYTES", "")
	t.Setenv("GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES", "")
	t.Setenv("GDPR_ARTIFACT_USER_ACTIVE_BYTES", "")
	t.Setenv("GDPR_ARTIFACT_S3_QUOTA_BYTES", "")
	t.Setenv("GDPR_IMPORT_STAGING_QUOTA_BYTES", "")
	t.Setenv("BACKGROUND_JOB_RETENTION_DAYS", "")
	t.Setenv("BACKGROUND_JOB_REPORT_RETENTION_DAYS", "")
	t.Setenv("SKADIA_OSM_INDEX_MAINTENANCE", "")
	t.Setenv("SKADIA_ACCOUNT_MODE", "")
	t.Setenv("SKADIA_TASK_WORKER", "")
	t.Setenv("SKADIA_TASK_VOLUMES", "")
	t.Setenv("OFFLINE_MAP_DIR", "")
	t.Setenv("OFFLINE_MAP_STORE", "")
	t.Setenv("S3_BUCKET_OFFLINE_MAP", "")
	t.Setenv("OFFLINE_MAP_UPSTREAM_URL", "")
	t.Setenv("LEASE_JOB_CONCURRENCY", "")
}

func TestLoadAccountMode(t *testing.T) {
	withBaseEnv(t)
	for value, want := range map[string]dbaccount.Mode{
		"": dbaccount.Off, "off": dbaccount.Off, " report ": dbaccount.Report, "Strict": dbaccount.Strict,
	} {
		t.Setenv("SKADIA_ACCOUNT_MODE", value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if cfg.AccountMode != want {
			t.Errorf("%q = %s, want %s", value, cfg.AccountMode, want)
		}
	}
	for _, value := range []string{"on", "strict,report"} {
		t.Setenv("SKADIA_ACCOUNT_MODE", value)
		want := fmt.Sprintf("SKADIA_ACCOUNT_MODE must be 'off', 'report', or 'strict', got %q", value)
		if _, err := Load(); err == nil || err.Error() != want {
			t.Errorf("%q: %v, want %s", value, err, want)
		}
	}
}

func TestLoadServerLogins(t *testing.T) {
	withBaseEnv(t)
	const owner, server, maps = "postgres://owner:c-secret@localhost/synthetic", "postgres://api:a-secret@localhost/synthetic", "postgres://maps:b-secret@localhost/synthetic"
	const ml = "postgres://ml:d-secret@localhost/synthetic"
	for _, tc := range []struct {
		name, owner, server, maps, ml, allowed, mode string
		want                                         string
	}{
		{name: "none", owner: owner},
		{name: "nothing", want: "DATABASE_URL is required"},
		{name: "both", owner: owner, server: server, maps: maps, allowed: "1", mode: "strict"},
		{name: "with the ML service", owner: owner, server: server, maps: maps, ml: ml, allowed: "1", mode: "strict"},
		{name: "only the ML service", owner: owner, ml: ml, allowed: "1", mode: "strict", want: "have to be set together"},
		{name: "without the setup", server: server, maps: maps, allowed: "1", mode: "strict"},
		{name: "no maps", owner: owner, server: server, allowed: "1", mode: "strict", want: "have to be set together"},
		{name: "no server", owner: owner, maps: maps, allowed: "1", mode: "strict", want: "have to be set together"},
		{name: "not released", owner: owner, server: server, maps: maps, mode: "strict", want: "not supported yet"},
		{name: "unbound", owner: owner, server: server, maps: maps, allowed: "1", mode: "report", want: "need SKADIA_ACCOUNT_MODE=strict"},
		{name: "owner", owner: owner, server: owner, maps: maps, allowed: "1", mode: "strict", want: "different logins"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range map[string]string{"DATABASE_URL": tc.owner, "API_DATABASE_URL": tc.server, "MAPWORK_DATABASE_URL": tc.maps, "ML_DATABASE_URL": tc.ml,
				ownLoginsTestEnv: tc.allowed, "SKADIA_ACCOUNT_MODE": tc.mode} {
				t.Setenv(key, value)
			}
			cfg, err := Load()
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
					t.Fatalf("got %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := DatabaseLogins{Setup: tc.owner, Server: tc.server, Maps: tc.maps, ML: tc.ml, Readonly: cfg.Database.Readonly, Tiles: cfg.Database.Tiles}
			if tc.server == "" {
				want.Server, want.Maps = owner, owner
			}
			if cfg.Database != want || cfg.Database.OwnLogins() != (tc.server != "") {
				t.Error("unexpected logins")
			}
		})
	}
}

func TestLoadTaskWorkerEnv(t *testing.T) {
	withBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskWorker != "" || cfg.TaskVolumes != "" {
		t.Fatalf("defaults = %q/%q, want empty", cfg.TaskWorker, cfg.TaskVolumes)
	}
	t.Setenv("SKADIA_TASK_WORKER", " none ")
	t.Setenv("SKADIA_TASK_VOLUMES", "osm, dem ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskWorker != "none" || cfg.TaskVolumes != "osm, dem" {
		t.Fatalf("values = %q/%q, want trimmed raw values", cfg.TaskWorker, cfg.TaskVolumes)
	}
}

func TestLoadLeaseJobConcurrency(t *testing.T) {
	withBaseEnv(t)
	for raw, want := range map[string]int{"": DefaultLeaseJobConcurrency, "2": 2, " 6 ": 6, "64": MaxLeaseJobConcurrency} {
		t.Setenv("LEASE_JOB_CONCURRENCY", raw)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load with %q: %v", raw, err)
		}
		if cfg.LeaseJobConcurrency != want {
			t.Fatalf("LEASE_JOB_CONCURRENCY=%q -> %d, want %d", raw, cfg.LeaseJobConcurrency, want)
		}
	}
	// One slot always stays free for short jobs: fewer than two is refused.
	for _, raw := range []string{"0", "1", "-2", "65", "two", "2.5"} {
		t.Setenv("LEASE_JOB_CONCURRENCY", raw)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "LEASE_JOB_CONCURRENCY") {
			t.Fatalf("Load with %q: err = %v, want a LEASE_JOB_CONCURRENCY error", raw, err)
		}
	}
}

func TestLoadOSMIndexMaintenance(t *testing.T) {
	withBaseEnv(t)
	for raw, want := range map[string]bool{"": true, "on": true, " ON ": true, "true": true, "off": false, "false": false} {
		t.Setenv("SKADIA_OSM_INDEX_MAINTENANCE", raw)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load with %q: %v", raw, err)
		}
		if cfg.OSMIndexMaintenance != want {
			t.Fatalf("SKADIA_OSM_INDEX_MAINTENANCE=%q -> %t, want %t", raw, cfg.OSMIndexMaintenance, want)
		}
	}
	t.Setenv("SKADIA_OSM_INDEX_MAINTENANCE", "sometimes")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SKADIA_OSM_INDEX_MAINTENANCE") {
		t.Fatalf("Load with invalid value: err = %v", err)
	}
}

func TestLoadBackgroundJobRetentionDays(t *testing.T) {
	withBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackgroundJobRetentionDays != DefaultBackgroundJobRetentionDays ||
		cfg.BackgroundJobReportRetentionDays != DefaultBackgroundJobReportRetentionDays {
		t.Fatalf("default retention = %d/%d, want %d/%d",
			cfg.BackgroundJobRetentionDays, cfg.BackgroundJobReportRetentionDays,
			DefaultBackgroundJobRetentionDays, DefaultBackgroundJobReportRetentionDays)
	}

	for _, key := range []string{"BACKGROUND_JOB_RETENTION_DAYS", "BACKGROUND_JOB_REPORT_RETENTION_DAYS"} {
		t.Run(key, func(t *testing.T) {
			withBaseEnv(t)
			get := func(cfg *Config) int {
				if key == "BACKGROUND_JOB_RETENTION_DAYS" {
					return cfg.BackgroundJobRetentionDays
				}
				return cfg.BackgroundJobReportRetentionDays
			}
			for raw, want := range map[string]int{" 7 ": 7, "0": 0, "36500": MaxBackgroundJobRetentionDays} {
				t.Setenv(key, raw)
				cfg, err := Load()
				if err != nil {
					t.Fatalf("Load with %q: %v", raw, err)
				}
				if got := get(cfg); got != want {
					t.Fatalf("%s=%q -> %d, want %d", key, raw, got, want)
				}
			}
			for _, raw := range []string{"-3", "36501", "9223372036854775807", "99999999999999999999", "30d", "1.5"} {
				t.Setenv(key, raw)
				if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
					t.Fatalf("Load with %q: err = %v, want %s error", raw, err, key)
				}
			}
		})
	}
}

func TestLoadReplicaStorageSafetyDefaultsToUnknownWithoutDeploymentInputs(t *testing.T) {
	withBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIReplicaCount != 0 || cfg.SharedStorage != "unknown" {
		t.Fatalf("replica/shared defaults = %d/%q, want 0/unknown", cfg.APIReplicaCount, cfg.SharedStorage)
	}
}

func TestLoadReplicaStorageSafetyUsesExplicitComposeInputs(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_REPLICA_COUNT", "1")
	t.Setenv("SKADIA_SHARED_STORAGE", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIReplicaCount != 1 || cfg.SharedStorage != "false" {
		t.Fatalf("replica/shared inputs = %d/%q, want 1/false", cfg.APIReplicaCount, cfg.SharedStorage)
	}
}

func TestLoadRejectsInvalidSharedStorage(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_SHARED_STORAGE", "maybe")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "SKADIA_SHARED_STORAGE") {
		t.Fatalf("err = %v, want shared-storage validation", err)
	}
}

func TestLoadDeploymentProfileDefaultsToFullLegacy(t *testing.T) {
	withBaseEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DeploymentProfile != "full" {
		t.Fatalf("DeploymentProfile = %q, want full", cfg.DeploymentProfile)
	}
	if cfg.DeploymentProfileSource != "implicit_legacy" {
		t.Fatalf("DeploymentProfileSource = %q, want implicit_legacy", cfg.DeploymentProfileSource)
	}
}

func TestLoadDeploymentProfileExplicitCore(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_DEPLOYMENT_PROFILE", "core")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DeploymentProfile != "core" {
		t.Fatalf("DeploymentProfile = %q, want core", cfg.DeploymentProfile)
	}
	if cfg.DeploymentProfileSource != "env" {
		t.Fatalf("DeploymentProfileSource = %q, want env", cfg.DeploymentProfileSource)
	}
}

func TestLoadDeploymentProfileExplicitFull(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_DEPLOYMENT_PROFILE", "full")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DeploymentProfile != "full" {
		t.Fatalf("DeploymentProfile = %q, want full", cfg.DeploymentProfile)
	}
	if cfg.DeploymentProfileSource != "env" {
		t.Fatalf("DeploymentProfileSource = %q, want env", cfg.DeploymentProfileSource)
	}
}

func TestLoadRejectsInvalidDeploymentProfile(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_DEPLOYMENT_PROFILE", "lite")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted invalid SKADIA_DEPLOYMENT_PROFILE")
	}
}

func TestLoadGDPRArtifactDefaults(t *testing.T) {
	withBaseEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GDPRArtifactBackend != "auto" {
		t.Fatalf("GDPRArtifactBackend = %q", cfg.GDPRArtifactBackend)
	}
	if cfg.ExportsBasePath != "/data/exports" {
		t.Fatalf("ExportsBasePath = %q", cfg.ExportsBasePath)
	}
	if cfg.ImportsBasePath != "/data/imports" {
		t.Fatalf("ImportsBasePath = %q", cfg.ImportsBasePath)
	}
	if cfg.S3BucketExports != "skadia-exports" || cfg.S3BucketImports != "skadia-imports" {
		t.Fatalf("S3 buckets = %q/%q", cfg.S3BucketExports, cfg.S3BucketImports)
	}
	if cfg.S3ExportsPrefix != "gdpr/exports" || cfg.S3ImportsPrefix != "gdpr/imports" {
		t.Fatalf("S3 prefixes = %q/%q", cfg.S3ExportsPrefix, cfg.S3ImportsPrefix)
	}
}

func TestLoadS3DefaultsMatchComposeSetupAndML(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "http://garage:3900")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	t.Setenv("S3_BUCKET", "")
	t.Setenv("S3_REGION", "")
	t.Setenv("S3_FORCE_PATH_STYLE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.S3Bucket != "skadia-originals" {
		t.Fatalf("S3Bucket = %q, want skadia-originals", cfg.S3Bucket)
	}
	if cfg.S3Region != "us-east-1" {
		t.Fatalf("S3Region = %q, want us-east-1", cfg.S3Region)
	}
	if cfg.StorageMode != "s3-local-garage" {
		t.Fatalf("StorageMode = %q, want s3-local-garage", cfg.StorageMode)
	}
	if !cfg.S3ForcePathStyle {
		t.Fatalf("S3ForcePathStyle = false, want true for local Garage endpoint")
	}
}

func TestLoadExternalS3DoesNotForcePathStyleWhenUnset(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.invalid")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	t.Setenv("S3_REGION", "test-region")
	t.Setenv("S3_FORCE_PATH_STYLE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.StorageMode != "s3-external" {
		t.Fatalf("StorageMode = %q, want s3-external", cfg.StorageMode)
	}
	if cfg.S3ForcePathStyle {
		t.Fatalf("S3ForcePathStyle = true, want false for external S3 unless explicitly configured")
	}
}

func TestLoadRejectsExternalS3WithoutRegion(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.invalid")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	t.Setenv("S3_REGION", "")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted s3-external without S3_REGION")
	}
}

func TestLoadRejectsExternalS3WithOnlyGarageCredentials(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.invalid")
	t.Setenv("S3_REGION", "test-region")
	t.Setenv("GARAGE_ACCESS_KEY", "stale-garage-access")
	t.Setenv("GARAGE_SECRET_KEY", "stale-garage-secret")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted s3-external with only GARAGE_* credentials")
	}
}

func TestLoadExternalS3AcceptsExplicitS3CredentialFiles(t *testing.T) {
	accessFile := t.TempDir() + "/s3_access_key"
	secretFile := t.TempDir() + "/s3_secret_key"
	if err := os.WriteFile(accessFile, []byte("external-access\n"), 0o600); err != nil {
		t.Fatalf("write access file: %v", err)
	}
	if err := os.WriteFile(secretFile, []byte("external-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.invalid")
	t.Setenv("S3_REGION", "test-region")
	t.Setenv("S3_ACCESS_KEY_FILE", accessFile)
	t.Setenv("S3_SECRET_KEY_FILE", secretFile)
	t.Setenv("GARAGE_ACCESS_KEY", "stale-garage-access")
	t.Setenv("GARAGE_SECRET_KEY", "stale-garage-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.S3AccessKey != "external-access" || cfg.S3SecretKey != "external-secret" {
		t.Fatalf("S3 credentials = %q/%q, want S3 *_FILE values", cfg.S3AccessKey, cfg.S3SecretKey)
	}
}

func TestLoadLocalGarageAcceptsGarageCredentialFallback(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("GARAGE_ACCESS_KEY", "garage-access")
	t.Setenv("GARAGE_SECRET_KEY", "garage-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.S3AccessKey != "garage-access" || cfg.S3SecretKey != "garage-secret" {
		t.Fatalf("S3 credentials = %q/%q, want GARAGE_* fallback", cfg.S3AccessKey, cfg.S3SecretKey)
	}
}

func TestLoadRejectsExternalS3WithGarageEndpoint(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "http://garage:3900")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	t.Setenv("S3_REGION", "test-region")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted s3-external with local Garage endpoint")
	}
}

func TestLoadDerivesStorageModeFromLegacyProvider(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "")
	t.Setenv("SKADIA_S3_PROVIDER", "local-garage")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.StorageMode != "s3-local-garage" {
		t.Fatalf("StorageMode = %q, want s3-local-garage", cfg.StorageMode)
	}
	if cfg.S3Endpoint != "http://garage:3900" {
		t.Fatalf("S3Endpoint = %q, want local Garage default", cfg.S3Endpoint)
	}
}

func TestLoadRejectsContradictoryStorageModeAndBackend(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "local")
	t.Setenv("S3_REGION", "test-region")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted s3-external with STORAGE_BACKEND=local")
	}
}

func TestLoadRejectsInvalidGDPRArtifactBackend(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("GDPR_ARTIFACT_BACKEND", "ftp")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted invalid GDPR_ARTIFACT_BACKEND")
	}
}

func TestLoadRejectsSameS3BucketWithoutDistinctPrefixes(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("S3_BUCKET_EXPORTS", "skadia-artifacts")
	t.Setenv("S3_BUCKET_IMPORTS", "skadia-artifacts")
	t.Setenv("S3_EXPORTS_PREFIX", "gdpr")
	t.Setenv("S3_IMPORTS_PREFIX", "staging/../gdpr")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted identical S3 artifact bucket/prefix")
	}
}

func TestLoadParsesGDPRArtifactLimits(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES", "1024")
	t.Setenv("GDPR_EXPORT_PART_TARGET_BYTES", "2048")
	t.Setenv("GDPR_EXPORT_PART_WARN_BYTES", "4096")
	t.Setenv("GDPR_MULTIPART_MAX_PARTS", "17")
	t.Setenv("GDPR_ARTIFACT_LOCAL_QUOTA_BYTES", "100000")
	t.Setenv("GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES", "200000")
	t.Setenv("GDPR_ARTIFACT_USER_ACTIVE_BYTES", "300000")
	t.Setenv("GDPR_ARTIFACT_S3_QUOTA_BYTES", "400000")
	t.Setenv("GDPR_IMPORT_STAGING_QUOTA_BYTES", "500000")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GDPRExportMultipartThresholdBytes != 1024 ||
		cfg.GDPRExportPartTargetBytes != 2048 ||
		cfg.GDPRExportPartWarnBytes != 4096 ||
		cfg.GDPRMultipartMaxParts != 17 ||
		cfg.GDPRArtifactLocalQuotaBytes != 100000 ||
		cfg.GDPRArtifactLocalMinFreeBytes != 200000 ||
		cfg.GDPRArtifactUserActiveBytes != 300000 ||
		cfg.GDPRArtifactS3QuotaBytes != 400000 ||
		cfg.GDPRImportStagingQuotaBytes != 500000 {
		t.Fatalf("parsed limits unexpected: %#v", cfg)
	}
}

func TestLoadRejectsUnsafeLocalCapacityDefaults(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("GDPR_ARTIFACT_BACKEND", "local")
	t.Setenv("GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES", "0")

	if _, err := Load(); err == nil {
		t.Fatal("Load accepted local artifact backend without min-free guard")
	}
}

func TestLoadTrustedProxyCIDRsValidation(t *testing.T) {
	t.Run("accepts valid CIDRs and bare IPs", func(t *testing.T) {
		withBaseEnv(t)
		t.Setenv("TRUSTED_PROXY_CIDRS", "127.0.0.1, ::1, 10.89.0.2/32, fd00::/8")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load rejected valid TRUSTED_PROXY_CIDRS: %v", err)
		}
		if cfg.TrustedProxyCIDRs != "127.0.0.1, ::1, 10.89.0.2/32, fd00::/8" {
			t.Fatalf("TrustedProxyCIDRs = %q", cfg.TrustedProxyCIDRs)
		}
	})

	for _, bad := range []string{
		"10.89.0.0/33",
		"10.89.0.0/16;127.0.0.1",
		"[::1]",
		"0.0.0.0/0",
		"::/0",
		"::ffff:0.0.0.0/96",
		"fe80::1%eth0",
	} {
		t.Run("rejects "+bad, func(t *testing.T) {
			withBaseEnv(t)
			t.Setenv("TRUSTED_PROXY_CIDRS", bad)

			if _, err := Load(); err == nil {
				t.Fatalf("Load accepted invalid TRUSTED_PROXY_CIDRS=%q", bad)
			}
		})
	}
}

func TestLoadOfflineMapDefaults(t *testing.T) {
	withBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OfflineMapDir != "/data/offline-map" {
		t.Fatalf("OfflineMapDir = %q", cfg.OfflineMapDir)
	}
	if cfg.OfflineMapStore != "auto" || cfg.OfflineMapStoreKind() != "local" {
		t.Fatalf("OfflineMapStore = %q resolves to %q, want auto -> local", cfg.OfflineMapStore, cfg.OfflineMapStoreKind())
	}
	if cfg.S3BucketOfflineMap != "skadia-offline-map" {
		t.Fatalf("S3BucketOfflineMap = %q", cfg.S3BucketOfflineMap)
	}
	if cfg.OfflineMapUpstreamURL != DefaultOfflineMapUpstreamURL {
		t.Fatalf("OfflineMapUpstreamURL = %q", cfg.OfflineMapUpstreamURL)
	}
}

func TestLoadOfflineMapOverrides(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("OFFLINE_MAP_DIR", "/srv/maps/../offline/")
	t.Setenv("OFFLINE_MAP_STORE", "LOCAL")
	t.Setenv("S3_BUCKET_OFFLINE_MAP", " my-maps ")
	t.Setenv("OFFLINE_MAP_UPSTREAM_URL", "http://127.0.0.1:9000/builds/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OfflineMapDir != "/srv/offline" {
		t.Fatalf("OfflineMapDir = %q, want cleaned path", cfg.OfflineMapDir)
	}
	if cfg.OfflineMapStore != "local" || cfg.S3BucketOfflineMap != "my-maps" {
		t.Fatalf("store/bucket = %q/%q", cfg.OfflineMapStore, cfg.S3BucketOfflineMap)
	}
	if cfg.OfflineMapUpstreamURL != "http://127.0.0.1:9000/builds" {
		t.Fatalf("OfflineMapUpstreamURL = %q, want trailing slash trimmed", cfg.OfflineMapUpstreamURL)
	}
}

func TestLoadOfflineMapStoreAutoRule(t *testing.T) {
	// bundled object store: auto resolves to the bucket
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "http://garage:3900")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("garage: %v", err)
	}
	if cfg.OfflineMapStoreKind() != "s3" {
		t.Fatalf("auto with bundled object store = %q, want s3", cfg.OfflineMapStoreKind())
	}
	t.Setenv("OFFLINE_MAP_STORE", "local")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("garage + local: %v", err)
	}
	if cfg.OfflineMapStoreKind() != "local" {
		t.Fatalf("explicit local = %q", cfg.OfflineMapStoreKind())
	}

	// external S3 backend: auto stays local, s3 is opt-in
	withBaseEnv(t)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.test")
	t.Setenv("S3_ACCESS_KEY", "test-access")
	t.Setenv("S3_SECRET_KEY", "test-secret")
	t.Setenv("S3_REGION", "test-region")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("external: %v", err)
	}
	if cfg.OfflineMapStoreKind() != "local" {
		t.Fatalf("auto with external S3 = %q, want local", cfg.OfflineMapStoreKind())
	}
	t.Setenv("OFFLINE_MAP_STORE", "s3")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("external + s3: %v", err)
	}
	if cfg.OfflineMapStoreKind() != "s3" {
		t.Fatalf("explicit s3 = %q", cfg.OfflineMapStoreKind())
	}
}

func TestLoadOfflineMapRejectsInvalid(t *testing.T) {
	cases := map[string]map[string]string{
		"unknown store":        {"OFFLINE_MAP_STORE": "nfs"},
		"relative dir":         {"OFFLINE_MAP_DIR": "offline-map"},
		"root dir":             {"OFFLINE_MAP_DIR": "/"},
		"upstream without url": {"OFFLINE_MAP_UPSTREAM_URL": "build-host"},
		"upstream ftp":         {"OFFLINE_MAP_UPSTREAM_URL": "ftp://example.test"},
		"upstream query":       {"OFFLINE_MAP_UPSTREAM_URL": "https://example.test/?a=1"},
		// s3 needs an endpoint and the key pair, like STORAGE_BACKEND=s3
		"s3 without endpoint": {"OFFLINE_MAP_STORE": "s3", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "b"},
		"s3 without keys":     {"OFFLINE_MAP_STORE": "s3", "S3_ENDPOINT": "https://s3.example.test"},
		"s3 without secret":   {"OFFLINE_MAP_STORE": "s3", "S3_ENDPOINT": "https://s3.example.test", "S3_ACCESS_KEY": "a"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			withBaseEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatal("Load accepted the configuration")
			}
		})
	}
}

func TestLoadEncryptionKeys(t *testing.T) {
	withBaseEnv(t)
	key := func(pair string) string { return strings.Repeat(pair, 32) }
	place := secretstore.Setting("smtp.password")
	sealed := func(pair string) string {
		ring, err := secretstore.NewRing(secretstore.Keys{Current: key(pair)})
		if err != nil {
			t.Fatal(err)
		}
		value, err := ring.Seal(place, "secret")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	file := func(content string) string {
		path := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	retired := []string{"SETTINGS_ENCRYPTION_KEY", "OAUTH_ENCRYPTION_KEY", "LLM_ENCRYPTION_KEY", "KOMOOT_ENCRYPTION_KEY"}
	for _, variable := range append(retired, "ENCRYPTION_KEY", "ENCRYPTION_KEY_PREVIOUS") {
		t.Setenv(variable, "")
		t.Setenv(variable+"_FILE", "")
	}
	for name, tc := range map[string]struct {
		env     map[string]string
		reads   []string
		canSeal bool
	}{
		"none":           {nil, nil, false},
		"the key":        {map[string]string{"ENCRYPTION_KEY": key("01")}, []string{"01"}, true},
		"from a file":    {map[string]string{"ENCRYPTION_KEY_FILE": file(key("01") + "\n")}, []string{"01"}, true},
		"previous":       {map[string]string{"ENCRYPTION_KEY": key("01"), "ENCRYPTION_KEY_PREVIOUS": key("02") + ", " + key("03") + ","}, []string{"01", "02", "03"}, true},
		"previous, file": {map[string]string{"ENCRYPTION_KEY": key("01"), "ENCRYPTION_KEY_PREVIOUS_FILE": file(key("02") + "\n" + key("03") + "\n")}, []string{"01", "02", "03"}, true},
		"only previous":  {map[string]string{"ENCRYPTION_KEY_PREVIOUS": key("02")}, []string{"02"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for variable, value := range tc.env {
				t.Setenv(variable, value)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Secrets.CanSeal() != tc.canSeal {
				t.Errorf("can store values: %t", cfg.Secrets.CanSeal())
			}
			for _, pair := range []string{"01", "02", "03"} {
				got, err := cfg.Secrets.Open(place, sealed(pair))
				if want := slices.Contains(tc.reads, pair); want != (err == nil && got == "secret") {
					t.Errorf("key %s: got %q, %v", pair, got, err)
				}
			}
		})
	}
	for _, name := range retired {
		for _, variable := range []string{name, name + "_FILE"} {
			t.Run(variable, func(t *testing.T) {
				t.Setenv("ENCRYPTION_KEY_PREVIOUS", key("03"))
				target, value := "ENCRYPTION_KEY", key("01")
				if strings.HasSuffix(variable, "_FILE") {
					target = "ENCRYPTION_KEY_FILE"
					value = filepath.Join(t.TempDir(), "not-mounted")
					t.Setenv(name, key("01"))
				}
				t.Setenv(variable, value)
				_, err := Load()
				want := "set " + target + " to the value of " + variable
				if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), value) {
					t.Fatal("expected an upgrade instruction without the retired variable's value")
				}
				t.Setenv("ENCRYPTION_KEY_FILE", file(key("02")))
				cfg, err := Load()
				if err != nil {
					t.Fatal(err)
				}
				if !cfg.Secrets.CanSeal() || len(cfg.Secrets.Keys()) != 2 {
					t.Fatal("expected only the current and previous keys")
				}
				if _, err := cfg.Secrets.Open(place, sealed("01")); err == nil {
					t.Fatal("read with a retired key")
				}
			})
		}
	}
	t.Setenv("ENCRYPTION_KEY", "not a key")
	if _, err := Load(); err == nil || !strings.HasPrefix(err.Error(), "ENCRYPTION_KEY must be") {
		t.Errorf("got %v", err)
	}
}

func TestAllowStorageMismatch(t *testing.T) {
	withBaseEnv(t)
	for _, raw := range []string{"", "yes", "TRUE", "false", "true"} {
		t.Setenv("SKADIA_ALLOW_STORAGE_MISMATCH", raw)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.AllowStorageMismatch != (raw == "true") {
			t.Errorf("unexpected override for %q", raw)
		}
	}
}
