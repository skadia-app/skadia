package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

func handleActivityObservationError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, database.ErrActivityNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
	default:
		slog.Error("database error", "error", err, "path", r.URL.Path)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	}
	return true
}
