package config

import (
	"os"
	"testing"
)

func TestLoadAgentDefaults(t *testing.T) {
	const owner = "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable"
	const reader = "postgres://skadia_readonly:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable"
	t.Setenv("DATABASE_URL", owner)
	t.Setenv("READONLY_DATABASE_URL", reader)
	t.Setenv("TILES_DATABASE_URL", "postgres://tiles")
	t.Setenv("LLM_CONTEXT_WINDOW", "")
	t.Setenv("LLM_ALLOWED_ENDPOINTS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if want := (DatabaseLogins{Setup: owner, Server: owner, Maps: owner, Readonly: reader, Tiles: "postgres://tiles"}); cfg.Database != want {
		t.Fatal("the logins do not follow the environment")
	}
	if cfg.LLMContextWindow != 8000 {
		t.Fatalf("LLMContextWindow = %d, want 8000", cfg.LLMContextWindow)
	}
	if cfg.LLMAllowedEndpointsErr != nil {
		t.Fatalf("LLMAllowedEndpointsErr = %v, want nil", cfg.LLMAllowedEndpointsErr)
	}
	if cfg.LLMEndpointPolicy == nil {
		t.Fatal("LLMEndpointPolicy is nil, want initialized empty policy")
	}
}

func TestLoadLLMAllowedEndpointsValidAndInvalid(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable")
	t.Setenv("LLM_ALLOWED_ENDPOINTS", "host.containers.internal:8181,192.168.1.50:11434,10.0.10.0/24:8000")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load valid allowlist: %v", err)
	}
	if cfg.LLMAllowedEndpointsErr != nil {
		t.Fatalf("LLMAllowedEndpointsErr = %v, want nil", cfg.LLMAllowedEndpointsErr)
	}
	if cfg.LLMEndpointPolicy == nil {
		t.Fatal("LLMEndpointPolicy is nil")
	}

	// Invalid entry records LLMAllowedEndpointsErr without aborting Load() so
	// maintenance subcommands can still run.
	t.Setenv("LLM_ALLOWED_ENDPOINTS", "postgres:5432")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load invalid allowlist should not fail Load directly: %v", err)
	}
	if cfg.LLMAllowedEndpointsErr == nil {
		t.Fatal("LLMAllowedEndpointsErr = nil, want error for blocked internal service")
	}
}

func TestLoadMLCallbackSecretFile(t *testing.T) {
	secretFile := t.TempDir() + "/ml_callback_secret"
	if err := os.WriteFile(secretFile, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	t.Setenv("DATABASE_URL", "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable")
	t.Setenv("ML_CALLBACK_SECRET_FILE", secretFile)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MLCallbackSecret != "file-secret" {
		t.Fatalf("MLCallbackSecret = %q, want file-secret", cfg.MLCallbackSecret)
	}
}

func TestLoadMLLLMBrokerTokenOverridesCallbackSecret(t *testing.T) {
	brokerFile := t.TempDir() + "/ml_llm_broker_token"
	if err := os.WriteFile(brokerFile, []byte("broker-token\n"), 0o600); err != nil {
		t.Fatalf("write broker token file: %v", err)
	}
	t.Setenv("DATABASE_URL", "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable")
	t.Setenv("ML_CALLBACK_SECRET", "callback-secret")
	t.Setenv("ML_LLM_BROKER_TOKEN_FILE", brokerFile)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MLLLMBrokerToken != "broker-token" {
		t.Fatalf("MLLLMBrokerToken = %q, want broker-token", cfg.MLLLMBrokerToken)
	}
}

func TestLoadS3CredentialsFromDeprecatedGarageFiles(t *testing.T) {
	accessFile := t.TempDir() + "/garage_access_key"
	secretFile := t.TempDir() + "/garage_secret_key"
	if err := os.WriteFile(accessFile, []byte("garage-access\n"), 0o600); err != nil {
		t.Fatalf("write access file: %v", err)
	}
	if err := os.WriteFile(secretFile, []byte("garage-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	t.Setenv("DATABASE_URL", "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable")
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("GARAGE_ACCESS_KEY_FILE", accessFile)
	t.Setenv("GARAGE_SECRET_KEY_FILE", secretFile)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.S3AccessKey != "garage-access" {
		t.Fatalf("S3AccessKey = %q, want garage-access", cfg.S3AccessKey)
	}
	if cfg.S3SecretKey != "garage-secret" {
		t.Fatalf("S3SecretKey = %q, want garage-secret", cfg.S3SecretKey)
	}
}

func TestLoadMLServiceURLWithoutTrailingSlash(t *testing.T) {
	withBaseEnv(t)
	t.Setenv("ML_SERVICE_URL", "http://ml.example:8000/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MLServiceURL != "http://ml.example:8000" {
		t.Fatalf("MLServiceURL = %q", cfg.MLServiceURL)
	}
}
