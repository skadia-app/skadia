package handler

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// FusionCandidate beschreibt eine Aktivität die als Fusionsquelle in Frage kommt.
type FusionCandidate struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	StartedAt          time.Time `json:"started_at"`
	DistanceM          float64   `json:"distance_m"`
	SportType          string    `json:"sport_type"`
	SubType            *string   `json:"sub_type"`
	IsElectric         bool      `json:"is_electric"`
	IsIndoor           bool      `json:"is_indoor"`
	IsVirtual          bool      `json:"is_virtual"`
	HasHR              bool      `json:"has_hr"`
	HasPower           bool      `json:"has_power"`
	HasGPS             bool      `json:"has_gps"`
	HasTemperature     bool      `json:"has_temperature"`
	HasCadence         bool      `json:"has_cadence"`
	HasAltitude        bool      `json:"has_altitude"`
	OverlapPct         float64   `json:"overlap_pct"`
	Timezone           *string   `json:"timezone,omitempty"`
	SourceDevice       *string   `json:"source_device,omitempty"`
	Source             *string   `json:"source,omitempty"`
	OriginalFileFormat *string   `json:"original_file_format,omitempty"`
}

// GetFusionCandidates godoc
// GET /api/v1/activities/{id}/fusion-candidates
// Returns activities that are temporally close, making them potential candidates
// for stream fusion. Includes stream availability flags and temporal overlap percentage.
func (h *Handler) GetFusionCandidates(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	settings, err := h.DB.GetImportSettings(r.Context(), userID)
	timeWindowMin := model.DefaultFusionTimeWindowMin
	if err == nil {
		timeWindowMin = settings.FusionTimeWindowMin
	}

	// Ziel-Aktivität laden um started_at + ended_at für Overlap-Berechnung zu bekommen.
	target, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil || target == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// The user picks from this list, so it is wider than the candidate search:
	// also recordings without GPS and without overlap, by start time only.
	rows, err := h.DB.Pool.Query(r.Context(), `
		SELECT
			b.id,
			`+database.ActivityDisplayTitleSQL("b")+` AS title,
			b.started_at,
			COALESCE(b.distance_m, 0) AS distance_m,
			b.sport_type,
			b.sub_type,
			b.is_electric,
			b.is_indoor,
			b.is_virtual,
			(b.avg_heart_rate IS NOT NULL)    AS has_hr,
			COALESCE(GREATEST(b.avg_power_w, b.max_power_w, b.normalized_power_w) > 0, false) AS has_power,
			b.has_gps,
			(b.avg_temperature_c IS NOT NULL) AS has_temperature,
			(b.avg_cadence IS NOT NULL)       AS has_cadence,
			(b.elevation_gain_m IS NOT NULL)  AS has_altitude,
			CASE WHEN b.ended_at IS NOT NULL THEN
				GREATEST(0.0,
					EXTRACT(EPOCH FROM (
						LEAST(b.ended_at, $3::timestamptz) -
						GREATEST(b.started_at, $2::timestamptz)
					))
				) / GREATEST(1.0, EXTRACT(EPOCH FROM (b.ended_at - b.started_at)))
			ELSE 0.0 END AS overlap_pct,
			b.timezone,
			b.source_device,
			b.source,
			b.original_file_format
		FROM activities a
		JOIN activities b
			ON b.user_id = a.user_id
			AND b.id != a.id
			AND ABS(EXTRACT(EPOCH FROM (b.started_at - a.started_at))) <= $4
			AND `+database.NotFusionSourceSQL("b")+`
			AND b.is_group_secondary = FALSE
		WHERE a.id = $1 AND a.user_id = $5
		ORDER BY ABS(EXTRACT(EPOCH FROM (b.started_at - a.started_at)))
		LIMIT 10`,
		activityID,
		target.StartedAt,
		func() any {
			if target.EndedAt != nil {
				return *target.EndedAt
			}
			return target.StartedAt
		}(),
		timeWindowMin*60,
		userID,
	)
	if err != nil {
		slog.Error("find fusion candidates", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to find fusion candidates", r.URL.Path)
		return
	}
	defer rows.Close()

	result := make([]FusionCandidate, 0)
	for rows.Next() {
		var c FusionCandidate
		if err := rows.Scan(
			&c.ID,
			&c.Title,
			&c.StartedAt,
			&c.DistanceM,
			&c.SportType,
			&c.SubType,
			&c.IsElectric,
			&c.IsIndoor,
			&c.IsVirtual,
			&c.HasHR,
			&c.HasPower,
			&c.HasGPS,
			&c.HasTemperature,
			&c.HasCadence,
			&c.HasAltitude,
			&c.OverlapPct,
			&c.Timezone,
			&c.SourceDevice,
			&c.Source,
			&c.OriginalFileFormat,
		); err != nil {
			slog.Warn("scan fusion candidate failed", "error", err)
			continue
		}
		result = append(result, c)
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}
