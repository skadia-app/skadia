package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Why a finish gives no timed lap.
const (
	lapReasonNoSecondPass     = "no_second_pass"
	lapReasonNotClosed        = "not_closed"
	lapReasonTooShort         = "too_short"
	lapReasonSportNotSelected = "sport_not_selected"
	lapReasonSportUnsupported = "sport_unsupported"
)

type lapPreviewRequest struct {
	ActivityID        string            `json:"activity_id"`
	Lat               *float64          `json:"lat"`
	Lng               *float64          `json:"lng"`
	SportGroup        string            `json:"sport_group"`
	AllowedPredicates []sport.Predicate `json:"allowed_predicates"`
}

type lapPreview struct {
	// TrackGeoJSON is the line to create the lap course from, empty if the finish gives none.
	TrackGeoJSON string `json:"track_geojson,omitempty"`
	// LengthM is the length of this line.
	LengthM float64      `json:"length_m,omitempty"`
	Laps    []previewLap `json:"laps"`
	// Reason says why there are no laps.
	Reason string `json:"reason,omitempty"`
}

type previewLap struct {
	StartedAt    time.Time   `json:"started_at"`
	ElapsedTimeS int         `json:"elapsed_time_s"`
	DistanceM    float64     `json:"distance_m"`
	Coordinates  [][]float64 `json:"coordinates"` // lng, lat
}

// PreviewLapCourse returns the lap course that starts at a point of an own
// activity, and the laps of this activity that it would time.
//
// POST /api/v1/segments/lap-preview
func (h *Handler) PreviewLapCourse(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[lapPreviewRequest](w, r)
	if !ok {
		return
	}
	if uuid.Validate(req.ActivityID) != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id must be a UUID", r.URL.Path)
		return
	}
	if req.Lat == nil || req.Lng == nil || math.Abs(*req.Lat) > 90 || math.Abs(*req.Lng) > 180 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "lat and lng must be a position", r.URL.Path)
		return
	}
	activity, err := h.DB.GetActivity(r.Context(), req.ActivityID)
	if err != nil {
		slog.Error("lap preview: load activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	preview, err := h.previewLapCourse(r.Context(), activity, req)
	if errors.Is(err, database.ErrSegmentValidation) {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("lap preview failed", "activity_id", activity.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to preview laps", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, preview)
}

func (h *Handler) previewLapCourse(ctx context.Context, activity *model.Activity, req lapPreviewRequest) (*lapPreview, error) {
	subType := ""
	if activity.SubType != nil {
		subType = *activity.SubType
	}
	bucketKey, hasBucket := database.SegmentMatchBucketKey(activity.SportType, subType, database.SegmentMatchActivityContext{
		IsIndoor: activity.IsIndoor, IsVirtual: activity.IsVirtual, IsElectric: activity.IsElectric,
	})
	sportSelected, err := database.LapCourseAcceptsBucket(req.SportGroup, req.AllowedPredicates, bucketKey)
	if err != nil {
		return nil, err
	}
	preview := &lapPreview{Laps: []previewLap{}}
	if !hasBucket || !sportSelected {
		preview.Reason = lapReasonSportNotSelected
		if supported, err := database.LapCourseSupportsBucket(bucketKey); err != nil {
			return nil, err
		} else if !supported {
			preview.Reason = lapReasonSportUnsupported
		}
		return preview, nil
	}
	stream, _, err := h.DB.GetEffectiveGPSStream(ctx, activity.ID)
	if err != nil {
		return nil, fmt.Errorf("get GPS stream: %w", err)
	}
	if len(stream) < minSegmentMatchPoints {
		preview.Reason = lapReasonTooShort
		return preview, nil
	}
	first, reason := firstLap(stream, *req.Lat, *req.Lng)
	if reason != "" {
		preview.Reason = reason
		return preview, nil
	}
	track, err := json.Marshal(model.GeoJSONLineString{Type: "LineString", Coordinates: lapCoordinates(first)})
	if err != nil {
		return nil, fmt.Errorf("encode lap: %w", err)
	}
	line, endpoints, err := h.DB.LapCourseLine(ctx, string(track))
	if errors.Is(err, database.ErrLapCourseTooShort) {
		preview.Reason = lapReasonTooShort
		return preview, nil
	}
	if err != nil {
		return nil, err
	}
	ride := newFinishRide(stream, endpoints.StartLat, endpoints.StartLng)
	laps := ride.laps(endpoints.LengthM)
	if len(laps) == 0 {
		preview.Reason = lapReasonTooShort
		return preview, nil
	}
	preview.TrackGeoJSON = line
	preview.LengthM = endpoints.LengthM
	for _, l := range laps {
		points := ride.points(l)
		preview.Laps = append(preview.Laps, previewLap{
			StartedAt:    stream[l.start].Time,
			ElapsedTimeS: ride.elapsedSeconds(l),
			DistanceM:    estimateSubTrackLength(points),
			Coordinates:  lapCoordinates(points),
		})
	}
	return preview, nil
}

// firstLap returns the points from the first pass of a position to the next pass,
// or why there is none. The course finishes where the first pass was, so the next
// pass has to come close to that point.
func firstLap(stream []database.GPSStreamPoint, lat, lng float64) (points []database.GPSStreamPoint, reason string) {
	passes := newFinishRide(stream, lat, lng).passes
	if len(passes) == 0 {
		return nil, lapReasonNoSecondPass
	}
	start := passes[0]
	ride := newFinishRide(stream, stream[start].Lat, stream[start].Lng)
	for _, end := range ride.passes {
		if end > start {
			return ride.points(lap{start: start, end: end}), ""
		}
	}
	if len(passes) > 1 {
		return nil, lapReasonNotClosed
	}
	return nil, lapReasonNoSecondPass
}

func lapCoordinates(points []database.GPSStreamPoint) [][]float64 {
	coordinates := make([][]float64, len(points))
	for i, point := range points {
		coordinates[i] = []float64{point.Lng, point.Lat}
	}
	return coordinates
}
