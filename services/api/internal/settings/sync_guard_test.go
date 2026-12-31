package settings

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// projectRoot resolves the repository root relative to this package.
func projectRoot(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}
	return abs
}

// TestEnvVarSync_ComposeVarsInEnvExample verifies that every ${VAR:-...} variable
// referenced in docker-compose.yml is also documented in .env.example,
// unless it is on the known-compose-only exception list.
func TestEnvVarSync_ComposeVarsInEnvExample(t *testing.T) {
	// Variables that live only in docker-compose.yml by design — they are either
	// internal Docker/Traefik plumbing, host-path overrides, _FILE secret-mount
	// variants (documented generically in .env.example), or internal feature flags.
	composeOnlyVars := map[string]bool{
		// Docker/Traefik infrastructure — not user-facing .env knobs
		"DOCKER_SOCKET":        true,
		"READONLY_PASSWORD":    true,
		"COMPOSE_PROFILES":     true,
		"COMPOSE_PROJECT_NAME": true,
		"TRAEFIK_ENTRYPOINT":   true,
		"ACME_EMAIL":           true,
		// Host bind-mount path overrides (documented as comments in .env.example)
		"SHADOW_FS_HOST_PATH":   true,
		"HOTFOLDER_HOST_PATH":   true,
		"IMPORT_DATA_HOST_PATH": true,
		"LIBRARY_HOST_PATH":     true,
		"HOTFOLDER_ENABLED":     true,
		// Docker secrets _FILE variants — documented generically, not individually
		"S3_ACCESS_KEY_FILE":            true,
		"S3_SECRET_KEY_FILE":            true,
		"JWT_SECRET_FILE":               true,
		"ENCRYPTION_KEY_FILE":           true,
		"ENCRYPTION_KEY_PREVIOUS_FILE":  true,
		"STRAVA_CLIENT_SECRET_FILE":     true,
		"GOOGLE_CLIENT_SECRET_FILE":     true,
		"BOOTSTRAP_ADMIN_PASSWORD_FILE": true,
		// Internal/experimental routing feature flags (not end-user config)
		"ROUTING_BIDIRECTIONAL": true,
		"ROUTING_VALLE_SEG":     true,
		"LANDMARK_STRATEGY":     true,
		"BADROUTER_PROFILE_DIR": true,
	}

	root := projectRoot(t)

	composeData, err := os.ReadFile(filepath.Join(root, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("reading docker-compose.yml: %v", err)
	}

	// The API needs the retired names only to detect an incomplete upgrade.
	// Keep them out of new installations but require independent pass-through.
	var compose struct {
		Services struct {
			API struct {
				Environment map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(composeData, &compose); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LIBRARY_KEEP_VERSIONS", "LIBRARY_KEEP_VERSIONS_FILE"} {
		if compose.Services.API.Environment[name] != "${"+name+":-}" {
			t.Errorf("Compose must pass %s to the API without setting a default override", name)
		}
	}
	for _, prefix := range []string{"SETTINGS", "OAUTH", "LLM", "KOMOOT"} {
		for _, suffix := range []string{"_ENCRYPTION_KEY", "_ENCRYPTION_KEY_FILE"} {
			name := prefix + suffix
			composeOnlyVars[name] = true
			if compose.Services.API.Environment[name] != "${"+name+":-}" {
				t.Errorf("Compose must pass %s directly to the API for the startup check", name)
			}
		}
	}

	envData, err := os.ReadFile(filepath.Join(root, ".env.example"))
	if err != nil {
		t.Fatalf("reading .env.example: %v", err)
	}
	envContent := string(envData)

	// Match ${VAR_NAME}, ${VAR_NAME:-...}, and ${VAR_NAME-...} — capture just the name.
	re := regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)(?::?-[^}]*)?\}`)
	matches := re.FindAllSubmatch(composeData, -1)

	// Deduplicate.
	seen := make(map[string]bool)
	var missing []string

	for _, m := range matches {
		name := string(m[1])
		if seen[name] || composeOnlyVars[name] {
			seen[name] = true
			continue
		}
		seen[name] = true

		// Accept: "VAR_NAME=", "# VAR_NAME=", or the name appearing anywhere
		// in a comment line (e.g. documentation references).
		if !strings.Contains(envContent, name) {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		t.Errorf("docker-compose.yml references variables not found in .env.example.\n"+
			"Add them to .env.example (or to composeOnlyVars if intentionally compose-only):\n  %s",
			strings.Join(missing, "\n  "))
	}
}

func TestEnvVarSync_S3DefaultsStayAligned(t *testing.T) {
	root := projectRoot(t)

	files := map[string][]string{
		"docker-compose.yml": {
			"S3_BUCKET: ${S3_BUCKET:-skadia-originals}",
			"S3_REGION: ${S3_REGION:-}",
			"S3_FORCE_PATH_STYLE: ${S3_FORCE_PATH_STYLE:-}",
		},
		".env.example": {
			"# S3_BUCKET=skadia-originals",
			"# S3_REGION=us-east-1",
			"# S3_FORCE_PATH_STYLE=",
		},
		"scripts/lib/storage_config.sh": {
			`S3_BUCKET)             printf 'skadia-originals\n'`,
			`S3_REGION)             printf 'us-east-1\n'`,
			`S3_FORCE_PATH_STYLE)   printf 'true\n'`,
		},
	}

	for rel, needles := range files {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("reading %s: %v", rel, err)
		}
		content := string(data)
		for _, needle := range needles {
			if !strings.Contains(content, needle) {
				t.Fatalf("%s missing %q", rel, needle)
			}
		}
	}
}

// TestEnvVarSync_SecretsInSetupScript verifies that every *_SECRET, *_PASSWORD,
// or *_KEY variable in .env.example that must be auto-generated is also handled
// by scripts/setup.sh.
func TestEnvVarSync_SecretsInSetupScript(t *testing.T) {
	// These are user-provided secrets — setup.sh intentionally does NOT generate
	// them because they require external accounts/infrastructure, or they have a
	// fixed dev default that the user is expected to change for production.
	userProvidedSecrets := map[string]bool{
		"STRAVA_CLIENT_SECRET": true,
		"GOOGLE_CLIENT_SECRET": true,
		"S3_SECRET_KEY":        true,
		"S3_ACCESS_KEY":        true,
		"GARAGE_ACCESS_KEY":    true,
		"GARAGE_SECRET_KEY":    true,
		"SMTP_PASSWORD":        true,
		// Has a dev default in .env.example — user must change for production.
		"POSTGRES_PASSWORD": true,
	}

	root := projectRoot(t)

	envData, err := os.ReadFile(filepath.Join(root, ".env.example"))
	if err != nil {
		t.Fatalf("reading .env.example: %v", err)
	}

	setupFiles, err := filepath.Glob(filepath.Join(root, "scripts", "lib", "setup", "*.sh"))
	if err != nil || len(setupFiles) == 0 {
		t.Fatalf("listing scripts/lib/setup: %v (%d files)", err, len(setupFiles))
	}
	var setupText strings.Builder
	for _, file := range append(setupFiles, filepath.Join(root, "scripts", "setup.sh")) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		setupText.Write(data)
	}
	setupContent := setupText.String()

	// Find non-commented lines that define a secret variable.
	// Matches lines like:  VAR_NAME=  or  VAR_NAME=value
	secretLineRe := regexp.MustCompile(`(?m)^([A-Z_][A-Z0-9_]*(?:_SECRET|_PASSWORD|_KEY))=`)
	matches := secretLineRe.FindAllStringSubmatch(string(envData), -1)

	seen := make(map[string]bool)
	var missing []string

	for _, m := range matches {
		name := m[1]
		if seen[name] || userProvidedSecrets[name] {
			seen[name] = true
			continue
		}
		seen[name] = true

		if !strings.Contains(setupContent, name) {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		t.Errorf("secrets in .env.example not handled by scripts/setup.sh.\n"+
			"Add generation logic to scripts/lib/setup, or to userProvidedSecrets if user-supplied:\n  %s",
			strings.Join(missing, "\n  "))
	}
}

// TestEnvExample_NoInlineCommentsOnActiveLines guards against inline `#` comments
// on active KEY=... assignments in .env.example. Docker Compose v5 parses `# ...`
// after an empty value (e.g. `KEY=   # comment`) as the literal value.
func TestEnvExample_NoInlineCommentsOnActiveLines(t *testing.T) {
	root := projectRoot(t)
	envData, err := os.ReadFile(filepath.Join(root, ".env.example"))
	if err != nil {
		t.Fatalf("reading .env.example: %v", err)
	}

	inlineCommentRe := regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=.*\s#`)
	for i, line := range strings.Split(string(envData), "\n") {
		line = strings.TrimRight(line, "\r")
		if inlineCommentRe.MatchString(line) {
			t.Errorf(".env.example:%d has an inline comment on an active assignment; move the comment onto its own line: %s", i+1, line)
		}
	}
}
