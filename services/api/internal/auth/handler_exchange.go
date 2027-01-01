package auth

import (
	"encoding/json"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ExchangeCode handles POST /auth/exchange-code.
// Consumes a short-lived auth code (from social login callback) and issues
// JWT + refresh token pair. This is the BFF auth-code exchange pattern.
func (h *Handler) ExchangeCode(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "code required"})
		return
	}

	h.finishCodeExchange(w, r, HashToken(req.Code), h.issueTokensAndRespond)
}

func (h *Handler) finishCodeExchange(w http.ResponseWriter, r *http.Request, codeHash string, issue func(http.ResponseWriter, *http.Request, *model.User)) {
	userID, generation, err := h.DB.ConsumeAuthCode(r.Context(), codeHash)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid or expired code"})
		return
	}

	r, user, reason := h.sessionUser(r, userID.String(), generation)
	if reason != "" {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": reason})
		return
	}
	issue(w, r, user)
}
