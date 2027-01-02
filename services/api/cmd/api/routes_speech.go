package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountSpeechRoutes registers dictation, which only a person in the browser
// uses. It expects the authenticated /api/v1 router.
func mountSpeechRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler) {
	r = r.With(middleware.RequireSessionJWT())
	r.Get("/speech", h.GetSpeech)
	r.With(middleware.RateLimitPerUserProblem(authRL, "speech-prepare:", 10.0/60, 5)).Post("/speech/prepare", h.PrepareSpeech)
	// A part follows after every pause, and sooner when a long one is left over.
	r.With(middleware.RateLimitPerUserProblem(authRL, "speech-recognize:", 2, 20)).Post("/speech/recognize", h.RecognizeSpeech)
}
