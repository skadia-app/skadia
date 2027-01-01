package auth

import (
	"encoding/hex"
	"log"
	"log/slog"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/skadia-app/skadia/services/api/internal/config"
)

const (
	// RefreshCookieName is the name of the HttpOnly refresh-token cookie.
	RefreshCookieName = "skadia_refresh"

	// refreshTokenBodyKey is the JSON field name for refresh tokens in mobile API responses/requests.
	refreshTokenBodyKey = "refresh_token"

	// RefreshTokenExpiry is the lifetime of a refresh token.
	RefreshTokenExpiry = 7 * 24 * time.Hour

	// RefreshCookieMaxAge is the cookie max-age in seconds.
	RefreshCookieMaxAge = 7 * 24 * 3600 // seconds
)

// argon2Params are the project-wide argon2id parameters.
// Fixed parallelism ensures hash portability across machines.
// Memory 64 MiB, 1 iteration, 1 parallelism (RFC 9106 recommended for max-memory approach).
var argon2Params = argon2id.Params{
	Memory:      64 * 1024, // 64 MiB
	Iterations:  1,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

// GetArgon2Params returns a pointer to the project-wide argon2id parameters.
func GetArgon2Params() *argon2id.Params {
	return &argon2Params
}

// dummyHash is used for timing equalization on login (non-existent users).
var dummyHash string

// GetDummyHash returns the pre-computed argon2id hash for timing equalization.
// Panics if called before ValidateConfig.
func GetDummyHash() string {
	if dummyHash == "" {
		panic("auth: GetDummyHash called before ValidateConfig")
	}
	return dummyHash
}

// ValidateConfig validates auth-related configuration at startup.
// Calls log.Fatal on critical misconfigurations.
func ValidateConfig(cfg *config.Config) {
	// JWT Secret — hex-only, 64 hex chars = 32 Bytes = 256 Bit
	if !cfg.DevAuth {
		decoded, err := hex.DecodeString(cfg.JWTSecret)
		if err != nil || len(decoded) < 32 {
			log.Fatal("JWT_SECRET must be 64 hex chars (32 bytes). Generate: openssl rand -hex 32")
		}
		cfg.JWTSecretBytes = decoded
	}

	// Validate registration mode
	switch cfg.RegistrationMode {
	case "invite", "open", "approval":
		// valid
	default:
		log.Fatalf("REGISTRATION_MODE must be invite|open|approval, got: %s", cfg.RegistrationMode)
	}

	// SMTP warning (not fatal — works without for invite mode).
	// SMTP_TLS defaults to "starttls" (port 587). Supported values: "starttls" | "ssl" | "none".
	// With "none" there is no sign-in unless SMTP_ALLOW_UNENCRYPTED_AUTH allows it.
	// The other mail warnings need the stored settings (EmailDeliveryWarning).
	// SMTP can now be configured via the DB settings store, so missing env config is only a warning.
	if cfg.SMTPHost == "" {
		slog.Warn("SMTP not configured via env — email features require SMTP configuration via DB settings or env")
		if cfg.RegistrationMode == "open" {
			slog.Warn("REGISTRATION_MODE=open without env SMTP — ensure smtp.host is configured in DB settings for email verification")
		}
	}

	// Dummy hash for login timing equalization — MUST succeed
	var err error
	dummyHash, err = argon2id.CreateHash("skadia-timing-dummy", GetArgon2Params())
	if err != nil {
		log.Fatal("Failed to create dummy argon2id hash for timing equalization: ", err)
	}
}
