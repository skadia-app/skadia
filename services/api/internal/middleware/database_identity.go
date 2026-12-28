package middleware

import (
	"net/http"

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
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
