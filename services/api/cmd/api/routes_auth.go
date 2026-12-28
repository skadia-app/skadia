package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountAuthRoutes registers the sign-in, session and account routes under
// /api/v1/auth.
func mountAuthRoutes(
	r chi.Router,
	cfg *config.Config,
	authRL *middleware.RateLimiter,
	authHandler *auth.Handler,
	authMW *middleware.JWTAuth,
) {
	r.Route("/api/v1/auth", func(r chi.Router) {
		// Go-native auth endpoints
		r.With(middleware.RateLimitWebSession(authRL, "config")).Get("/config", authHandler.AuthConfig)

		r.With(middleware.RateLimitRegister(authRL)).
			Post("/register", authHandler.Register)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/verify-email", authHandler.VerifyEmail)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/resend-verification-email", authHandler.ResendVerificationByEmail)
		r.With(middleware.RateLimitForgotPW(authRL)).
			Post("/forgot-password", authHandler.ForgotPassword)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/reset-password", authHandler.ResetPassword)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/confirm-email-change", authHandler.ConfirmEmailChange)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/cancel-deletion", authHandler.CancelDeletion)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/exchange-code", authHandler.ExchangeCode)
		r.With(middleware.RateLimitLoginByIP(authRL)).
			Post("/login", authHandler.Login) // POST coexists with old GET

		r.With(middleware.RateLimitGeneric(authRL)).
			Get("/social/{provider}", authHandler.SocialLogin)
		r.With(middleware.RateLimitGeneric(authRL)).
			Get("/social/{provider}/callback", authHandler.SocialCallback)

		// Web session management (cookie-based)
		r.With(middleware.RateLimitWebSession(authRL, "refresh")).Post("/refresh", authHandler.Refresh)
		r.With(middleware.RateLimitWebSession(authRL, "logout")).Post("/logout", authHandler.Logout)

		// Mobile (Go-native)
		r.With(middleware.RateLimitLoginByIP(authRL)).
			Post("/mobile/login", authHandler.MobileLogin)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/mobile/refresh", authHandler.MobileRefresh)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/mobile/exchange", authHandler.MobileExchange)
		r.With(middleware.RateLimitGeneric(authRL)).Post("/mobile/logout", authHandler.MobileLogout)

		// ── Authenticated auth routes (Session JWT only — API keys rejected with 403) ──
		r.Group(func(r chi.Router) {
			if cfg.DevAuth {
				r.Use(middleware.DevAuthMiddleware)
			} else {
				r.Use(authMW.JWTOnlyMiddleware)
			}
			r.Use(middleware.RequirePasswordChanged())
			r.Use(middleware.DatabaseIdentity)

			r.With(middleware.RateLimitChangePassword(authRL)).
				Post("/change-password", authHandler.ChangePassword)
			r.With(middleware.RateLimitGeneric(authRL)).
				Get("/sessions", authHandler.ListMySessions)
			r.With(middleware.RateLimitGeneric(authRL)).
				Post("/sessions/{familyId}/revoke", authHandler.RevokeSession)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-list:", 60.0/60, 20)).
				Get("/api-keys", authHandler.ListMyAPIKeys)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-create:", 10.0/3600, 5)).
				Post("/api-keys", authHandler.CreateMyAPIKey)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-revoke:", 30.0/60, 10)).
				Delete("/api-keys/{id}", authHandler.RevokeMyAPIKey)
			r.Post("/link/{provider}", authHandler.LinkSocialAccount)
			r.Delete("/link/{provider}", authHandler.UnlinkSocialAccount)
			r.With(middleware.RateLimitPerUser(authRL, "resend:", 3.0/3600, 3)).
				Post("/resend-verification", authHandler.ResendVerification)
			r.With(middleware.RateLimitGeneric(authRL)).
				With(middleware.RateLimitPerUser(authRL, "change-email:", 3.0/3600, 3)).
				Post("/change-email", authHandler.ChangeEmail)
			r.With(middleware.RateLimitGeneric(authRL)).
				Delete("/account", authHandler.DeleteAccount)
			r.With(middleware.RateLimitPerUser(authRL, "export:", 1.0/300, 1)).
				Post("/data-export", authHandler.DataExport)
			r.With(middleware.RateLimitPerUser(authRL, "export-latest:", 60.0/60, 10)).
				Get("/data-export/latest", authHandler.DataExportLatest)
			r.With(middleware.RateLimitPerUser(authRL, "export-status:", 60.0/60, 10)).
				Get("/data-export/{jobID}", authHandler.DataExportStatus)
			r.With(middleware.RateLimitPerUser(authRL, "export-download-session:", 6.0/60, 3)).
				Post("/data-export/{jobID}/download-session", authHandler.DataExportDownloadSession)
			r.Get("/data-export/{jobID}/download", authHandler.DataExportDownload)
			r.With(middleware.RateLimitPerUser(authRL, "import:", 1.0/300, 1)).
				Post("/data-import", authHandler.DataImport)
			r.With(middleware.RateLimitPerUser(authRL, "import-multipart:", 1.0/300, 1)).
				Post("/data-import/multipart", authHandler.DataImportMultipartCreate)
			r.With(middleware.RateLimitPerUser(authRL, "import-part:", 120.0/60, 4)).
				Post("/data-import/{jobID}/parts/{partName}", authHandler.DataImportMultipartPart)
			r.With(middleware.RateLimitPerUser(authRL, "import-start:", 10.0/60, 2)).
				Post("/data-import/{jobID}/start", authHandler.DataImportMultipartStart)
			r.With(middleware.RateLimitPerUser(authRL, "import-cancel:", 10.0/60, 2)).
				Post("/data-import/{jobID}/cancel", authHandler.DataImportMultipartCancel)
			r.With(middleware.RateLimitPerUser(authRL, "import-status:", 60.0/60, 10)).
				Get("/data-import/{jobID}", authHandler.DataImportStatus)
		})
	})
}
