package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

// errReprocessParse marks the failure to parse the stored original.
var errReprocessParse = errors.New("original file could not be parsed")

var errReprocessPending = errors.New("activity import is still pending")
var errReprocessChanged = errors.New("original changed during recompute")

// errNoOriginalFile reports that an activity has no stored original file.
var errNoOriginalFile = errors.New("no original file stored")

// errMultisportParentOriginal reports that an activity is a multisport
// parent. Its stored original holds every session; re-parsing it as one
// activity would overwrite the parent with whole-file data, so it is only
// reprocessed through its children.
var errMultisportParentOriginal = errors.New("multisport parent original is not re-parsed as one activity")

// recomputeOriginal keeps the identity used to read the file alongside the
// parsed data. Only a manual or CSV original carries a sidecar.
type recomputeOriginal struct {
	info    *database.ReprocessInfo
	data    *model.ActivityData
	sidecar *sidecar.ManualActivityFile
}

func (h *Handler) loadRecomputeOriginal(ctx context.Context, activityID, userID string) (*recomputeOriginal, error) {
	info, raw, err := h.loadOriginalActivityFile(ctx, activityID)
	if errors.Is(err, errNoOriginalFile) {
		info, leg, err := h.loadMultisportLeg(ctx, userID, activityID)
		if err != nil {
			return nil, err
		}
		return &recomputeOriginal{info: info, data: leg}, nil
	}
	if err != nil {
		return nil, err
	}

	original := &recomputeOriginal{info: info}
	switch info.FileFormat {
	case "fit", "gpx", "tcx":
		if len(info.FileHash) == sha256.Size*2 && fmt.Sprintf("%x", sha256.Sum256(raw)) != info.FileHash {
			return nil, errReprocessChanged
		}
		original.data, err = parseOriginalStreams(info, raw)
		if err != nil {
			return nil, fmt.Errorf("%w: parse %s: %w", errReprocessParse, info.FileFormat, err)
		}
	case "manual", "strava_csv":
		original.sidecar, err = sidecar.ParseManualActivityFile(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: parse %s JSON: %w", errReprocessParse, info.FileFormat, err)
		}
		strava.RecoverSidecarTotalsFromSourceFields(original.sidecar)
		original.data = activityDataFromManualSidecar(original.sidecar)
	default:
		return nil, fmt.Errorf("unknown format %q for activity %s", info.FileFormat, activityID)
	}
	return original, nil
}

// loadOriginalActivityFile returns the reprocess info of an activity and the
// bytes of its original file, read from ShadowFS under the activity owner's
// user ID. errNoOriginalFile is wrapped when the activity has no file_id,
// errMultisportParentOriginal when it is a multisport parent.
func (h *Handler) loadOriginalActivityFile(ctx context.Context, activityID string) (*database.ReprocessInfo, []byte, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return nil, nil, fmt.Errorf("load reprocess info: %w", err)
	}
	if info != nil && info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info == nil || info.FileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, activityID)
	}
	if info.SportType == "multisport" {
		return nil, nil, fmt.Errorf("%w (activity %s)", errMultisportParentOriginal, activityID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available; cannot reprocess activity %s", activityID)
	}
	rc, err := h.ShadowFS.Get(ctx, info.UserID, info.FileID)
	if err != nil {
		return nil, nil, fmt.Errorf("ShadowFS.Get failed for activity %s (file_id=%s): %w", activityID, info.FileID, err)
	}
	fileBytes, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("read ShadowFS entry %s: %w", info.FileID, err)
	}
	// The stored label can disagree with the stored bytes (older imports
	// relabeled activities without replacing their original). Parse what the
	// file actually is.
	if info.FileFormat == "" {
		info.FileFormat = importutil.DetectContentFormat(fileBytes)
	} else if resolved, corrected := importutil.ResolveStoredFileFormat(info.FileFormat, fileBytes); corrected {
		slog.Warn("reprocess: stored file format label does not match file content",
			"activity_id", activityID, "label", info.FileFormat, "content", resolved)
		info.FileFormat = resolved
	}
	return info, fileBytes, nil
}

// loadMultisportLeg reads the parent original without ever exposing it as
// the child's file. A missing or changed session identity is a hard failure
// before any stored streams, metrics or laps are replaced.
func (h *Handler) loadMultisportLeg(ctx context.Context, userID, childID string) (*database.ReprocessInfo, *model.ActivityData, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, childID)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve multisport original: %w", err)
	}
	if info == nil || info.UserID != userID || info.FileID != "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info.ParentFileID != "" && (info.ParentFileHash == "" || info.FileHash == "") {
		return nil, nil, fmt.Errorf("%w: missing multisport session identity", errReprocessParse)
	}
	if info.ParentFileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available for multisport original")
	}
	rc, err := h.ShadowFS.Get(ctx, userID, info.ParentFileID)
	if err != nil {
		return nil, nil, fmt.Errorf("open multisport original: %w", err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("read multisport original: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != info.ParentFileHash {
		return nil, nil, fmt.Errorf("%w: multisport original hash mismatch", errReprocessParse)
	}
	legs, err := fitimport.ParseMultiSessionFIT(raw, info.ParentFilename)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: parse multisport original: %w", errReprocessParse, err)
	}
	if len(legs) >= 2 {
		for i, leg := range legs {
			if importer.MultisportSessionHash(info.ParentFileHash, i) == info.FileHash {
				info.FileFormat = "fit"
				leg.FileHash = info.FileHash
				return info, leg, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("%w: no matching multisport session", errReprocessParse)
}

// parseFITForReprocess keeps the totals of previously merged activities,
// including legacy same-sport files with several profiles. For a file
// spanning multiple sports, retain the existing single-session fallback.
func parseFITForReprocess(raw []byte, filename string) (*model.ActivityData, error) {
	if activities, err := fitimport.ParseMultiSessionFITForReprocess(raw, filename); err == nil && len(activities) == 1 {
		return activities[0], nil
	}
	return fitimport.ParseFIT(bytes.NewReader(raw), filename)
}

func segmentMatchSportTupleForReprocess(data *model.ActivityData, activity *model.Activity) (string, string) {
	if activity != nil && activity.SportType != "" {
		subType := ""
		if activity.SubType != nil {
			subType = *activity.SubType
		}
		return activity.SportType, subType
	}
	if data == nil {
		return "", ""
	}
	return data.SportType, data.SubType
}

// prepareReprocessSport reconciles the re-parsed sport with the stored sport
// state and returns the sport tuple the activity carries after the reprocess.
//
// A file without a usable activity type (an importer may have applied a
// platform sport after parsing, which the file does not record) carries no
// sport information. The re-parse then keeps the stored system sport instead
// of resetting it to unknown: the parsed reference tuple, or the stored tuple
// when the reference holds no sport and the sport was not set by hand. The
// stored electric, indoor and virtual flags are kept along with it. The stored
// commute flag survives every sport rewrite.
// data's tuple is written to parsed_sport_type/parsed_sub_type, and to
// sport_type/sub_type when rewritesSport is true. A file with a sport is used
// as parsed, completed with the details a connected service added. A manually
// set sport is never used as the system reference.
//
// The kept tuple also goes to parsed_sport_type on purpose. That column is the
// reference a later sport edit is compared with (sport_type_is_manual = edited
// tuple != reference), and the system sport of an imported activity is the
// tuple after importer mapping (a platform sport included), not the raw file
// sport. Writing the file's empty sport there instead would flag a later user
// choice of the activity's own system sport as manual, which then blocks every
// following sport reprocess. When the kept tuple is the stored reference, the
// write is a no-op. When the reference held
// no sport (lost by an earlier reprocess), the stored non-manual sport is the
// only system sport left, whether the importer, a rule or a resolved conflict
// set it, so it becomes the reference again.
//
// When recomputeMovingTime is true, moving time is recomputed with the
// returned tuple (the parser used its own sport's threshold): from the
// streams for GPX, bounded by the device timer for FIT and TCX.
func prepareReprocessSport(data *model.ActivityData, info *database.ReprocessInfo, rewritesSport, recomputeMovingTime bool) (string, string) {
	if info != nil && sport.IsUnspecified(data.SportType) {
		sportType, subType := info.ParsedSportType, info.ParsedSubType
		if sport.IsUnspecified(sportType) && !info.SportTypeIsManual {
			sportType, subType = info.SportType, info.SubType
		}
		if !sport.IsUnspecified(sportType) {
			data.SportType, data.SubType = sportType, subType
			data.IsElectric = data.IsElectric || info.IsElectric
			data.IsIndoor = data.IsIndoor || info.IsIndoor
			data.IsVirtual = data.IsVirtual || info.IsVirtual
		}
	}

	// Rewriting the sport also writes the commute flag. It is no property of the
	// sport, so the stored choice stays, even when a summary file names another.
	if info != nil && rewritesSport {
		data.IsCommute = info.IsCommute
	}

	if info != nil && info.PlatformLinked && data.SportType == info.ParsedSportType {
		keepPlatformSportDetails(data, info)
	}

	sportType, subType := data.SportType, data.SubType
	if !rewritesSport && info != nil && info.SportType != "" {
		sportType, subType = info.SportType, info.SubType
	}

	if recomputeMovingTime {
		activityutil.RecomputeMovingTimeForSport(data, sportType, subType)
	}
	return sportType, subType
}

// keepPlatformSportDetails restores what an importer added from a connected
// service to the sport of the file: a missing subtype and set modifiers. The
// file does not record them, so parsing it again would drop them.
func keepPlatformSportDetails(data *model.ActivityData, info *database.ReprocessInfo) {
	if sport.CanonicalSubTypeID(data.SubType) == "" && info.ParsedSubType != "" {
		data.SubType = info.ParsedSubType
	}
	if !info.SportTypeIsManual {
		data.IsElectric = data.IsElectric || info.IsElectric
		data.IsIndoor = data.IsIndoor || info.IsIndoor
		data.IsVirtual = data.IsVirtual || info.IsVirtual
	}
}

// reprocessFinalActivityData returns a copy of data that carries the sport
// tuple and modifiers the activity has after the reprocess. data itself holds
// the parsed reference tuple; consumers that derive output from the
// activity's sport (Stage 1 labels and tags, the surface gate, the .meta
// companion) need the final state, which differs from it when the sport is
// manual or the sport_type scope was not requested. Without a sport rewrite
// the stored modifiers stay in place, so they are the final ones.
func reprocessFinalActivityData(data *model.ActivityData, info *database.ReprocessInfo, rewritesSport bool, sportType, subType string) *model.ActivityData {
	final := *data
	final.SportType, final.SubType = sportType, subType
	if !rewritesSport && info != nil {
		final.IsElectric = info.IsElectric
		final.IsIndoor = info.IsIndoor
		final.IsVirtual = info.IsVirtual
		final.IsCommute = info.IsCommute
	}
	return &final
}

func activityDataFromManualSidecar(mf *sidecar.ManualActivityFile) *model.ActivityData {
	data := &model.ActivityData{
		FileFormat:      mf.FileFormat,
		Source:          mf.Source,
		SportType:       mf.SportType,
		SubType:         mf.SubType,
		StartedAt:       mf.StartedAt,
		ElapsedTimeS:    int(math.Round(mf.ElapsedTimeS)),
		MovingTimeS:     int(math.Round(mf.MovingTimeS)),
		DistanceM:       mf.DistanceM,
		ElevationGainM:  mf.ElevationGainM,
		ElevationLossM:  mf.ElevationLossM,
		AvgSpeedMS:      mf.AvgSpeedMS,
		MaxSpeedMS:      mf.MaxSpeedMS,
		MaxElevationM:   mf.MaxElevationM,
		MinElevationM:   mf.MinElevationM,
		AvgHeartRate:    mf.AvgHeartRate,
		MaxHeartRate:    mf.MaxHeartRate,
		AvgCadence:      mf.AvgCadence,
		TotalCalories:   mf.TotalCalories,
		AvgTemperatureC: mf.AvgTempC,
		IsElectric:      mf.IsElectric,
		IsIndoor:        mf.IsIndoor,
		IsVirtual:       mf.IsVirtual,
		IsCommute:       mf.IsCommute,
		TotalsOrigins: model.TotalsOrigins{
			Distance:   model.OriginParserDerived,
			Elevation:  model.OriginParserDerived,
			MovingTime: model.OriginParserDerived,
		},
	}
	if mf.ElapsedTimeS > 0 {
		data.EndedAt = mf.StartedAt.Add(time.Duration(data.ElapsedTimeS) * time.Second)
	}
	return data
}

// keepStoredTotalsAbsentFromSidecar fills totals the sidecar does not carry
// from the activity row, so the .meta companion shows the same values the
// metrics rewrite left in the columns (UpdateSidecarActivityMetrics keeps them:
// in SQL for its own columns, as kept file values for the governed totals).
//
// A zero value in the sidecar means "absent", not "zero": sidecar numbers are
// written with omitempty, and older sidecars omit fields added later. A
// reprocess therefore resets only the totals the sidecar carries and cannot
// reset an omitted total to a legitimate zero.
func keepStoredTotalsAbsentFromSidecar(data *model.ActivityData, existing *model.Activity) {
	if data == nil || existing == nil {
		return
	}
	if data.ElapsedTimeS == 0 && existing.ElapsedTimeS != nil {
		data.ElapsedTimeS = *existing.ElapsedTimeS
		if existing.EndedAt != nil {
			data.StartedAt = existing.StartedAt
			data.EndedAt = *existing.EndedAt
		}
	}
	if data.MovingTimeS == 0 && existing.MovingTimeS != nil {
		data.MovingTimeS = *existing.MovingTimeS
	}
	if data.DistanceM == 0 && existing.DistanceM != nil {
		data.DistanceM = *existing.DistanceM
	}
	if data.ElevationGainM == 0 && existing.ElevationGainM != nil {
		data.ElevationGainM = *existing.ElevationGainM
	}
	if data.ElevationLossM == 0 && existing.ElevationLossM != nil {
		data.ElevationLossM = *existing.ElevationLossM
	}
	if data.AvgSpeedMS == 0 && existing.AvgSpeedMS != nil {
		data.AvgSpeedMS = *existing.AvgSpeedMS
	}
	if data.MaxSpeedMS == 0 && existing.MaxSpeedMS != nil {
		data.MaxSpeedMS = *existing.MaxSpeedMS
	}
	if data.MaxElevationM == 0 && existing.MaxElevationM != nil {
		data.MaxElevationM = *existing.MaxElevationM
	}
	if data.MinElevationM == 0 && existing.MinElevationM != nil {
		data.MinElevationM = *existing.MinElevationM
	}
	if data.AvgHeartRate == 0 && existing.AvgHeartRate != nil {
		data.AvgHeartRate = *existing.AvgHeartRate
	}
	if data.MaxHeartRate == 0 && existing.MaxHeartRate != nil {
		data.MaxHeartRate = *existing.MaxHeartRate
	}
	if data.AvgCadence == 0 && existing.AvgCadence != nil {
		data.AvgCadence = *existing.AvgCadence
	}
	if data.TotalCalories == 0 && existing.TotalCalories != nil {
		data.TotalCalories = *existing.TotalCalories
	}
	if data.AvgTemperatureC == 0 && existing.AvgTemperatureC != nil {
		data.AvgTemperatureC = *existing.AvgTemperatureC
	}
}

// manualSidecarEnrichmentFields returns the title of the original, unless the
// user has set one. The description has its own rule (FillImportedDescription).
func manualSidecarEnrichmentFields(mf *sidecar.ManualActivityFile, existing *model.Activity) map[string]any {
	enrichFields := make(map[string]any)
	if mf.Title != "" && (existing == nil || !existing.TitleIsManual) {
		enrichFields["title"] = mf.Title
	}
	return enrichFields
}
