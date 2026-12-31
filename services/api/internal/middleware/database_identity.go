package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// DatabaseIdentity carries the route's established viewer into database work.
// Install it before public routes and after authentication and scope decisions
// for routes that accept a signed-in viewer. It does not authenticate a request.
func DatabaseIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if userID := GetUserID(ctx); userID != "" {
			ctx = dbaccount.Authenticated(ctx, userID, GetUserIsAdmin(ctx), GetIsAdmin(ctx))
		} else {
			ctx = dbaccount.AsGuest(ctx)
		}
		if token := ObjectAccessLinkToken(r); token != "" {
			ctx = dbaccount.WithLink(ctx, HashObjectAccessLinkToken(token))
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// DatabaseAdministration applies only to admin routes that manage accounts
// or that read or write data of the instance, after RequireAdmin. The route
// test of the server lists each of them with its reason (adminPurposeRoutes).
// Other admin routes retain the caller's account.
func DatabaseAdministration(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		next.ServeHTTP(w, r.WithContext(dbaccount.Administration(ctx, GetUserIsAdmin(ctx), GetIsAdmin(ctx))))
	})
}

func ObjectAccessLinkToken(r *http.Request) string {
	linkToken := strings.TrimSpace(r.URL.Query().Get("link_token"))
	if linkToken == "" {
		linkToken = strings.TrimSpace(r.Header.Get("X-Skadia-Link-Token"))
	}
	return linkToken
}

func HashObjectAccessLinkToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}
