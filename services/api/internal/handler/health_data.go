package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ── Mobile Health Data Ingest ────────────────────────────────────────────────

// healthIngestRequest is the body for POST /import/health-data.
type healthIngestRequest struct {
	Type string          `json:"type"` // resting_hr|sleep|hrv|weight|blood_pressure
	Date string          `json:"date"` // YYYY-MM-DD
	Data json.RawMessage `json:"data"`
}

type healthIngestResponse struct {
	Status    string   `json:"status"`
	NotStored []string `json:"not_stored,omitempty"`
}

// IngestHealthData accepts health data payloads from the mobile app and stores
// them by the same rule as every import. Fields that already hold a value from a
// better source are kept and named in not_stored.
//
// POST /api/v1/import/health-data
func (h *Handler) IngestHealthData(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.withJSONIdempotency(w, r, userID, routeImportHealthData, func(w http.ResponseWriter, r *http.Request) {
		h.ingestHealthDataInner(w, r, userID)
	})
}

func (h *Handler) ingestHealthDataInner(w http.ResponseWriter, r *http.Request, userID string) {

	req, ok := httputil.DecodeJSON[healthIngestRequest](w, r)
	if !ok {
		return
	}
	if req.Type == "" || req.Date == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "type and date required", r.URL.Path)
		return
	}

	const source = "mobile"
	var measured time.Time
	origin := model.HealthOrigin{DateOnly: true}
	if req.Type == "hrv" || req.Type == "weight" || req.Type == "blood_pressure" {
		instant, err := time.Parse(time.RFC3339, req.Date)
		if err == nil && req.Type != "hrv" {
			measured = instant.UTC()
			origin.DateOnly = false
		} else {
			// Date-only readings retain their original UTC day, including
			// replays after an account time zone change.
			day, err := time.Parse(time.DateOnly, req.Date)
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid measurement date", r.URL.Path)
				return
			}
			measured = day
			if req.Type != "hrv" {
				// Weight and blood pressure allow multiple daily readings.
				now := time.Now().UTC()
				measured = day.Add(now.Truncate(time.Second).Sub(now.Truncate(24 * time.Hour)))
			}
		}
	}

	var saveErr error
	var notStored []string // values that lost to a better source
	var hasPulse bool

	switch req.Type {

	case "hrv":
		var d struct {
			RmssdMS   *float64 `json:"rmssd_ms"`
			SdrrMS    *float64 `json:"sdrr_ms"`
			TimeOfDay *string  `json:"time_of_day"`
		}
		if err := json.Unmarshal(req.Data, &d); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid hrv data", r.URL.Path)
			return
		}
		timeOfDay := "daily_avg"
		if d.TimeOfDay != nil && *d.TimeOfDay != "" {
			timeOfDay = *d.TimeOfDay
		}
		snap := &model.HealthHRVSnapshot{
			Origin:        origin,
			UserID:        userID,
			MeasuredAtUTC: measured,
			RmssdMS:       d.RmssdMS,
			SdrrMS:        d.SdrrMS,
			TimeOfDay:     &timeOfDay,
			SourceType:    source,
		}
		saveErr = h.DB.UpsertHealthHRVSnapshot(r.Context(), snap)
		notStored = snap.Origin.NotStored

	case "sleep":
		var d struct {
			SleepStartUTC string `json:"sleep_start_utc"`
			SleepEndUTC   string `json:"sleep_end_utc"`
			DeepSeconds   *int   `json:"deep_seconds"`
			LightSeconds  *int   `json:"light_seconds"`
			RemSeconds    *int   `json:"rem_seconds"`
			AwakeSeconds  *int   `json:"awake_seconds"`
			ScoreOverall  *int   `json:"score_overall"`
		}
		if err := json.Unmarshal(req.Data, &d); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid sleep data", r.URL.Path)
			return
		}
		if _, err := time.Parse(time.DateOnly, req.Date); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid sleep date", r.URL.Path)
			return
		}
		var start, end *time.Time
		for i, raw := range []string{d.SleepStartUTC, d.SleepEndUTC} {
			if raw == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid sleep timestamp", r.URL.Path)
				return
			}
			if i == 0 {
				start = &at
			} else {
				end = &at
			}
		}
		sleep := &model.HealthSleep{
			UserID:        userID,
			CalendarDate:  req.Date,
			SleepStartUTC: start,
			SleepEndUTC:   end,
			DeepSeconds:   d.DeepSeconds,
			LightSeconds:  d.LightSeconds,
			RemSeconds:    d.RemSeconds,
			AwakeSeconds:  d.AwakeSeconds,
			ScoreOverall:  d.ScoreOverall,
			SourceType:    source,
		}
		saveErr = h.DB.UpsertMobileSleep(r.Context(), sleep)
		notStored = sleep.Origin.NotStored

	case "blood_pressure":
		var d struct {
			Systolic  int  `json:"systolic"`
			Diastolic int  `json:"diastolic"`
			Pulse     *int `json:"pulse"`
		}
		if err := json.Unmarshal(req.Data, &d); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid blood_pressure data", r.URL.Path)
			return
		}
		if d.Pulse != nil && (*d.Pulse < 30 || *d.Pulse > 250) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "pulse must be 30-250", r.URL.Path)
			return
		}
		bp := &model.HealthBloodPressure{
			UserID:        userID,
			MeasuredAtUTC: measured,
			Origin:        origin,
			Systolic:      &d.Systolic,
			Diastolic:     &d.Diastolic,
			Pulse:         d.Pulse,
			SourceType:    source,
		}
		saveErr = h.DB.UpsertHealthBloodPressure(r.Context(), bp)
		notStored = bp.Origin.NotStored
		hasPulse = d.Pulse != nil

	case "weight":
		var d struct {
			WeightG     int      `json:"weight_g"`
			BMI         *float64 `json:"bmi"`
			BodyFatPct  *float64 `json:"body_fat_pct"`
			MuscleMassG *int     `json:"muscle_mass_g"`
			BoneMassG   *int     `json:"bone_mass_g"`
		}
		if err := json.Unmarshal(req.Data, &d); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid weight data", r.URL.Path)
			return
		}
		if d.WeightG <= 0 {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "weight_g must be positive", r.URL.Path)
			return
		}
		entry := &model.HealthWeightEntry{
			UserID:        userID,
			MeasuredAtUTC: measured,
			Origin:        origin,
			WeightG:       d.WeightG,
			BMI:           d.BMI,
			BodyFatPct:    d.BodyFatPct,
			MuscleMassG:   d.MuscleMassG,
			BoneMassG:     d.BoneMassG,
			SourceType:    source,
		}
		saveErr = h.DB.UpsertHealthWeightEntry(r.Context(), entry)
		notStored = entry.Origin.NotStored

	case "resting_hr":
		var d struct {
			RestingHR *int `json:"resting_hr_bpm"`
		}
		if err := json.Unmarshal(req.Data, &d); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid resting_hr data", r.URL.Path)
			return
		}
		summary := &model.HealthDailySummary{
			UserID:           userID,
			CalendarDate:     req.Date,
			RestingHeartRate: d.RestingHR,
			SourceType:       source,
		}
		saveErr = h.DB.UpsertHealthDailySummary(r.Context(), summary)
		notStored = summary.Origin.NotStored

	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown health data type: "+req.Type, r.URL.Path)
		return
	}

	if saveErr != nil {
		if errors.Is(saveErr, database.ErrIncompleteSleep) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", saveErr.Error(), r.URL.Path)
			return
		}
		slog.Error("health ingest failed", "type", req.Type, "error", saveErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save health data", r.URL.Path)
		return
	}

	// Pulse measurements also feed the readiness score.
	if hasPulse || req.Type == "hrv" || req.Type == "sleep" || req.Type == "resting_hr" {
		h.invalidateHealthAnalytics(userID, req.Type)
	}

	httputil.WriteJSON(w, http.StatusOK, healthIngestResponse{Status: "ok", NotStored: notStored})
}

// invalidateHealthAnalytics has the scores that use a new health value
// computed again. The value itself is already stored.
func (h *Handler) invalidateHealthAnalytics(userID, kind string) {
	if h.AnalyticsInvalidator == nil {
		return
	}
	if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
		slog.Warn("health value: analytics invalidate failed", "type", kind, "user_id", userID, "error", err)
	}
}

// defaultRange returns from/to query params, defaulting to the last month up
// to the present day of the account. When useTimestamp is true the defaults
// are formatted as RFC3339; otherwise as YYYY-MM-DD.
func (h *Handler) defaultRange(r *http.Request, userID string, useTimestamp bool) (from, to string, err error) {
	from = r.URL.Query().Get("from")
	to = r.URL.Query().Get("to")
	if from != "" && to != "" {
		return from, to, nil
	}
	now, err := h.DB.AccountNow(r.Context(), userID)
	if err != nil {
		return "", "", err
	}
	format := time.DateOnly
	if useTimestamp {
		format = time.RFC3339
	}
	return cmp.Or(from, now.AddDate(0, -1, 0).Format(format)), cmp.Or(to, now.Format(format)), nil
}

// healthListHandler creates a handler that fetches a typed health list with date range filtering.
func healthListHandler[T any](
	h *Handler,
	fetch func(ctx context.Context, userID, from, to string) ([]T, error),
	useTimestamp bool,
	label string,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := httputil.RequireUserID(w, r)
		if !ok {
			return
		}
		var items []T
		from, to, err := h.defaultRange(r, userID, useTimestamp)
		if err == nil {
			items, err = fetch(r.Context(), userID, from, to)
		}
		if err != nil {
			slog.Error("get "+label+" failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get "+label, r.URL.Path)
			return
		}
		if items == nil {
			items = []T{}
		}
		httputil.WriteJSON(w, http.StatusOK, items)
	}
}

func (h *Handler) GetHealthDailySummaries(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthDailySummaries, false, "health daily summaries")(w, r)
}
func (h *Handler) GetHealthSleep(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthSleep, false, "health sleep")(w, r)
}
func (h *Handler) GetHealthHRV(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthHRV, true, "health hrv")(w, r)
}
func (h *Handler) GetHealthWeight(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthWeight, true, "health weight")(w, r)
}

// POST /health/weight — manual weight entry creation
func (h *Handler) CreateHealthWeightEntry(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.withJSONIdempotency(w, r, userID, routeHealthWeight, func(w http.ResponseWriter, r *http.Request) {
		h.createHealthWeightEntryInner(w, r, userID)
	})
}

func (h *Handler) createHealthWeightEntryInner(w http.ResponseWriter, r *http.Request, userID string) {

	create, ok := httputil.DecodeJSON[model.HealthWeightCreate](w, r)
	if !ok {
		return
	}
	if create.WeightG <= 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "weight_g must be a positive integer", r.URL.Path)
		return
	}

	measuredAt, ok := parseMeasuredAt(w, r, create.MeasuredAtUTC)
	if !ok {
		return
	}

	entry := &model.HealthWeightEntry{
		UserID:             userID,
		MeasuredAtUTC:      measuredAt,
		WeightG:            create.WeightG,
		BMI:                create.BMI,
		BodyFatPct:         create.BodyFatPct,
		MuscleMassG:        create.MuscleMassG,
		BoneMassG:          create.BoneMassG,
		PercentHydration:   create.PercentHydration,
		VisceralFatMassG:   create.VisceralFatMassG,
		BasalMet:           create.BasalMet,
		ActiveMet:          create.ActiveMet,
		PhysiqueRating:     create.PhysiqueRating,
		MetabolicAge:       create.MetabolicAge,
		VisceralFatRating:  create.VisceralFatRating,
		SubcutaneousFatPct: create.SubcutaneousFatPct,
		ProteinPct:         create.ProteinPct,
		SkeletalMusclePct:  create.SkeletalMusclePct,
		LeanBodyMassG:      create.LeanBodyMassG,
		TotalBodyWaterL:    create.TotalBodyWaterL,
		SourceType:         model.ManualSource(create.Override),
	}

	if err := h.DB.UpsertHealthWeightEntry(r.Context(), entry); err != nil {
		writeHealthEntryError(w, r, "weight entry", err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, entry)
}

// writeHealthEntryError answers a failed manual entry. A conflict means that
// another source holds the value and the client may ask to replace it.
func writeHealthEntryError(w http.ResponseWriter, r *http.Request, what string, err error) {
	if errors.Is(err, database.ErrHealthConflict) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", err.Error(), r.URL.Path)
		return
	}
	slog.Error("create "+what+" failed", "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save "+what, r.URL.Path)
}

// bloodPressureCreate is the request body for POST /health/blood-pressure.
type bloodPressureCreate struct {
	Override   bool   `json:"override"`
	MeasuredAt string `json:"measured_at"` // RFC3339
	Systolic   int    `json:"systolic"`
	Diastolic  int    `json:"diastolic"`
	Pulse      *int   `json:"pulse"`
}

// POST /health/blood-pressure — manual blood pressure entry creation
func (h *Handler) CreateHealthBloodPressure(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.withJSONIdempotency(w, r, userID, routeHealthBloodPressure, func(w http.ResponseWriter, r *http.Request) {
		h.createHealthBloodPressureInner(w, r, userID)
	})
}

func (h *Handler) createHealthBloodPressureInner(w http.ResponseWriter, r *http.Request, userID string) {

	req, ok := httputil.DecodeJSON[bloodPressureCreate](w, r)
	if !ok {
		return
	}

	if req.Systolic < 60 || req.Systolic > 300 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "systolic must be 60-300", r.URL.Path)
		return
	}
	if req.Diastolic < 30 || req.Diastolic > 200 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "diastolic must be 30-200", r.URL.Path)
		return
	}
	if req.Pulse != nil && (*req.Pulse < 30 || *req.Pulse > 250) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "pulse must be 30-250", r.URL.Path)
		return
	}

	measuredAt, ok := parseMeasuredAt(w, r, req.MeasuredAt)
	if !ok {
		return
	}

	entry := &model.HealthBloodPressure{
		UserID:        userID,
		MeasuredAtUTC: measuredAt,
		Systolic:      &req.Systolic,
		Diastolic:     &req.Diastolic,
		Pulse:         req.Pulse,
		SourceType:    model.ManualSource(req.Override),
	}

	if err := h.DB.UpsertHealthBloodPressure(r.Context(), entry); err != nil {
		writeHealthEntryError(w, r, "blood pressure entry", err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, entry)
}

// restingHeartRateCreate is the request body for POST /health/resting-heart-rate.
type restingHeartRateCreate struct {
	Override         bool   `json:"override"`
	MeasuredAt       string `json:"measured_at"` // RFC3339
	RestingHeartRate int    `json:"resting_heart_rate"`
}

// CreateHealthRestingHeartRate stores the resting heart rate a person enters.
// It counts for the day of the measurement in the account time zone.
//
// POST /health/resting-heart-rate
func (h *Handler) CreateHealthRestingHeartRate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.withJSONIdempotency(w, r, userID, routeHealthRestingHeartRate, func(w http.ResponseWriter, r *http.Request) {
		h.createHealthRestingHeartRateInner(w, r, userID)
	})
}

func (h *Handler) createHealthRestingHeartRateInner(w http.ResponseWriter, r *http.Request, userID string) {
	req, ok := httputil.DecodeJSON[restingHeartRateCreate](w, r)
	if !ok {
		return
	}
	if req.RestingHeartRate < 20 || req.RestingHeartRate > 250 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "resting_heart_rate must be 20-250", r.URL.Path)
		return
	}
	measuredAt, ok := parseMeasuredAt(w, r, req.MeasuredAt)
	if !ok {
		return
	}
	day, err := h.DB.InAccountZone(r.Context(), userID, measuredAt)
	if err != nil {
		writeHealthEntryError(w, r, "resting heart rate", err)
		return
	}
	summary := &model.HealthDailySummary{
		UserID:           userID,
		CalendarDate:     day.Format(time.DateOnly),
		RestingHeartRate: &req.RestingHeartRate,
		SourceType:       model.ManualSource(req.Override),
	}
	if err := h.DB.UpsertHealthDailySummary(r.Context(), summary); err != nil {
		writeHealthEntryError(w, r, "resting heart rate", err)
		return
	}
	h.invalidateHealthAnalytics(userID, "resting_hr")
	httputil.WriteJSON(w, http.StatusCreated, summary)
}

func (h *Handler) GetHealthReadiness(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthReadiness, false, "health readiness")(w, r)
}
func (h *Handler) GetHealthTrainingLoad(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthTrainingLoad, false, "health training load")(w, r)
}
func (h *Handler) GetHealthStress(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthStress, true, "health stress")(w, r)
}
func (h *Handler) GetHealthSpO2(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthSpO2, true, "health spo2")(w, r)
}
func (h *Handler) GetHealthBloodPressure(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthBloodPressure, true, "health blood pressure")(w, r)
}
func (h *Handler) GetHealthFitnessAge(w http.ResponseWriter, r *http.Request) {
	healthListHandler(h, h.DB.GetHealthFitnessAge, false, "health fitness age")(w, r)
}

// parseMeasuredAt reads the time of a manual entry. An entry without a time
// was measured now.
func parseMeasuredAt(w http.ResponseWriter, r *http.Request, s string) (time.Time, bool) {
	if s == "" {
		return time.Now().UTC(), true
	}
	at, err := time.Parse(time.RFC3339, s)
	if err != nil || !model.ValidMeasurementTime(at) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid measurement time", r.URL.Path)
		return time.Time{}, false
	}
	return at.UTC(), true
}

// GET /health/overview
func (h *Handler) GetHealthOverview(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	overview, err := h.DB.GetHealthOverview(r.Context(), userID)
	if err != nil {
		slog.Error("get health overview failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get health overview", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, overview)
}
