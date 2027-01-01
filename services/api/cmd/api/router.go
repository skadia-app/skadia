package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// buildRouter constructs the full live HTTP router (used by startup and contract tests).
func buildRouter(
	cfg *config.Config,
	db *database.DB,
	settingsStore *settings.SettingsStore,
	authRL *middleware.RateLimiter,
	authHandler *auth.Handler,
	h *handler.Handler,
	analyticsHandler *analyticshandler.Handler,
	shutdownCtx context.Context,
) chi.Router {
	r := chi.NewRouter()
	mountAPIRoutes(r, cfg, db, settingsStore, authRL, authHandler, h, analyticsHandler, shutdownCtx)
	return r
}

func mountAPIRoutes(
	r chi.Router,
	cfg *config.Config,
	db *database.DB,
	settingsStore *settings.SettingsStore,
	authRL *middleware.RateLimiter,
	authHandler *auth.Handler,
	h *handler.Handler,
	analyticsHandler *analyticshandler.Handler,
	shutdownCtx context.Context,
) {
	// Cover early rejections too. The frontend shares this router and
	// keeps its own policy for the application shell and static assets.
	r.Use(func(next http.Handler) http.Handler {
		api := httpcache.DefaultNoStore(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isBackendPath(r.URL.Path) {
				api.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Use(middleware.TrustedProxyRealIP(cfg.TrustedProxyCIDRs))
	r.Use(middleware.SecurityHeaders(settingsStore.AppURLIsHTTPS))

	// CSRF protection via Fetch Metadata (Go 1.26 net/http)
	csrf := http.NewCrossOriginProtection()
	r.Use(func(next http.Handler) http.Handler { return csrf.Handler(next) })

	r.Use(middleware.Logger)
	r.Use(chimiddleware.Recoverer)
	r.Use(middleware.DatabaseIdentity)

	// Single shared authenticator instance for JWTs and scoped personal API keys.
	authMW := middleware.NewAuthMiddleware(cfg.JWTSecretBytes, db, settingsStore, authRL, shutdownCtx)
	apiScopeEnforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	// Without a Service the job handlers use the installed engine
	// (tasks.Default()), looked up per request.
	tasksAdmin := &handler.TasksAdminHandler{}
	if db != nil {
		// Not a typed nil: without a database the route answers 503.
		tasksAdmin.DBJobs = db
	}
	tasksUser := &handler.TasksUserHandler{}
	geodataH := h.Geodata
	if geodataH == nil {
		// Without the geodata wiring (tests, tools) the routes exist and
		// answer 503.
		geodataH = &handler.GeodataHandler{}
	}

	optionalJWTAuth := func(next http.Handler) http.Handler {
		next = middleware.DatabaseIdentity(next)
		passwordGate := middleware.RequirePasswordChanged()
		if cfg.DevAuth {
			return middleware.DevAuthMiddleware(passwordGate(next))
		}
		protectedChain := authMW.Middleware(passwordGate(apiScopeEnforcer.Middleware(next)))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cred, err := middleware.ExtractAuthCredential(r)
			if err != nil {
				// Malformed, duplicate, or conflicting credentials must fail with 401
				// rather than silently downgrading to anonymous.
				protectedChain.ServeHTTP(w, r)
				return
			}
			if cred.Kind != middleware.AuthCredentialNone {
				protectedChain.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	// Public routes (no authentication required)
	mountPublicRoutes(r, optionalJWTAuth, authHandler, h)

	// Sign-in routes, and the account routes that need a session
	mountAuthRoutes(r, cfg, authRL, authHandler, authMW)

	// Internal routes (no JWT auth — service-to-service only, network-level access control)
	mountInternalRoutes(r, authRL, h)

	if !cfg.DevAuth {
		r.With(middleware.FileUploadOnly(cfg.JWTSecretBytes), middleware.DatabaseIdentity).Post(handler.AgentUploadPath, h.ReceiveAgentFile)
	}

	// Protected routes
	r.Group(func(r chi.Router) {
		if cfg.DevAuth {
			slog.Warn("DEV_AUTH enabled – using fixed dev user ID, NOT for production")
			r.Use(middleware.DevAuthMiddleware)
		} else {
			r.Use(authMW.Middleware)
			slog.Info("JWT auth enabled", "hs256", cfg.JWTSecret != "")
		}

		r.Use(middleware.RequirePasswordChanged())
		r.Use(apiScopeEnforcer.Middleware)
		metricsHandler := observability.NewMetricsHandler(prometheus.DefaultGatherer)
		mountMetricsRoute(r.With(middleware.DatabaseIdentity), metricsHandler)

		r.Route("/api/v1", func(r chi.Router) {
			// ── Admin routes (RequireAdmin) ──
			mountAdminRoutes(r, authHandler, h, tasksAdmin, geodataH)

			// ── Regular authenticated routes ──
			r = r.With(middleware.DatabaseIdentity)
			mountActivityRoutes(r, authRL, h)
			mountMapRoutes(r, authRL, h, shutdownCtx)
			mountTrainingRoutes(r, h, analyticsHandler)
			mountTagRoutes(r, h)
			mountSettingsRoutes(r, h)
			mountSpeechRoutes(r, authRL, h)
			mountGearRoutes(r, h)
			mountPhotoRoutes(r, h)
			mountGeoRoutes(r, h)
			mountTargetRoutes(r, h)
			mountSegmentRoutes(r, authRL, h)
			mountHealthRoutes(r, h)
			mountImportRoutes(r, authRL, h)
			mountRecordingGroupRoutes(r, h)
			mountDeviceRoutes(r, authRL, h)
			mountRoutePlanningRoutes(r, h)
			r.Mount("/chat", h.ChatRoutes())
			r.Mount("/agent", h.AgentRoutes())
			if !cfg.DevAuth {
				// Without a sign-in there are no keys that name an access.
				// The protocol handler sets a cache policy even on JSON
				// responses, which can contain an upload token.
				r.With(httpcache.EnforceNoStore).Post("/mcp", h.ServeExternalAgents)
			}
			// The areas this server provides and the caller's area requests,
			// for every signed-in user; not in the API key policy (session
			// only, like /capabilities).
			geodataH.UserRoutes(r)
			// The caller's schedules and runs of background jobs (session
			// only: not in the API-key scope policy).
			tasksUser.Routes(r)
		})
	})

	// Freeze the valid-route index once all routes and mounted sub-routers exist.
	apiScopeEnforcer.Freeze()
}
