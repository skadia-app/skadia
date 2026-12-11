package handler

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetCapabilities probes the infrastructure and returns which routing and
// geo features are available at runtime (Lite vs. Full mode).
// GET /api/v1/capabilities
func (h *Handler) GetCapabilities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	caps := h.detectCapabilitiesForGate(r.Context())
	caps.GeodataVersion = h.readGeodataVersion(r.Context())

	slog.Info("capabilities detected",
		"user_id", userID,
		"deployment_profile", caps.DeploymentProfile,
		"storage_mode", caps.StorageMode,
		"routing", caps.Routing,
		"offline_map", caps.OfflineMap,
		"dem_correction", caps.DEMCorrection,
	)

	httputil.WriteJSON(w, http.StatusOK, caps)
}

// readGeodataVersion reads the geodata version past every cache (one indexed
// row), so that clients see a change at once. Nil without a database or when
// the read fails: clients then send no version.
func (h *Handler) readGeodataVersion(ctx context.Context) *int64 {
	if h.DB == nil || h.DB.Pool == nil {
		return nil
	}
	v, err := geodata.ReadVersion(ctx, h.DB.Pool)
	if err != nil {
		slog.Warn("capabilities: reading the geodata version failed", "error", err)
		return nil
	}
	return &v
}
