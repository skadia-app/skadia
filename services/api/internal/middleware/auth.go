package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// APITokenPrefix is the canonical prefix for all scoped personal API tokens.
const APITokenPrefix = "ska_"

// SessionGenerationClaim names the claim that ties an access token to the
// session generation of its account.
const SessionGenerationClaim = "session_generation"

// writeJSONError writes a JSON error response. Used by all middleware in this package.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Headers are already sent; a failed write to the client cannot be reported.
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// AuthCredentialKind classifies credentials extracted from HTTP headers.
type AuthCredentialKind int

const (
	AuthCredentialNone AuthCredentialKind = iota
	AuthCredentialJWT
	AuthCredentialAPIKey
)

// AuthCredential represents a parsed Authorization / X-API-Key credential.
type AuthCredential struct {
	Kind  AuthCredentialKind
	Token string
}

// AuthHeaderError carries an HTTP status and machine-readable message for malformed auth headers.
type AuthHeaderError struct {
	Status  int
	Message string
}

func (e *AuthHeaderError) Error() string { return e.Message }

func firstOrEmpty(vals []string) string {
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

// ExtractAuthCredential inspects Authorization and X-API-Key headers uniformly
// across Middleware, JWTOnlyMiddleware, and optional auth paths.
func ExtractAuthCredential(r *http.Request) (AuthCredential, error) {
	headerTokenVals := r.Header.Values("X-API-Key")
	authVals := r.Header.Values("Authorization")

	if len(headerTokenVals) > 1 || len(authVals) > 1 {
		return AuthCredential{}, &AuthHeaderError{
			Status:  http.StatusUnauthorized,
			Message: "duplicate authentication headers",
		}
	}

	headerToken := strings.TrimSpace(firstOrEmpty(headerTokenVals))
	authHeader := strings.TrimSpace(firstOrEmpty(authVals))

	var bearerToken string
	if authHeader != "" {
		if len(authHeader) < 7 || !strings.EqualFold(authHeader[:7], "bearer ") {
			return AuthCredential{}, &AuthHeaderError{
				Status:  http.StatusUnauthorized,
				Message: "missing or invalid Authorization header",
			}
		}
		bearerToken = strings.TrimSpace(authHeader[7:])
		if bearerToken == "" {
			return AuthCredential{}, &AuthHeaderError{
				Status:  http.StatusUnauthorized,
				Message: "missing or invalid Authorization header",
			}
		}
	}

	// Conflict check when both headers are present.
	if headerToken != "" && authHeader != "" {
		if bearerToken == headerToken && strings.HasPrefix(headerToken, APITokenPrefix) {
			return AuthCredential{Kind: AuthCredentialAPIKey, Token: headerToken}, nil
		}
		return AuthCredential{}, &AuthHeaderError{
			Status:  http.StatusUnauthorized,
			Message: "conflicting authentication headers",
		}
	}

	if headerToken != "" {
		if !strings.HasPrefix(headerToken, APITokenPrefix) {
			return AuthCredential{}, &AuthHeaderError{
				Status:  http.StatusUnauthorized,
				Message: "invalid or expired API key",
			}
		}
		return AuthCredential{Kind: AuthCredentialAPIKey, Token: headerToken}, nil
	}

	if strings.HasPrefix(bearerToken, APITokenPrefix) {
		return AuthCredential{Kind: AuthCredentialAPIKey, Token: bearerToken}, nil
	}

	if bearerToken != "" {
		return AuthCredential{Kind: AuthCredentialJWT, Token: bearerToken}, nil
	}

	return AuthCredential{Kind: AuthCredentialNone}, nil
}

// JWTAuth validates HS256 JWTs and scoped personal API keys.
type JWTAuth struct {
	jwtSecret   []byte
	db          *database.DB
	settings    *settings.SettingsStore
	rl          *RateLimiter
	shutdownCtx context.Context
	touchOnce   sync.Once
	touchSem    chan struct{}
}

// NewJWTAuth creates JWT validation middleware.
func NewJWTAuth(jwtSecret []byte) *JWTAuth {
	return &JWTAuth{jwtSecret: jwtSecret}
}

// NewJWTAuthWithDB creates JWT/API-key validation middleware that revalidates
// mutable account state from the database on every request.
func NewJWTAuthWithDB(jwtSecret []byte, db *database.DB) *JWTAuth {
	return &JWTAuth{jwtSecret: jwtSecret, db: db}
}

// NewAuthMiddleware creates the full authenticator supporting HS256 JWTs and
// scoped personal API keys with settings gating, rate limiting, and graceful
// shutdown tracking for async last_used updates.
func NewAuthMiddleware(
	jwtSecret []byte,
	db *database.DB,
	settingsStore *settings.SettingsStore,
	rl *RateLimiter,
	shutdownCtx context.Context,
) *JWTAuth {
	return &JWTAuth{
		jwtSecret:   jwtSecret,
		db:          db,
		settings:    settingsStore,
		rl:          rl,
		shutdownCtx: shutdownCtx,
		touchSem:    make(chan struct{}, 64),
	}
}

func (j *JWTAuth) getTouchSem() chan struct{} {
	j.touchOnce.Do(func() {
		if j.touchSem == nil {
			j.touchSem = make(chan struct{}, 64)
		}
	})
	return j.touchSem
}

func (j *JWTAuth) apiKeysEnabled() bool {
	if j.settings == nil {
		return true
	}
	return j.settings.Get("auth.api_keys_enabled").Value != "false"
}

// Middleware accepts either an HS256 JWT or a scoped ska_ API key.
func (j *JWTAuth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, err := ExtractAuthCredential(r)
		if err != nil {
			if headerErr, ok := errors.AsType[*AuthHeaderError](err); ok {
				writeJSONError(w, headerErr.Status, headerErr.Message)
				return
			}
			writeJSONError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
			return
		}

		switch cred.Kind {
		case AuthCredentialJWT:
			j.authenticateJWT(w, r, cred.Token, next)
		case AuthCredentialAPIKey:
			j.authenticateAPIKey(w, r, cred.Token, next)
		default:
			writeJSONError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
		}
	})
}

// JWTOnlyMiddleware accepts HS256 JWTs only and rejects any API-key credential
// (ska_ Bearer token or X-API-Key header) with 403 session_auth_required.
func (j *JWTAuth) JWTOnlyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, err := ExtractAuthCredential(r)
		if err != nil {
			// If a single X-API-Key header was sent without ska_ prefix, treat
			// it as an API-key auth attempt on a JWT-only route or invalid header.
			if headerErr, ok := errors.AsType[*AuthHeaderError](err); ok {
				if len(r.Header.Values("X-API-Key")) == 1 && strings.TrimSpace(r.Header.Get("X-API-Key")) != "" &&
					len(r.Header.Values("Authorization")) == 0 {
					writeJSONError(w, http.StatusForbidden, "session_auth_required")
					return
				}
				writeJSONError(w, headerErr.Status, headerErr.Message)
				return
			}
			writeJSONError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
			return
		}

		switch cred.Kind {
		case AuthCredentialAPIKey:
			writeJSONError(w, http.StatusForbidden, "session_auth_required")
		case AuthCredentialJWT:
			j.authenticateJWT(w, r, cred.Token, next)
		default:
			writeJSONError(w, http.StatusUnauthorized, "missing or invalid Authorization header")
		}
	})
}

// RequireSessionJWT rejects API-key authenticated requests with 403 session_auth_required.
// Intended as defense-in-depth on session-only endpoints such as /metrics.
func RequireSessionJWT() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsAPIKeyAuth(r.Context()) {
				writeJSONError(w, http.StatusForbidden, "session_auth_required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// tokenSessionGeneration reads the generation from an access token. Tokens
// issued before the claim existed belong to generation 0, the first of every
// account.
func tokenSessionGeneration(token jwt.Token) (int, bool) {
	if !token.Has(SessionGenerationClaim) {
		return 0, true
	}
	generation, err := jwt.Get[float64](token, SessionGenerationClaim)
	return int(generation), err == nil && generation == math.Trunc(generation)
}

func (j *JWTAuth) authenticateJWT(w http.ResponseWriter, r *http.Request, tokenStr string, next http.Handler) {
	token, err := jwt.Parse([]byte(tokenStr),
		jwt.WithKey(jwa.HS256(), j.jwtSecret),
		jwt.WithValidate(true),
		jwt.WithAudience("skadia-api"),
		jwt.WithIssuer("skadia"),
	)
	if err != nil {
		slog.Debug("JWT validation failed", "error", err)
		writeJSONError(w, http.StatusUnauthorized, "invalid or expired token")
		return
	}

	sub, ok := token.Subject()
	if !ok || sub == "" {
		writeJSONError(w, http.StatusUnauthorized, "token missing sub claim")
		return
	}

	// Extract custom claims from JWT into context
	isAdminVal, _ := token.Field("is_admin")
	isAdmin, _ := isAdminVal.(bool)
	emailVerifiedVal, _ := token.Field("email_verified")
	emailVerified, _ := emailVerifiedVal.(bool)
	mustChangePWVal, _ := token.Field("must_change_password")
	mustChangePW, _ := mustChangePWVal.(bool)
	session, ok := tokenSessionGeneration(token)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "invalid or expired token")
		return
	}

	if j.db != nil && j.db.Pool != nil {
		var active bool
		var deleted bool
		var generation int
		err := j.db.Pool.QueryRow(dbaccount.System(r.Context(), dbaccount.SignIn),
			`SELECT is_active, deleted_at IS NOT NULL, is_admin, email_verified, must_change_password, session_generation
			   FROM users
			  WHERE id = $1`,
			sub,
		).Scan(&active, &deleted, &isAdmin, &emailVerified, &mustChangePW, &generation)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, http.StatusUnauthorized, "invalid or inactive account")
				return
			}
			if ClientGone(r, err) {
				writeJSONError(w, statusClientClosed, "client closed request")
				return
			}
			slog.Error("JWT account state revalidation failed", "error", err)
			writeJSONError(w, http.StatusServiceUnavailable, "auth state unavailable")
			return
		}
		if !active || deleted {
			writeJSONError(w, http.StatusUnauthorized, "invalid or inactive account")
			return
		}
		if session != generation {
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
	}

	ctx := context.WithValue(r.Context(), UserIDKey, sub)
	ctx = context.WithValue(ctx, IsAdminKey, isAdmin)
	ctx = context.WithValue(ctx, UserIsAdminKey, isAdmin)
	ctx = context.WithValue(ctx, EmailVerifiedKey, emailVerified)
	ctx = context.WithValue(ctx, MustChangePWKey, mustChangePW)
	ctx = context.WithValue(ctx, AuthMethodKey, "jwt")
	ctx = context.WithValue(ctx, SessionGenerationKey, session)

	next.ServeHTTP(w, r.WithContext(ctx))
}

func (j *JWTAuth) authenticateAPIKey(w http.ResponseWriter, r *http.Request, rawToken string, next http.Handler) {
	if !j.apiKeysEnabled() {
		writeJSONError(w, http.StatusForbidden, "api_keys_disabled")
		return
	}

	if j.db == nil || j.db.Pool == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "auth state unavailable")
		return
	}

	clientIP := ClientIP(r)
	failKey := "apikey-fail:" + normalizeIPForRateLimit(clientIP)
	if j.rl != nil && j.rl.IsLimited(failKey) {
		writeJSONError(w, http.StatusTooManyRequests, "too_many_requests")
		return
	}

	// Issued tokens are always "ska_" + 43-char base64url(32 bytes) = 47 chars.
	// Reject malformed lengths before hashing or hitting PostgreSQL.
	const expectedTokenLen = len(APITokenPrefix) + 43
	if len(rawToken) != expectedTokenLen {
		if j.rl != nil {
			j.rl.Allow(failKey, 10.0/60, 20)
		}
		writeJSONError(w, http.StatusUnauthorized, "invalid or expired API key")
		return
	}

	// SHA-256 index digest of a 256-bit CSPRNG bearer token (not a low-entropy password).
	sum := sha256.Sum256([]byte(rawToken))
	keyHash := hex.EncodeToString(sum[:])

	var (
		keyID         string
		userID        string
		scopes        []string
		expiresAt     *time.Time
		revokedAt     *time.Time
		active        bool
		deleted       bool
		isAdmin       bool
		emailVerified bool
		mustChangePW  bool
	)

	err := j.db.Pool.QueryRow(dbaccount.System(r.Context(), dbaccount.SignIn), `
		SELECT k.id::text, k.user_id::text, k.scopes, k.expires_at, k.revoked_at,
		       u.is_active, u.deleted_at IS NOT NULL, u.is_admin, u.email_verified, u.must_change_password
		  FROM user_api_keys k
		  JOIN users u ON u.id = k.user_id
		 WHERE k.key_hash = $1`,
		keyHash,
	).Scan(
		&keyID, &userID, &scopes, &expiresAt, &revokedAt,
		&active, &deleted, &isAdmin, &emailVerified, &mustChangePW,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if j.rl != nil {
				j.rl.Allow(failKey, 10.0/60, 20)
			}
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired API key")
			return
		}
		if ClientGone(r, err) {
			writeJSONError(w, statusClientClosed, "client closed request")
			return
		}
		slog.Error("API key authentication lookup failed", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "auth state unavailable")
		return
	}

	if revokedAt != nil || (expiresAt != nil && !expiresAt.After(time.Now())) || !active || deleted {
		if j.rl != nil {
			j.rl.Allow(failKey, 10.0/60, 20)
		}
		writeJSONError(w, http.StatusUnauthorized, "invalid or expired API key")
		return
	}

	if mustChangePW {
		writeJSONError(w, http.StatusForbidden, "password_change_required")
		return
	}

	if j.rl != nil && (!j.rl.Allow("apikey:"+keyID, 2.0, 60) || !j.rl.Allow("apikey-user:"+userID, 5.0, 120)) {
		writeJSONError(w, http.StatusTooManyRequests, "too_many_requests")
		return
	}

	j.touchAPIKeyLastUsedAsync(userID, keyID, clientIP)

	// CRITICAL: IsAdminKey stays false for all API-key requests until the scope
	// enforcer authorizes a specific /api/v1/admin/* route with admin:ops/admin:full.
	// This prevents admin-owned non-admin keys from bypassing ownership checks in
	// non-admin handlers (segments, targets, overlays).
	ctx := context.WithValue(r.Context(), UserIDKey, userID)
	ctx = context.WithValue(ctx, UserIsAdminKey, isAdmin)
	ctx = context.WithValue(ctx, IsAdminKey, false)
	ctx = context.WithValue(ctx, EmailVerifiedKey, emailVerified)
	ctx = context.WithValue(ctx, MustChangePWKey, false)
	ctx = context.WithValue(ctx, AuthMethodKey, "api_key")
	ctx = context.WithValue(ctx, APIKeyIDKey, keyID)
	ctx = context.WithValue(ctx, APIKeyScopesKey, scopes)

	next.ServeHTTP(w, r.WithContext(ctx))
}

func (j *JWTAuth) touchAPIKeyLastUsedAsync(userID, keyID, rawIP string) {
	var ipArg *string
	if trimmed := strings.TrimSpace(rawIP); trimmed != "" {
		if addr, err := netip.ParseAddr(trimmed); err == nil {
			normalized := addr.Unmap().String()
			ipArg = &normalized
		}
	}

	sem := j.getTouchSem()
	select {
	case sem <- struct{}{}:
		baseCtx := j.shutdownCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		dbaccount.Go(dbaccount.As(baseCtx, userID), func(work context.Context) {
			defer func() { <-sem }()
			touchCtx, cancel := context.WithTimeout(work, 3*time.Second)
			defer cancel()
			// The touch still ends with the server.
			defer context.AfterFunc(baseCtx, cancel)()
			if _, err := j.db.Pool.Exec(touchCtx, `
				UPDATE user_api_keys
				   SET last_used_at = NOW(), last_used_ip = $2::inet
				 WHERE id = $1
				   AND (last_used_at IS NULL OR last_used_at < NOW() - INTERVAL '5 minutes')`,
				keyID, ipArg); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					slog.Warn("api key last_used touch failed", "key_id", keyID, "error", err)
				}
			}
		})
	default:
		// Best-effort metadata update dropped under semaphore saturation.
	}
}
