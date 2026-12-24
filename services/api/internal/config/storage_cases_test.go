package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// composeFallbacks mirrors the nested defaults docker-compose.yml passes to the
// API; the setup tests check these lines of the file.
var composeFallbacks = map[string]string{
	"S3_ENDPOINT":   "GARAGE_ENDPOINT",
	"S3_ACCESS_KEY": "GARAGE_ACCESS_KEY",
	"S3_SECRET_KEY": "GARAGE_SECRET_KEY",
}

// TestStorageCases checks Load against the table that also checks the storage
// rules of the setup scripts.
func TestStorageCases(t *testing.T) {
	table, err := os.ReadFile("testdata/storage_cases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	cases := 0
	for line := range strings.Lines(string(table)) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		for i, field := range fields {
			if field == "" {
				t.Fatalf("empty field in %q", line)
			}
			if field == "-" {
				fields[i] = ""
			}
		}
		if len(fields) != 11 {
			t.Fatalf("%d fields, want 11: %q", len(fields), line)
		}
		cases++
		t.Run(fields[0], func(t *testing.T) { checkStorageCase(t, fields[1], fields[2], fields[3:]) })
	}
	if cases == 0 {
		t.Fatal("no storage cases")
	}
}

func checkStorageCase(t *testing.T, settings, result string, want []string) {
	withBaseEnv(t)
	for _, key := range []string{"STORAGE_BACKEND", "GARAGE_ENDPOINT", "S3_BUCKET"} {
		t.Setenv(key, "")
	}
	if settings != "" {
		for setting := range strings.SplitSeq(settings, ";") {
			key, value, found := strings.Cut(setting, "=")
			if !found {
				t.Fatalf("setting without =: %q", setting)
			}
			if text, isFile := strings.CutPrefix(value, "@"); isFile {
				value = filepath.Join(t.TempDir(), key)
				if err := os.WriteFile(value, []byte(text+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(key, value)
		}
	}
	for key, fallback := range composeFallbacks {
		if os.Getenv(key) == "" {
			t.Setenv(key, os.Getenv(fallback))
		}
	}

	cfg, err := Load()
	switch result {
	case "accept":
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
	case "reject", "incomplete":
		if err == nil {
			t.Fatal("Load accepted the settings")
		}
		if missing := strings.Contains(err.Error(), "is required"); missing != (result == "incomplete") {
			t.Fatalf("Load: %v, want result %s", err, result)
		}
		return
	default:
		t.Fatalf("unknown result %q", result)
	}
	got := []string{
		cfg.StorageMode, cfg.S3Endpoint, cfg.S3Region, strconv.FormatBool(cfg.S3ForcePathStyle),
		strings.Join([]string{cfg.S3Bucket, cfg.S3BucketExports, cfg.S3BucketImports, cfg.S3BucketOfflineMap}, ","),
		cfg.S3ExportsPrefix + "," + cfg.S3ImportsPrefix, cfg.S3AccessKey, cfg.S3SecretKey,
	}
	for i, name := range []string{"mode", "endpoint", "region", "path style", "buckets", "prefixes", "access key", "secret key"} {
		if got[i] != want[i] {
			t.Errorf("%s = %q, want %q", name, got[i], want[i])
		}
	}
	if wantBackend := map[bool]string{true: "local", false: "s3"}[want[0] == "local"]; cfg.StorageBackend != wantBackend {
		t.Errorf("backend = %q, want %q", cfg.StorageBackend, wantBackend)
	}
}
