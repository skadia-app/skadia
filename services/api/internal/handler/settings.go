package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/currencies"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var supportedUserUnits = map[string]bool{
	"metric":   true,
	"imperial": true,
}

// UpdateMe handles PATCH /api/v1/me — updates account details and user preferences.
func (h *Handler) UpdateMe(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Username    *string `json:"username,omitempty"`
		DisplayName *string `json:"display_name,omitempty"`
		Locale      *string `json:"locale,omitempty"`
		Units       *string `json:"units,omitempty"`
		Timezone    *string `json:"timezone,omitempty"`
		// Currency is an ISO 4217 code; an empty string removes the default.
		Currency *string `json:"currency,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}

	if req.Username != nil {
		u := *req.Username
		if errKey := auth.ValidateUsername(u); errKey != "" {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": errKey})
			return
		}
		exists, _ := h.DB.CheckUsernameCollision(r.Context(), u, userID)
		if exists {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "username_taken"})
			return
		}
	}

	if req.DisplayName != nil && len(*req.DisplayName) > 100 {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "display_name_too_long"})
		return
	}

	if req.Locale != nil && !model.IsSupportedUserLocale(*req.Locale) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_locale"})
		return
	}

	if req.Units != nil && !supportedUserUnits[*req.Units] {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_units"})
		return
	}

	if req.Currency != nil && *req.Currency != "" && !currencies.Known(*req.Currency) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_currency"})
		return
	}

	err := h.DB.UpdateAccount(r.Context(), userID, database.AccountUpdate{
		Username: req.Username, DisplayName: req.DisplayName,
		Locale: req.Locale, Units: req.Units, Timezone: req.Timezone, Currency: req.Currency,
	})
	if errors.Is(err, database.ErrUnknownTimeZone) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_timezone"})
		return
	}
	if err != nil {
		slog.Error("UpdateMe: update account failed", "error", err)
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	h.DB.LogAuthEvent(r.Context(), userID, "profile_update", middleware.ClientIP(r), r.UserAgent(), nil)
	writeMeResponse(w, r, h, userID)
}

// GetMe returns the authenticated user's full profile.
// GET /api/v1/me
func (h *Handler) GetMe(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	writeMeResponse(w, r, h, userID)
}

func writeMeResponse(w http.ResponseWriter, r *http.Request, h *Handler, userID string) {
	user, err := h.DB.GetUserByID(r.Context(), userID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Error("GetMe: profile read failed", "error", err)
			httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	tz := user.Timezone
	if tz == "" {
		tz = "UTC"
	}
	today := calendar.AccountDay(time.Now(), tz)
	resp := model.MeResponse{
		AccountToday:       today.Format(time.DateOnly),
		DatePresets:        calendar.Presets(today),
		UserID:             user.ID,
		Username:           user.Username,
		DisplayName:        user.DisplayName,
		Email:              user.Email,
		IsAdmin:            user.IsAdmin,
		EmailVerified:      user.EmailVerified,
		HasPassword:        user.PasswordHash != nil,
		MustChangePassword: user.MustChangePassword,
		RegistrationSource: user.RegistrationSrc,
		Locale:             user.Locale,
		Units:              user.Units,
		Currency:           user.Currency,
		Timezone:           tz,
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

// GetProfile returns the user's physiological profile.
func (h *Handler) GetProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	profile, err := h.DB.GetUserProfile(r.Context(), userID)
	if err != nil {
		slog.Error("get user profile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get profile", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, profile)
}

// PatchProfile updates the user's physiological profile.
func (h *Handler) PatchProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	update, ok := httputil.DecodeJSON[model.UserProfileUpdate](w, r)
	if !ok {
		return
	}
	profile, err := h.DB.UpdateUserProfile(r.Context(), userID, &update)
	if err != nil {
		slog.Error("update user profile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update profile", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, profile)
}

// GetWeatherSettings returns the user's weather preferences.
func (h *Handler) GetWeatherSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	prefs, err := h.DB.GetWeatherPrefs(r.Context(), userID)
	if err != nil {
		slog.Error("get weather settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get weather settings", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, prefs)
}

// UpdateWeatherSettings updates the user's weather preferences.
func (h *Handler) UpdateWeatherSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	prefs, ok := httputil.DecodeJSON[model.WeatherPrefs](w, r)
	if !ok {
		return
	}
	switch prefs.ReadingMode {
	case "auto", "always_one", "always_two":
	default:
		prefs.ReadingMode = "auto"
	}
	if prefs.MountainThresholdM < 50 {
		prefs.MountainThresholdM = 50
	}
	if prefs.MountainThresholdM > 3000 {
		prefs.MountainThresholdM = 3000
	}
	if prefs.LongDurationS < 1800 {
		prefs.LongDurationS = 1800
	}
	if prefs.LongDurationS > 86400 {
		prefs.LongDurationS = 86400
	}
	if err := h.DB.UpdateWeatherPrefs(r.Context(), userID, prefs); err != nil {
		slog.Error("update weather settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update weather settings", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, prefs)
}

// GetSettingsLimits returns a whitelist of user-relevant system-wide limits
// so normal users can read limits without hitting the admin endpoint.
// GET /api/v1/settings/limits — requires jwtAuth only (not admin).
func (h *Handler) GetSettingsLimits(w http.ResponseWriter, r *http.Request) {
	userMapLayerLimit, err := h.Settings.GetInt("library.user_map_layer_limit")
	if err != nil {
		slog.Error("GetSettingsLimits: read user_map_layer_limit failed", "error", err)
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	rateLimit, err := h.Settings.GetInt("library.user_map_layer_rate_limit_per_10min")
	if err != nil {
		slog.Error("GetSettingsLimits: read user_map_layer_rate_limit failed", "error", err)
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]int{
		"user_map_layer_limit":                userMapLayerLimit,
		"user_map_layer_rate_limit_per_10min": rateLimit,
	})
}

// DetectMaxHR calculates the 90th percentile max HR from historical activity data
// and updates max_hr_detected_bpm if the result is higher than the current value.
func (h *Handler) DetectMaxHR(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	detectedMaxHR, err := h.DB.GetMaxHRPercentile(r.Context(), userID)
	if err != nil {
		slog.Error("detect max HR failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to detect max HR", r.URL.Path)
		return
	}
	if detectedMaxHR <= 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"detected_max_hr": 0, "updated": false})
		return
	}
	updated, err := h.DB.RaiseDetectedMaxHR(r.Context(), userID, detectedMaxHR)
	if err != nil {
		slog.Error("set max HR detected failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save detected max HR", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"detected_max_hr": detectedMaxHR, "updated": updated})
}
