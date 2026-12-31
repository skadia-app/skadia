package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// CreateManualActivityRequest is the JSON body for POST /api/v1/activities/manual.
type CreateManualActivityRequest struct {
	SportType      string   `json:"sport_type"`
	SubType        string   `json:"sub_type,omitempty"`
	Title          string   `json:"title,omitempty"`
	Description    string   `json:"description,omitempty"`
	StartedAt      string   `json:"started_at"`
	ElapsedTimeS   float64  `json:"elapsed_time_s"`
	DistanceM      float64  `json:"distance_m,omitempty"`
	ElevationGainM float64  `json:"elevation_gain_m,omitempty"`
	ElevationLossM float64  `json:"elevation_loss_m,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	GearID         string   `json:"gear_id,omitempty"`
	IsElectric     bool     `json:"is_electric,omitempty"`
	IsIndoor       bool     `json:"is_indoor,omitempty"`
	IsVirtual      bool     `json:"is_virtual,omitempty"`
	WorkoutFeel    *int     `json:"workout_feel,omitempty"`
	WorkoutRpe     *int     `json:"workout_rpe,omitempty"`
}

// CreateManualActivity handles POST /api/v1/activities/manual.
func (h *Handler) CreateManualActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.withJSONIdempotency(w, r, userID, routeActivitiesManual, func(w http.ResponseWriter, r *http.Request) {
		h.createManualActivityInner(w, r, userID)
	})
}

func (h *Handler) createManualActivityInner(w http.ResponseWriter, r *http.Request, userID string) {

	req, ok := httputil.DecodeJSON[CreateManualActivityRequest](w, r)
	if !ok {
		return
	}

	if req.SportType == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "sport_type is required", r.URL.Path)
		return
	}
	tuple, patch, err := sport.NormalizeSelectableSportTuple(req.SportType, req.SubType)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	req.SportType = tuple.SportType
	req.SubType = tuple.SubType
	req.IsElectric = req.IsElectric || (patch.IsElectric != nil && *patch.IsElectric)
	req.IsIndoor = req.IsIndoor || (patch.IsIndoor != nil && *patch.IsIndoor) || sport.IsIndoor(tuple.SportType, tuple.SubType)

	req.ElapsedTimeS = math.Round(req.ElapsedTimeS)
	if req.ElapsedTimeS <= 0 || req.ElapsedTimeS > math.MaxInt32 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "elapsed_time_s must be positive", r.URL.Path)
		return
	}
	if req.WorkoutFeel != nil && (*req.WorkoutFeel < 0 || *req.WorkoutFeel > 4) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "workout_feel must be 0-4", r.URL.Path)
		return
	}
	if req.WorkoutRpe != nil && (*req.WorkoutRpe < 1 || *req.WorkoutRpe > 10) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "workout_rpe must be 1-10", r.URL.Path)
		return
	}

	startedAt, err := parseFlexibleTime(req.StartedAt)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid started_at: "+err.Error(), r.URL.Path)
		return
	}

	// Build MetaFile (= the JSON source file stored in S3).
	maf := &sidecar.MetaFile{
		SchemaVersion:  1,
		FileFormat:     "manual",
		SportType:      req.SportType,
		SubType:        req.SubType,
		Title:          req.Title,
		Description:    req.Description,
		StartedAt:      startedAt,
		DistanceM:      req.DistanceM,
		ElevationGainM: req.ElevationGainM,
		Tags:           req.Tags,
		GearID:         req.GearID,
		IsElectric:     req.IsElectric,
		IsIndoor:       req.IsIndoor,
		IsVirtual:      req.IsVirtual,
		IsManualEntry:  true,
		Source:         "manual",
		WorkoutFeel:    req.WorkoutFeel,
		WorkoutRpe:     req.WorkoutRpe,
		CreatedAt:      time.Now().UTC(),
	}

	jsonBytes, err := maf.Marshal()
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to marshal activity", r.URL.Path)
		return
	}

	// Hash includes CreatedAt so each manual creation is unique (no file_hash dedup).
	hash := sha256.Sum256(jsonBytes)
	hashStr := hex.EncodeToString(hash[:])

	// Upload JSON to ShadowFS.
	rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/json",
		FileName:    "manual.json",
		SizeBytes:   int64(len(jsonBytes)),
		FileHash:    hashStr,
		Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
			Format:         "manual",
			Source:         "manual",
			StartedAt:      startedAt,
			SportType:      req.SportType,
			SubType:        req.SubType,
			Title:          req.Title,
			DistanceM:      req.DistanceM,
			ElapsedTimeS:   int(req.ElapsedTimeS),
			ElevationGainM: req.ElevationGainM,
			IsElectric:     req.IsElectric,
			IsIndoor:       req.IsIndoor,
			IsVirtual:      req.IsVirtual,
		}),
	}, bytes.NewReader(jsonBytes))
	if putErr != nil {
		slog.Error("manual activity: ShadowFS.Put failed", "error", putErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store activity file", r.URL.Path)
		return
	}
	manualFileID := rec.ID

	// Build ActivityData for InsertActivity.
	endedAt := startedAt.Add(time.Duration(req.ElapsedTimeS) * time.Second)
	data := &model.ActivityData{
		SportType:      req.SportType,
		SubType:        req.SubType,
		StartedAt:      startedAt,
		EndedAt:        endedAt,
		ElapsedTimeS:   int(req.ElapsedTimeS),
		MovingTimeS:    int(req.ElapsedTimeS),
		DistanceM:      req.DistanceM,
		ElevationGainM: req.ElevationGainM,
		ElevationLossM: req.ElevationLossM,
		IsElectric:     req.IsElectric,
		IsIndoor:       req.IsIndoor,
		IsVirtual:      req.IsVirtual,
		IsManualEntry:  true,
		TotalsOrigins: model.TotalsOrigins{
			Distance:   model.OriginParserDerived,
			Elevation:  model.OriginParserDerived,
			MovingTime: model.OriginParserDerived,
		},
		FileHash:     hashStr,
		FileFormat:   "manual",
		OriginalName: "manual.json",
		Source:       "manual",
	}
	if req.WorkoutFeel != nil {
		data.WorkoutFeel, data.WorkoutFeelValid = *req.WorkoutFeel, true
	}
	if req.WorkoutRpe != nil {
		data.WorkoutRpe = *req.WorkoutRpe
	}

	var activity *model.Activity
	if req.GearID == "" {
		activity, err = h.DB.InsertActivity(r.Context(), userID, data)
	} else {
		// A rejected explicit choice must leave no partially created activity.
		ctx := r.Context()
		err = h.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
			if err := database.LockWorkshopAssignmentsTx(ctx, tx, userID); err != nil {
				return err
			}
			var err error
			activity, err = h.DB.InsertActivityTx(ctx, tx, userID, data)
			if err != nil {
				return err
			}
			_, err = database.SetUserPrimaryGearTx(ctx, tx, userID, req.GearID, []string{activity.ID})
			return err
		})
		if _, conflict := errors.AsType[*database.WorkshopAssignmentConflict](err); conflict || errors.Is(err, database.ErrNotFound) {
			// Rollback is certain for these pre-commit failures. Never delete
			// the source on an ambiguous commit error.
			h.cleanupUnreferencedFiles(ctx, userID, []string{manualFileID})
			if !writeWorkshopAssignmentConflict(w, r, err) {
				httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
			}
			return
		}
	}
	if err != nil {
		slog.Error("manual activity: insert failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create activity", r.URL.Path)
		return
	}

	// Set title, description and the ticked flags via enrichment fields (not in ActivityData/InsertActivity).
	enrichFields := make(map[string]any)
	if req.Title != "" {
		enrichFields["title"] = req.Title
		enrichFields["title_is_manual"] = true
	}
	if req.Description != "" {
		enrichFields["description"] = req.Description
	}
	var manual []string
	for flag, set := range map[string]bool{"is_electric": req.IsElectric, "is_indoor": req.IsIndoor, "is_virtual": req.IsVirtual} {
		if set {
			manual = append(manual, flag)
		}
	}
	if len(manual) > 0 {
		enrichFields["manual_fields"] = manual
	}
	if len(enrichFields) > 0 {
		if err := h.DB.UpdateEnrichmentFields(r.Context(), activity.ID, enrichFields); err != nil {
			slog.Warn("manual activity: set title, description and values set by hand failed", "id", activity.ID, "error", err)
		}
	}

	// Assign user-selected owned tags via AssignActivitiesToTag so both
	// activity_tags and activities.tags stay canonically synced under lock
	// without overwriting trigger-appended modifier tags.
	seenTags := make(map[string]struct{}, len(req.Tags))
	for _, tagID := range req.Tags {
		if tagID == "" {
			continue
		}
		if _, dup := seenTags[tagID]; dup {
			continue
		}
		seenTags[tagID] = struct{}{}
		if _, err := h.DB.AssignActivitiesToTag(r.Context(), tagID, userID, []string{activity.ID}); err != nil {
			slog.Warn("manual activity: assign tag failed", "id", activity.ID, "tag_id", tagID, "error", err)
		}
	}

	// Link file_id on the activity and record ownership on the original file.
	if _, execErr := h.DB.LinkActivityOriginalFileWithOptions(r.Context(), database.ActivityOriginalLink{
		UserID:         userID,
		ActivityID:     activity.ID,
		FileID:         manualFileID,
		OnlyIfUnlinked: true,
	}); execErr != nil {
		slog.Warn("manual activity: set file_id failed", "id", activity.ID, "error", execErr)
	}

	// Stage 1 enrichment: asyncWeather=true, skipStreamEnrichment=true, skipGeo=true (no GPS).
	enrichment.RunStage1(r.Context(), h.DB, userID, activity.ID, data, true, true, enrichment.TrackSources{}, true, h.Stage1Deps)
	if err := enrichment.RunAutoTitle(r.Context(), h.DB, userID, activity.ID); err != nil {
		slog.Warn("manual activity: auto title failed", "id", activity.ID, "error", err)
	}

	if req.GearID != "" {
		err = h.DB.RefreshDirectGearUsage(r.Context(), userID, []string{req.GearID})
	} else {
		err = h.DB.AssignGearByRulesForActivity(r.Context(), userID, activity.ID, req.SportType, req.SubType,
			sport.ModifierValues{IsElectric: req.IsElectric, IsVirtual: req.IsVirtual, IsIndoor: req.IsIndoor})
	}
	if err != nil {
		slog.Warn("manual activity: assign initial gear failed", "id", activity.ID, "error", err)
	}
	allRules, err := h.DB.ListRules(r.Context(), userID)
	if err == nil {
		_, err = h.applyRulesAndReconcile(r.Context(), activity.ID, userID, allRules, automation.Import,
			automation.ApplyOptions{AllowExternal: true}, activitysync.ReconcileOptions{SkipSidecar: true, SkipFilePath: true})
	}
	if err != nil {
		slog.Warn("manual activity: apply rules failed", "id", activity.ID, "error", err)
	}

	if h.AnalyticsInvalidator != nil {
		if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("manual activity analytics invalidate failed", "user_id", userID, "error", err)
		}
	}

	// Write .meta companion for manual activity.
	if h.ShadowFS != nil && manualFileID != "" {
		publish, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
		defer cancel()
		freshAct, err := h.DB.GetActivity(publish, activity.ID)
		if err != nil || freshAct == nil || freshAct.UserID != userID {
			slog.Warn("manual activity: reload for metadata failed", "id", activity.ID, "error", err)
		} else {
			sidecar.WriteMetaCompanion(publish, h.ShadowFS, h.DB, userID, activity.ID, manualFileID, nil, freshAct)
			h.refreshActivityFilePathBestEffort(publish, userID, activity.ID, manualFileID)
		}
	}

	httputil.WriteJSON(w, http.StatusCreated, map[string]string{
		"id":     activity.ID,
		"status": "created",
	})
}

// parseFlexibleTime parses RFC3339 or "2006-01-02T15:04" format.
func parseFlexibleTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02T15:04", s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("expected RFC3339 or 2006-01-02T15:04")
}
