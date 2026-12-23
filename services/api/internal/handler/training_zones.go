package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// TrainingZonesResponse is the top-level response for GET /api/v1/training-zones.
type TrainingZonesResponse struct {
	Sports []SportZones `json:"sports"`
}

// SportZones groups all zone details for a sport and sub-sport.
type SportZones struct {
	Sport      int16  `json:"sport"`     // FIT sport ID
	SubSport   int16  `json:"sub_sport"` // FIT sub-sport ID, 0 for the sport as a whole
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type"`
	SportLabel string `json:"sport_label"`
	// Zones by type: "hr", "power" and "speed", and "thresholds" and "profile"
	// for thresholds without zones.
	Zones map[string]*ZoneDetail `json:"zones"`
	// EffectiveFTP is the FTP the training load uses. It is left out for sports
	// that are not measured by power and have no value of their own.
	EffectiveFTP *pmc.FTP `json:"effective_ftp,omitempty"`
}

// ZoneDetail holds the configuration for one zone type.
type ZoneDetail struct {
	ZoneNames                []string  `json:"zone_names"`
	ZoneHighs                []float64 `json:"zone_highs"`
	ThresholdHeartRate       *int16    `json:"threshold_heart_rate,omitempty"`
	FunctionalThresholdPower *int32    `json:"functional_threshold_power,omitempty"`
	ThresholdSpeedMps        *float64  `json:"threshold_speed_mps,omitempty"`
	SourceType               string    `json:"source_type"`
}

func newSportZones(sportID, subSportID int16) *SportZones {
	sportType := fitimport.SportToString(typedef.Sport(sportID))
	subType := fitimport.SubSportToString(typedef.SubSport(subSportID))
	return &SportZones{
		Sport:      sportID,
		SubSport:   subSportID,
		SportType:  sportType,
		SubType:    subType,
		SportLabel: sport.SportDetailLabel(sportType, subType),
		Zones:      make(map[string]*ZoneDetail),
	}
}

// modelZoneToDetail converts a model.TrainingZone into the API ZoneDetail DTO.
func modelZoneToDetail(z *model.TrainingZone) *ZoneDetail {
	d := &ZoneDetail{
		// Thresholds without zones have no lists.
		ZoneNames:          append([]string{}, z.ZoneNames...),
		ZoneHighs:          append([]float64{}, z.ZoneHighs...),
		ThresholdHeartRate: z.ThresholdHeartRate,
		SourceType:         z.SourceType,
	}
	if z.FunctionalThresholdPower != nil {
		d.FunctionalThresholdPower = z.FunctionalThresholdPower
	}
	if z.ThresholdSpeedMps != nil {
		v := float64(*z.ThresholdSpeedMps)
		d.ThresholdSpeedMps = &v
	}
	return d
}

// groupBySubSport returns the zones of a sport with one entry for the sport as
// a whole, also without zones, and one for each sub-sport. The zones must be
// ordered by sub-sport.
func groupBySubSport(zones []model.TrainingZone, sportID int16) []*SportZones {
	groups := []*SportZones{newSportZones(sportID, 0)}
	for i := range zones {
		z := &zones[i]
		if z.Sport != sportID {
			continue
		}
		if groups[len(groups)-1].SubSport != z.SubSport {
			groups = append(groups, newSportZones(z.Sport, z.SubSport))
		}
		groups[len(groups)-1].Zones[z.ZoneType] = modelZoneToDetail(z)
	}
	return groups
}

// GetTrainingZonesAll returns all training zones for the authenticated user,
// grouped by sport and sub-sport, with the FTP that applies to each. Sports of
// the user's activities that have no zones yet are listed without zones.
//
// GET /api/v1/training-zones
func (h *Handler) GetTrainingZonesAll(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Single query for all zone rows (avoids N+1).
	allZones, err := h.DB.GetTrainingZones(r.Context(), userID, nil, nil)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", fmt.Sprintf("failed to list zones: %v", err), r.URL.Path)
		return
	}

	profile, err := h.DB.GetUserProfile(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", fmt.Sprintf("failed to load profile: %v", err), r.URL.Path)
		return
	}
	sportIDs, err := h.DB.GetAllTrainingZoneSports(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", fmt.Sprintf("failed to list sports: %v", err), r.URL.Path)
		return
	}

	resp := TrainingZonesResponse{Sports: make([]SportZones, 0, len(sportIDs))}
	for _, sid := range sportIDs {
		for _, g := range groupBySubSport(allZones, sid) {
			ftp := pmc.EffectiveFTP(allZones, profile, g.Sport, g.SubSport)
			if ftp.Origin == pmc.FTPFromZones || pmc.MeasuredByPower(g.Sport) {
				g.EffectiveFTP = &ftp
			}
			resp.Sports = append(resp.Sports, *g)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// updateTrainingZonesRequest is the body accepted by PUT /api/v1/training-zones.
type updateTrainingZonesRequest struct {
	Sport                    int16     `json:"sport"`
	SubSport                 int16     `json:"sub_sport"`
	ZoneType                 string    `json:"zone_type"`
	ZoneNames                []string  `json:"zone_names"`
	ZoneHighs                []float64 `json:"zone_highs"`
	ThresholdHeartRate       *int16    `json:"threshold_heart_rate,omitempty"`
	FunctionalThresholdPower *int32    `json:"functional_threshold_power,omitempty"`
	ThresholdSpeedMps        *float64  `json:"threshold_speed_mps,omitempty"`
	MaxHeartRate             *int16    `json:"max_heart_rate,omitempty"`
	HrCalcType               *int16    `json:"hr_calc_type,omitempty"`
	PwrCalcType              *int16    `json:"pwr_calc_type,omitempty"`
}

// UpdateTrainingZones saves training zone data for a single sport/sub_sport/zone_type
// with source_type = 'manual_override' (highest priority, always wins).
//
// PUT /api/v1/training-zones
func (h *Handler) UpdateTrainingZones(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[updateTrainingZonesRequest](w, r)
	if !ok {
		return
	}

	// --- Validation ---

	if len(req.ZoneNames) == 0 || len(req.ZoneHighs) == 0 {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "zone_names and zone_highs must be non-empty", r.URL.Path)
		return
	}
	if len(req.ZoneNames) != len(req.ZoneHighs) {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "zone_names and zone_highs must have the same length", r.URL.Path)
		return
	}
	if len(req.ZoneNames) < 2 || len(req.ZoneNames) > 10 {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "zone count must be between 2 and 10", r.URL.Path)
		return
	}

	if req.SubSport < 0 || req.SubSport > int16(typedef.SubSportInvalid) {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "sub_sport must be a FIT sub-sport ID", r.URL.Path)
		return
	}
	if req.SubSport == int16(typedef.SubSportInvalid) {
		req.SubSport = 0 // "not set" is the sport as a whole
	}

	// zone_highs must be strictly ascending
	for i := range len(req.ZoneHighs) - 1 {
		if req.ZoneHighs[i] >= req.ZoneHighs[i+1] {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "zone_highs must be strictly ascending", r.URL.Path)
			return
		}
	}

	switch req.ZoneType {
	case model.ZoneTypeHR:
		if req.ThresholdHeartRate == nil || *req.ThresholdHeartRate <= 0 {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "threshold_heart_rate must be > 0 for HR zones", r.URL.Path)
			return
		}
	case model.ZoneTypePower:
		if req.FunctionalThresholdPower == nil || *req.FunctionalThresholdPower <= 0 {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", "functional_threshold_power must be > 0 for power zones", r.URL.Path)
			return
		}
	case model.ZoneTypeSpeed:
		// threshold_speed_mps is optional for speed zones; no extra check required
	default:
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", fmt.Sprintf("unknown zone_type %q (expected: hr, power, speed)", req.ZoneType), r.URL.Path)
		return
	}

	// --- Build model and upsert ---

	var tsMps *float32
	if req.ThresholdSpeedMps != nil {
		v := float32(*req.ThresholdSpeedMps)
		tsMps = &v
	}

	zone := &model.TrainingZone{
		UserID:                   userID,
		Sport:                    req.Sport,
		SubSport:                 req.SubSport,
		ZoneType:                 req.ZoneType,
		ZoneNames:                req.ZoneNames,
		ZoneHighs:                req.ZoneHighs,
		ThresholdHeartRate:       req.ThresholdHeartRate,
		FunctionalThresholdPower: req.FunctionalThresholdPower,
		ThresholdSpeedMps:        tsMps,
		MaxHeartRate:             req.MaxHeartRate,
		HrCalcType:               req.HrCalcType,
		PwrCalcType:              req.PwrCalcType,
	}

	if err := h.DB.UpsertTrainingZonesManual(r.Context(), zone); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", fmt.Sprintf("failed to save training zones: %v", err), r.URL.Path)
		return
	}

	// Trigger background TSS recompute so historical PMC values reflect the new thresholds.
	if h.PMC != nil {
		entityName := "TSS-Neuberechnung"
		jobID, created, err := h.registerJobGuarded(r.Context(), userID,
			"recompute_all_tss", nil, &entityName, 0)
		if err != nil {
			slog.Error("failed to create TSS recompute job", "err", err, "user_id", userID)
		} else if created {
			pmcSvc := h.PMC
			shutdown.Go(jobID, func(ctx context.Context) {
				err := pmcSvc.RecomputeAllTSS(ctx, userID)
				if err != nil {
					_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, true, err.Error())
				} else {
					_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, false, "")
				}
			})
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
