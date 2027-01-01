package middleware

import (
	"context"
	"net/http"
)

type contextKey string

const UserIDKey contextKey = "user_id"
const MustChangePWKey contextKey = "must_change_password"
const IsAdminKey contextKey = "is_admin"
const EmailVerifiedKey contextKey = "email_verified"
const AuthMethodKey contextKey = "auth_method"
const APIKeyIDKey contextKey = "api_key_id"
const APIKeyScopesKey contextKey = "api_key_scopes"
const APIKeyAccessIDKey contextKey = "api_key_access_id"
const UserIsAdminKey contextKey = "user_is_admin"
const SessionGenerationKey contextKey = "session_generation"

// DevAuthMiddleware is a development-only middleware that injects a fixed user ID.
// Only active when DEV_AUTH=true. Use JWTAuth for production.
func DevAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), UserIDKey, "00000000-0000-0000-0000-000000000001")
		ctx = context.WithValue(ctx, IsAdminKey, true)
		ctx = context.WithValue(ctx, UserIsAdminKey, true)
		ctx = context.WithValue(ctx, EmailVerifiedKey, true)
		ctx = context.WithValue(ctx, MustChangePWKey, false)
		ctx = context.WithValue(ctx, AuthMethodKey, "jwt")
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func GetUserID(ctx context.Context) string {
	if v, ok := ctx.Value(UserIDKey).(string); ok {
		return v
	}
	return ""
}

func GetIsAdmin(ctx context.Context) bool {
	v, _ := ctx.Value(IsAdminKey).(bool)
	return v
}

func GetUserIsAdmin(ctx context.Context) bool {
	v, _ := ctx.Value(UserIsAdminKey).(bool)
	return v
}

func GetEmailVerified(ctx context.Context) bool {
	v, _ := ctx.Value(EmailVerifiedKey).(bool)
	return v
}

func GetMustChangePW(ctx context.Context) bool {
	v, _ := ctx.Value(MustChangePWKey).(bool)
	return v
}

// GetSessionGeneration returns the session generation of the token that signed
// the request in, or nil if the request has no session.
func GetSessionGeneration(ctx context.Context) *int {
	if v, ok := ctx.Value(SessionGenerationKey).(int); ok {
		return &v
	}
	return nil
}

func GetAuthMethod(ctx context.Context) string {
	if v, ok := ctx.Value(AuthMethodKey).(string); ok {
		return v
	}
	return ""
}

func IsAPIKeyAuth(ctx context.Context) bool {
	return GetAuthMethod(ctx) == "api_key"
}

func GetAPIKeyID(ctx context.Context) string {
	if v, ok := ctx.Value(APIKeyIDKey).(string); ok {
		return v
	}
	return ""
}

// GetAPIKeyAccessID returns the external access the key of the request belongs
// to. It is empty for ordinary keys and for sessions.
func GetAPIKeyAccessID(ctx context.Context) string {
	id, _ := ctx.Value(APIKeyAccessIDKey).(string)
	return id
}

func GetAPIKeyScopes(ctx context.Context) []string {
	if v, ok := ctx.Value(APIKeyScopesKey).([]string); ok {
		return v
	}
	return nil
}

func HasAPIKeyScope(ctx context.Context, scope string) bool {
	return ScopesSatisfy(GetAPIKeyScopes(ctx), []string{scope})
}
