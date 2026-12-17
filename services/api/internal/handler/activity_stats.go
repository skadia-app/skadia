package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetSportTypeStats returns activity counts grouped by sport_type for the authenticated user.
// GET /api/v1/activities/sport-type-stats[?from=YYYY-MM-DD&to=YYYY-MM-DD]
func (h *Handler) GetSportTypeStats(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	from, to, err := parseSportStatsRange(r.URL.Query())
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	stats, err := h.DB.GetSportTypeStats(r.Context(), userID, from, to)
	if err != nil {
		slog.Error("get sport type stats failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get sport type stats", r.URL.Path)
		return
	}
	if stats == nil {
		stats = []database.SportTypeStatRow{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"sport_types": stats})
}

// parseSportStatsRange parses optional from/to query params. Accepted formats:
// YYYY-MM-DD (interpreted as UTC midnight) or RFC 3339 timestamp. `to` is
// expanded to end-of-day when given as a date so the inclusive upper bound
// covers the full day.
func parseSportStatsRange(q url.Values) (*time.Time, *time.Time, error) {
	parse := func(s string, endOfDay bool) (*time.Time, error) {
		if s == "" {
			return nil, nil
		}
		if t, err := time.Parse("2006-01-02", s); err == nil {
			if endOfDay {
				t = t.Add(24*time.Hour - time.Second)
			}
			return &t, nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return &t, nil
		}
		return nil, fmt.Errorf("invalid date %q (want YYYY-MM-DD or RFC3339)", s)
	}
	from, err := parse(q.Get("from"), false)
	if err != nil {
		return nil, nil, err
	}
	to, err := parse(q.Get("to"), true)
	if err != nil {
		return nil, nil, err
	}
	if from != nil && to != nil && to.Before(*from) {
		return nil, nil, fmt.Errorf("to is before from")
	}
	return from, to, nil
}

// --- Zone Distribution ---

// GetZoneDistribution returns the HR and power zone distribution for an activity.
func (h *Handler) GetZoneDistribution(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Verify ownership.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("get zone distribution: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Try pre-computed zones first
	zones, err := h.DB.GetTimeInZones(r.Context(), id, nil, nil)
	if err != nil {
		slog.Warn("get time in zones failed", "activity_id", id, "error", err)
	}

	var hrZones, powerZones []model.TimeInZone
	hasFitZones := false
	for _, z := range zones {
		switch z.ZoneType {
		case "hr":
			hrZones = append(hrZones, z)
		case "power":
			powerZones = append(powerZones, z)
		}
		hasFitZones = true
	}

	// Fallback: compute HR zones from streams
	if len(hrZones) == 0 {
		profile, _ := h.DB.GetUserProfile(r.Context(), userID)
		if profile != nil {
			streams, err := h.DB.GetActivityStreams(r.Context(), id)
			if err == nil && len(streams) > 0 {
				hrZones = computeHRZones(streams, profile.EffectiveMaxHR())
			}
		}
	}

	resp := model.ZoneDistributionResponse{
		HRZones:     hrZones,
		PowerZones:  powerZones,
		HasFitZones: hasFitZones,
	}
	if resp.HRZones == nil {
		resp.HRZones = []model.TimeInZone{}
	}
	if resp.PowerZones == nil {
		resp.PowerZones = []model.TimeInZone{}
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// computeHRZones calculates 5-zone HR distribution from stream data.
func computeHRZones(streams []model.StreamPoint, maxHR int) []model.TimeInZone {
	if maxHR <= 0 {
		return nil
	}
	zones := [5]int{} // seconds per zone
	boundaries := [5]float64{0.60, 0.70, 0.80, 0.90, 1.01}
	for _, s := range streams {
		if s.HeartRate == nil || *s.HeartRate <= 0 {
			continue
		}
		ratio := float64(*s.HeartRate) / float64(maxHR)
		for i, b := range boundaries {
			if ratio < b {
				zones[i]++
				break
			}
		}
	}
	var result []model.TimeInZone
	for i, secs := range zones {
		if secs > 0 {
			high := float64(maxHR) * boundaries[i]
			result = append(result, model.TimeInZone{
				ZoneType:  "hr",
				ZoneIndex: i,
				ZoneHigh:  &high,
				Seconds:   secs,
			})
		}
	}
	return result
}
