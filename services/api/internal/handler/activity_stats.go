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

	data, err := h.DB.GetOwnedActivityZoneDistributionInputs(r.Context(), userID, id)
	if handleActivityDetailReadError(w, r, err, "failed to get zone distribution") {
		return
	}

	var hrZones, powerZones []model.TimeInZone
	for _, z := range data.FITZones {
		switch z.ZoneType {
		case "hr":
			hrZones = append(hrZones, z)
		case "power":
			powerZones = append(powerZones, z)
		}
	}
	if len(data.HeartRates) > 0 {
		hrZones = computeHRZones(data.HeartRates, data.MaxHR)
	}

	resp := model.ZoneDistributionResponse{
		HRZones:     hrZones,
		PowerZones:  powerZones,
		HasFitZones: len(data.FITZones) > 0,
	}
	if resp.HRZones == nil {
		resp.HRZones = []model.TimeInZone{}
	}
	if resp.PowerZones == nil {
		resp.PowerZones = []model.TimeInZone{}
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// computeHRZones calculates the 5-zone distribution from recorded HR samples.
// Missing samples are filtered by the stream query.
func computeHRZones(samples []int16, maxHR int) []model.TimeInZone {
	if maxHR <= 0 {
		return nil
	}
	zones := [5]int{} // seconds per zone
	boundaries := [5]float64{0.60, 0.70, 0.80, 0.90, 1.01}
	for _, sample := range samples {
		if sample <= 0 {
			continue
		}
		ratio := float64(sample) / float64(maxHR)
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
