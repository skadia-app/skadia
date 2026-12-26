package handler

import (
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetAdminEncryption handles GET /api/v1/admin/encryption: which configured keys
// the stored credentials need, and how many cannot be used.
func (h *Handler) GetAdminEncryption(w http.ResponseWriter, r *http.Request) {
	usage, err := h.Reencrypt.Usage(r.Context())
	if err != nil {
		slog.Error("admin encryption: usage failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read the stored credentials", r.URL.Path)
		return
	}
	httpcache.Set(w.Header(), httpcache.NoStore)
	httputil.WriteJSON(w, http.StatusOK, usage)
}
