package enrichment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ringsaturn/tzf"
	suncalc "github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

var (
	tzFinder     tzf.F
	tzFinderOnce sync.Once
)

func getTimezoneFinderInstance() tzf.F {
	tzFinderOnce.Do(func() {
		var err error
		tzFinder, err = tzf.NewDefaultFinder()
		if err != nil {
			slog.Error("failed to init timezone finder", "error", err)
		}
	})
	return tzFinder
}

// DetermineTimezone returns the IANA timezone string for given coordinates.
// Note: tzf expects longitude first, then latitude.
func DetermineTimezone(lat, lng float64) string {
	finder := getTimezoneFinderInstance()
	if finder == nil {
		return ""
	}
	return finder.GetTimezoneName(lng, lat)
}

// StartTimezone returns the time zone at the start position. It is empty without
// one, for a virtual activity, whose positions are simulated, and for a zone the
// database does not know.
func StartTimezone(ctx context.Context, q interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}, activityID string, data *model.ActivityData) (string, error) {
	if !hasStartPosition(data) || data.IsVirtual {
		return "", nil
	}
	tz := DetermineTimezone(data.StartLat, data.StartLng)
	if tz == "" {
		return "", nil
	}
	known, err := database.KnowsTimeZone(ctx, q, tz)
	if err != nil {
		return "", err
	}
	if !known {
		slog.Warn("the database does not know the time zone", "activity_id", activityID, "timezone", tz)
		return "", nil
	}
	return tz, nil
}

func stage1FallbackTimezone(data *model.ActivityData) string {
	// The two FIT Activity clocks describe the same instant, yielding
	// a fixed offset rather than a timezone with daylight saving rules.
	if !data.LocalTimestamp.IsZero() && !data.LocalTimestampUTC.IsZero() {
		offset := data.LocalTimestamp.Sub(data.LocalTimestampUTC)
		if offset >= -14*time.Hour && offset <= 14*time.Hour {
			return formatStage1TimezoneOffset(int(offset.Minutes()))
		}
	}

	// DeviceSettings supplies a fallback in quarter-hour increments.
	// The device can report one that no zone has.
	if data.DeviceTzOffsetQuarters != 0 {
		offset := formatStage1TimezoneOffset(int(data.DeviceTzOffsetQuarters) * 15)
		if _, err := timezone.LoadRecorded(offset); err == nil {
			return offset
		}
	}
	return ""
}

// formatStage1TimezoneOffset returns the stored offset as signed HH:MM.
func formatStage1TimezoneOffset(minutes int) string {
	sign := "+"
	if minutes < 0 {
		sign = "-"
		minutes = -minutes
	}
	return fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60)
}

// RunImportGeo runs geo-enrichment (summits, settlements, forests, water,
// borders, surfaces).
// It must be called AFTER activity_tracks has been written (Phase 1 InsertTrack),
// because every geo query reads from activity_tracks.track_full.
// This is a separate function from RunStage1 so that the import path (service.go)
// can defer geo work to Phase 2 while still running scalar enrichment in Phase 0.
func RunImportGeo(ctx context.Context, db *database.DB, userID, activityID string, sportType string, isVirtual bool, graphReader routing.GraphReader) error {
	if settled, err := SettlePlacesWithoutPositions(ctx, db, userID, activityID); err != nil || settled {
		return err
	}
	enrichSettings, settingsErr := db.GetEnrichmentSettings(ctx, userID)
	if settingsErr != nil {
		return settingsErr
	}

	geoSettings := allGeoEnabled()
	if enrichSettings != nil {
		geoSettings = geoSettingsFromModel(enrichSettings)
	}

	if !isVirtual {
		geoSettings.RuleUserID = userID
	}
	geoErr := RunGeoEnrichment(ctx, db, activityID, geoSettings)

	// Skip surface detection for virtual/indoor activities and water sports —
	// OSM road surface matching produces nonsensical results for these.
	skipSurfaces := isVirtual || isWaterSport(sportType)
	if !skipSurfaces {
		trackSettings := enrichSettings
		if trackSettings == nil {
			trackSettings = defaultSurfaceTrackAnalysisSettings()
		}
		var surfStream []EnrichmentStreamPoint
		if graphReader != nil {
			var err error
			surfStream, err = getEnrichmentStream(ctx, db, userID, activityID)
			if err != nil {
				return errors.Join(geoErr, err)
			}
		}
		if err := EnrichTrackAnalysis(ctx, db, activityID, trackSettings, graphReader, surfStream); err != nil {
			return errors.Join(geoErr, err)
		}
		if trackSettings.EnableSurfaceDetection {
			return errors.Join(geoErr, db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "surfaces"))
		}
	}
	return geoErr
}

// GoNativeModules lists enrichment modules that run in Go SQL (not via ML service).
// Read-only — do not modify at runtime.
var GoNativeModules = map[string]bool{
	"summits": true, "settlements": true, "forests": true,
	"water": true, "borders": true, "surfaces": true,
	"stops": true, "ascents": true, "intervals": true,
	"lifts": true,
}

// enableDEMEnrichment controls whether Open-Meteo elevation correction is applied.
// Disabled until a local DEM solution (e.g. SRTM tiles) is available.
// The Open-Meteo elevation API rate-limits aggressively under any sustained load.
const enableDEMEnrichment = false

// intensityTag rates an activity by its power relative to the FTP. Without a
// known FTP the load describes the intensity.
func intensityTag(data *model.ActivityData, ftp pmc.FTP) string {
	if ftp.Watts > 0 && ftp.Origin != pmc.FTPDefault {
		// The factor itself is derivable from NP/FTP in the frontend — not stored separately
		switch factor := data.NormalizedPowerW / float64(ftp.Watts); {
		case factor < 0.65:
			return "locker"
		case factor < 0.80:
			return "aerob"
		case factor < 0.95:
			return "schwellenbereich"
		default:
			return "hochintensiv"
		}
	}
	if data.MovingTimeS <= 0 {
		return ""
	}
	// Prefer a positive TSS, otherwise use a positive TRIMP.
	for _, load := range [...]float64{data.TSS, data.TRIMP} {
		if load > 0 { // also leaves out NaN
			switch perHour := load / (float64(data.MovingTimeS) / 3600.0); {
			case perHour < 60:
				return "locker"
			case perHour < 100:
				return "moderat"
			default:
				return "hochintensiv"
			}
		}
	}
	return ""
}

// RunStage1 executes synchronous enrichment for an activity after upload.
// This includes time-of-day, intensity, round-trip detection, and autotags.
// When asyncWeather is true, the weather fetch runs in a background goroutine so it
// does not block the import path (tags are applied later by automation rules).
// When skipStreamEnrichment is true, RunStreamEnrichment is NOT called — the caller is
// responsible for calling it separately after streams have been written to the DB
// (import path: activity_streams is empty until InsertStreams completes in Phase 1).
func RunStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, asyncWeather bool, skipStreamEnrichment bool, graphReader routing.GraphReader, skipGeo bool, deps *Stage1Deps) {
	_ = runStage1(ctx, db, userID, activityID, data, asyncWeather, skipStreamEnrichment, graphReader, skipGeo, deps, stage1Standalone)
}

// RunImportStage1 prepares only the scalar data. The caller coordinates
// weather, streams and geo after the track and import rules have committed.
func RunImportStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return runStage1(ctx, db, userID, activityID, data, false, true, nil, true, deps, stage1Import)
}

// RunFusionStage1 determines light, intensity and system tags of a merged
// activity. The merge has set the time zone, and the recompute of its recording
// provides everything else; only without GPS the place names come from here,
// because a location set by hand is not part of the recording. The caller
// fetches weather synchronously before running enrichment rules.
func RunFusionStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return runStage1(ctx, db, userID, activityID, data, false, true, nil, true, deps, stage1Fusion)
}

type stage1Mode uint8

const (
	stage1Standalone stage1Mode = iota
	stage1Import
	stage1Fusion
)

func runStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, asyncWeather bool, skipStreamEnrichment bool, graphReader routing.GraphReader, skipGeo bool, deps *Stage1Deps, mode stage1Mode) error {
	coordinated := mode != stage1Standalone
	weatherFetcher, geocoder := resolveStage1Deps(deps)
	fields := make(map[string]any)
	if mode == stage1Import {
		// Retire missing measurements from the previous recording, too.
		for _, field := range []string{"intensity", "time_of_day", "sunrise_at", "sunset_at", "efficiency_factor", "variability_index", "aerobic_decoupling"} {
			fields[field] = nil
		}
	}
	var sourceErr error

	// Load user profile for HR-based calculations
	profile, profileErr := db.GetUserProfile(ctx, userID)
	if profileErr != nil {
		slog.Warn("stage1: could not load user profile", "user_id", userID, "error", profileErr)
		profile = &model.UserProfile{}
		sourceErr = profileErr
	}

	addLightFields(fields, data)

	if mode != stage1Fusion {
		tz, err := StartTimezone(ctx, db.Pool, activityID, data)
		if err != nil {
			slog.Warn("stage1: could not check the time zone", "activity_id", activityID, "error", err)
			sourceErr = errors.Join(sourceErr, err)
		}
		if tz == "" {
			tz = stage1FallbackTimezone(data)
		}
		if tz != "" {
			fields["timezone"] = tz
		}
	}

	// TRIMP calculation (requires HR stream)
	if len(data.Streams) > 0 {
		var hrStream []int
		for _, s := range data.Streams {
			if s.HeartRate != nil && *s.HeartRate > 0 {
				hrStream = append(hrStream, int(*s.HeartRate))
			}
		}
		if len(hrStream) > 30 {
			maxHR := profile.EffectiveMaxHR()
			restingHR := profile.EffectiveRestingHR()
			trimp := pmc.CalculateTRIMP(hrStream, restingHR, maxHR)
			if trimp > 0 {
				// This estimate is only an input for intensity. Coordinated runs
				// publish TRIMP through the final load calculation.
				if !coordinated {
					fields["trimp"] = trimp
				}
				data.TRIMP = trimp
			}
		}
	}

	if mode != stage1Fusion {
		maps.Copy(fields, PowerRatioFields(data.AvgPowerW, data.NormalizedPowerW, data.AvgHeartRate))
	}

	// Without a stream (a merge derives the value on its own) nothing can be
	// said. With one, an effort that is not steady clears an older value.
	if len(data.Streams) > 0 {
		kind, err := db.GetRecordingKind(ctx, activityID)
		if err != nil {
			slog.Warn("stage1: aerobic decoupling skipped", "activity_id", activityID, "error", err)
			sourceErr = errors.Join(sourceErr, err)
		} else {
			streams := slices.Clone(data.Streams)
			// Trims and splits narrow the window and keep the whole stream.
			window := editor.Window{}.Within(editor.ParsedTiming(data).Window)
			window.FillPower(streams, kind)
			fields["aerobic_decoupling"] = AerobicDecoupling(window.Filter(streams))
		}
	}

	// Without the zones or the profile the FTP is unknown. An intensity based
	// on another one would stay.
	ftp, ftpErr := pmc.FTP{}, error(nil)
	if data.NormalizedPowerW > 0 {
		zones, err := db.GetTrainingZones(ctx, userID, &data.FitSportID, nil)
		if err != nil {
			slog.Warn("stage1: could not load training zones", "activity_id", activityID, "error", err)
			sourceErr = errors.Join(sourceErr, err)
		}
		ftp, ftpErr = pmc.EffectiveFTP(zones, profile, data.FitSportID, data.FitSubSportID), errors.Join(profileErr, err)
	}
	if tag := intensityTag(data, ftp); tag != "" && ftpErr == nil {
		fields["intensity"] = tag
	}

	// DEM elevation correction via Open-Meteo (best effort, before reverse
	// geocoding). Disabled (enableDEMEnrichment). It writes no
	// elevation_source: that mirror belongs to the totals write path
	// (database.ApplyActivityTotalsTx). Enabling this block requires storing
	// the dem elevation decision for the corrected altitude through that
	// path; without it the DEM altitude would sit under a device mirror and
	// the check would treat it as recorded altitude.
	if enableDEMEnrichment && data.HasGPS && len(data.Streams) > 0 {
		// Collect the coordinates from the streams.
		demLats := make([]float64, 0, len(data.Streams))
		demLngs := make([]float64, 0, len(data.Streams))
		demIndices := make([]int, 0, len(data.Streams))
		for i, s := range data.Streams {
			if s.Lat != nil && s.Lng != nil {
				demLats = append(demLats, *s.Lat)
				demLngs = append(demLngs, *s.Lng)
				demIndices = append(demIndices, i)
			}
		}
		if len(demLats) > 0 {
			if demElevs, err := FetchDEMElevations(ctx, demLats, demLngs); err == nil {
				// Altitude pointer slice for applyDEMCorrectionToStreams.
				altPtrs := make([]*float64, len(data.Streams))
				for i := range data.Streams {
					altPtrs[i] = data.Streams[i].AltitudeM
				}
				applyDEMCorrectionToStreams(altPtrs, demElevs, demIndices)
				// Write the corrected values back.
				for i := range data.Streams {
					data.Streams[i].AltitudeM = altPtrs[i]
				}
			} else {
				slog.Warn("DEM elevation fetch failed (non-fatal)", "activity_id", activityID, "err", err)
			}
		}
	}

	if mode == stage1Standalone || mode == stage1Fusion && !data.HasGPS {
		_ = addLocationFields(ctx, db, userID, data, geocoder, fields)
	}

	// Weather enrichment — case-based, 1–2 readings stored in activity_weather.
	// Streams are not yet available here, so summit/midpoint GPS is unknown.
	// Stream-Refinement (summit/midpoint GPS) runs in service.go after stream insert.
	// Skip virtual activities — GPS is simulated, weather at virtual location is irrelevant.
	if mode == stage1Standalone && hasStartPosition(data) && !data.StartedAt.IsZero() && !data.IsVirtual {
		if asyncWeather {
			// Import path: tracked by shutdown supervisor so graceful shutdown
			// cancels in-flight weather fetches and waits for clean exit.
			shutdown.Go("weather-enrichment:"+activityID, func(bgCtx context.Context) {
				work, err := db.ActivityWork(dbaccount.InheritWork(bgCtx, ctx), activityID, userID)
				if err != nil {
					slog.Warn("stage1: resolve weather activity", "activity_id", activityID, "error", err)
					return
				}
				fetchAndInsertWeather(work, db, userID, activityID, data, weatherFetcher)
			})
		} else {
			fetchAndInsertWeather(ctx, db, userID, activityID, data, weatherFetcher)
		}
	}

	// Title from source file (e.g. GPX <metadata><name> / <trk><name>)
	if data.Title != "" {
		existing, err := db.GetActivity(ctx, activityID)
		if err != nil {
			slog.Warn("stage1: load existing title state failed", "activity_id", activityID, "error", err)
		}
		if err == nil && existing != nil && !existing.TitleIsManual {
			fields["title"] = data.Title
		}
	}

	// Auto-tags we want to ensure are present on the activity, plus system-tag
	// intents resolved by system_code inside runStage1ModifierTagBlock. We
	// intentionally do NOT load the current tags array here and write it back —
	// that pattern has a read-modify-write race against parallel automation-rule
	// workers that also touch activities.tags. Instead we collect intents up
	// front, resolve live tag names and removal locks atomically inside the
	// helper tx, and merge them atomically in SQL via array || + unnest DISTINCT.
	var customAutoTags []string
	addCustomAutoTag := func(name string) {
		if slices.Contains(customAutoTags, name) {
			return
		}
		customAutoTags = append(customAutoTags, name)
	}

	var systemTagPlan []stage1SystemTagIntent

	// Sub-type to automatic tag conversion:
	// - cycling + commuting sub_type  → system tag is_commute ("Pendeln"), clear sub_type
	// - strength_training/hiit + amrap → tag "AMRAP"
	// - strength_training/hiit + emom  → tag "EMOM"
	// - sail_race / ultra sub_type     → system tag race ("Wettkampf")
	if data.SubType == "commuting" && data.SportType == "cycling" {
		// Set is_commute=true and queue the live is_commute tag name for merge.
		// Under the skip-flag transaction the trigger's Direction-B (is_commute
		// -> tag append) is suspended, while Direction-A updates is_commute from
		// tags when tags change. Resolving the live name via system_code and
		// merging it keeps is_commute in sync before resync runs at commit.
		fields["is_commute"] = true
		fields["sub_type"] = ""
		data.SubType = "" // prevent downstream use
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_commute",
			defaultName: "Pendeln",
			color:       "#6B7280",
			textColor:   "#FFFFFF",
			description: "Automatisch bei Pendel-Aktivitäten (Sync mit is_commute)",
			assignedBy:  "system",
		})
	}
	if (data.SportType == "strength_training" || data.SportType == "hiit") && data.SubType == "amrap" {
		addCustomAutoTag("AMRAP")
	}
	if (data.SportType == "strength_training" || data.SportType == "hiit") && data.SubType == "emom" {
		addCustomAutoTag("EMOM")
	}

	// Race sub-sports (FIT SubSport) → system tag race ("Wettkampf")
	raceSubSports := map[string]bool{
		"sail_race": true,
		"ultra":     true,
	}
	if raceSubSports[data.SubType] {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:   "race",
			defaultName:  "Wettkampf",
			color:        "#DC2626",
			textColor:    "#FFFFFF",
			description:  "Automatisch bei Wettkampf-Aktivitäten",
			assignedBy:   "enrichment",
			checkRemoval: true,
		})
	}

	// E-Bike tag is cycling-specific. Other electric sports keep the generic
	// is_electric flag without receiving this system tag.
	if shouldSyncEBikeSystemTag(data) {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_electric",
			defaultName: "E-Bike",
			color:       "#16A34A",
			textColor:   "#FFFFFF",
			description: "Automatisch bei elektrischen Radfahrten",
			assignedBy:  "auto",
		})
	}

	// Indoor tag: if is_indoor is true, ensure Indoor system tag is in tags array
	// and link in activity_tags junction table.
	if data.IsIndoor {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:  "is_indoor",
			defaultName: "Indoor",
			color:       "#3B82F6",
			textColor:   "#FFFFFF",
			description: "Automatisch bei Indoor-Aktivitäten (Sync mit is_indoor)",
			assignedBy:  "auto",
		})
	}

	// Virtual: enforce exclude_from_heatmap.
	// Tag sync ("virtuell" <-> is_virtual) runs via DB trigger, not enrichment,
	// so activities without GPS also receive the tag.
	if data.IsVirtual {
		fields["exclude_from_heatmap"] = true
	}

	// Manual activity tag: if is_manual_entry is true, ensure manual_entry ("manuell") tag
	if data.IsManualEntry {
		systemTagPlan = append(systemTagPlan, stage1SystemTagIntent{
			systemCode:   "manual_entry",
			defaultName:  "manuell",
			color:        "#6B7280",
			textColor:    "#FFFFFF",
			description:  "Manuell erstellte Aktivität",
			assignedBy:   "enrichment",
			checkRemoval: true,
		})
	}

	if len(fields) == 0 && len(customAutoTags) == 0 && len(systemTagPlan) == 0 {
		return sourceErr
	}

	// Atomic system-modifier-tag block. The whole sequence runs inside
	// WithSystemModifierTagSyncSuspended so:
	//  - the BEFORE UPDATE trigger does not perform Direction-B/C/D writes
	//    per row (resync repairs once at commit instead);
	//  - any failure in the middle rolls back every write — modifier flags,
	//    activities.tags and activity_tags cannot end up partially applied
	//    as they previously could under the fire-and-forget best-effort
	//    pattern.
	if err := runStage1ModifierTagBlock(ctx, db, activityID, userID, fields, customAutoTags, systemTagPlan); err != nil {
		slog.Error("stage1 modifier tag block failed", "activity_id", activityID, "error", err)
		resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = db.Pool.Exec(resetCtx,
			`UPDATE activities SET enrichment_status = 'pending' WHERE id = $1 AND enrichment_status = 'running'`,
			activityID)
		return err
	}
	if coordinated {
		return sourceErr
	}

	var enrichSettings *model.EnrichmentSettings
	if s, err := db.GetEnrichmentSettings(ctx, userID); err != nil {
		slog.Warn("stage1: could not load enrichment settings, running all geo modules",
			"user_id", userID, "error", err)
	} else {
		enrichSettings = s
	}

	geoSettings := allGeoEnabled()
	if enrichSettings != nil {
		geoSettings = geoSettingsFromModel(enrichSettings)
	}

	// Geo enrichment (peaks, settlements, forests, water, borders) — Go SQL, no NATS.
	// Skipped when caller sets skipGeo (e.g. scoped recompute without geo checkbox).
	if !skipGeo {
		if data.HasGPS {
			if err := RunGeoEnrichment(ctx, db, activityID, geoSettings); err != nil {
				slog.Warn("stage1: geo enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
			}
		}

		if !skipStreamEnrichment {
			streamSettings := allStreamEnabled()
			if enrichSettings != nil {
				streamSettings = streamSettingsFromModel(enrichSettings)
			}
			if err := RunStreamEnrichment(ctx, db, userID, activityID, streamSettings); err != nil {
				slog.Warn("stage1: stream enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
			}
		}

		// Surfaces enrichment — requires GPS track data.
		// Skip for virtual/indoor activities and water sports — OSM road surface
		// matching produces nonsensical results for these.
		if data.HasGPS && !data.IsVirtual {
			if !isWaterSport(data.SportType) {
				trackSettings := enrichSettings
				if trackSettings == nil {
					trackSettings = defaultSurfaceTrackAnalysisSettings()
				}
				var surfStream []EnrichmentStreamPoint
				if !skipStreamEnrichment && graphReader != nil {
					surfStream, _ = getEnrichmentStream(ctx, db, userID, activityID)
				}
				if err := EnrichTrackAnalysis(ctx, db, activityID, trackSettings, graphReader, surfStream); err != nil {
					slog.Warn("stage1: surfaces enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
				}
			}
		}
	}

	return sourceErr
}

func addLightFields(fields map[string]any, data *model.ActivityData) {
	// Time of day (requires GPS + start/end time; skip virtual — GPS is simulated)
	if usableLocation(data) && !data.EndedAt.Before(data.StartedAt) {
		if periods := TimeOfDayPeriods(data.StartLat, data.StartLng, data.StartedAt, data.EndedAt); len(periods) > 0 {
			fields["time_of_day"] = periods
		}

		sun := CalculateSunTimes(
			data.StartLat, data.StartLng, data.EndLat, data.EndLng,
			data.StartedAt, data.EndedAt, data.Streams,
		)
		if sun.SunriseAt != nil {
			fields["sunrise_at"] = *sun.SunriseAt
		}
		if sun.SunsetAt != nil {
			fields["sunset_at"] = *sun.SunsetAt
		}
	}

}

// RefreshImportLight handles a rule changing the virtual flag. It never
// regenerates intensity, title or automatic modifier tags.
func RefreshImportLight(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData) error {
	fields := map[string]any{"time_of_day": nil, "sunrise_at": nil, "sunset_at": nil}
	addLightFields(fields, data)
	return db.UpdateEnrichmentFields(ctx, activityID, fields)
}

func addLocationFields(ctx context.Context, db *database.DB, userID string, data *model.ActivityData, geocoder ReverseGeocoder, fields map[string]any) error {
	var result error
	// Reverse geocoding (PostGIS primary; optional external fallback via user
	// settings — Nominatim or Photon when osm_boundaries has no match).
	// Skip virtual activities: GPS is simulated.
	if hasStartPosition(data) && !data.IsVirtual {
		geo, err := geocoder.Reverse(ctx, db, userID, data.StartLat, data.StartLng)
		result = errors.Join(result, err)
		if geo != nil && err == nil {
			if geo.City != "" {
				fields["start_city"] = geo.City
			}
			if geo.State != "" {
				fields["start_state"] = geo.State
			}
			if geo.Country != "" {
				fields["start_country"] = geo.Country
			}
			if geo.CountryCode != "" {
				fields["start_country_code"] = geo.CountryCode
			}
		}
	}
	if (data.EndLat != 0 || data.EndLng != 0) && !data.IsVirtual {
		geo, err := geocoder.Reverse(ctx, db, userID, data.EndLat, data.EndLng)
		result = errors.Join(result, err)
		if geo != nil && err == nil {
			if geo.City != "" {
				fields["end_city"] = geo.City
			}
			if geo.Country != "" {
				fields["end_country"] = geo.Country
			}
			if geo.CountryCode != "" {
				fields["end_country_code"] = geo.CountryCode
			}
		}
	}

	return result
}

// RefreshImportLocations resolves the endpoints after import rules have
// decided whether the track is virtual. A failed lookup keeps geo blocked.
func RefreshImportLocations(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	fields := map[string]any{"start_city": nil, "start_state": nil, "start_country": nil, "start_country_code": nil, "end_city": nil, "end_country": nil, "end_country_code": nil}
	if data.HasGPS {
		_, geocoder := resolveStage1Deps(deps)
		if err := addLocationFields(ctx, db, userID, data, geocoder, fields); err != nil {
			return err
		}
	}
	return db.UpdateEnrichmentFields(ctx, activityID, fields)
}

// hasStartPosition reports whether the activity has a start position. Only
// (0, 0) means missing; a point on the equator or the prime meridian has one
// zero coordinate and is valid.
func hasStartPosition(d *model.ActivityData) bool {
	return d.StartLat != 0 || d.StartLng != 0
}

func usableLocation(d *model.ActivityData) bool {
	return !d.IsVirtual && !d.StartedAt.IsZero() && hasStartPosition(d) && math.Abs(d.StartLat) <= 90 && math.Abs(d.StartLng) <= 180
}

func shouldSyncEBikeSystemTag(data *model.ActivityData) bool {
	return data != nil && data.SportType == "cycling" && data.IsElectric
}

// stage1SystemTagIntent represents one system tag that Stage 1 wants to resolve
// via system_code and link to the activity inside the atomic modifier-tag block.
// The plan is collected up front (purely in memory) so the block can run inside
// the helper transaction without per-tag pool queries.
type stage1SystemTagIntent struct {
	systemCode   string
	defaultName  string
	color        string
	textColor    string
	description  string
	assignedBy   string
	checkRemoval bool
}

type stage1ResolvedTag struct {
	tagID        string
	liveName     string
	assignedBy   string
	checkRemoval bool
	label        string
}

// stage1ModifierTagFault is the signature of the fault-injection hook that
// runStage1ModifierTagBlock invokes for tests after queuing all of its
// writes. Returning a non-nil error forces the helper transaction to roll
// back, letting tests assert observable consistency under partial failure.
type stage1ModifierTagFault func(ctx context.Context, tx pgx.Tx, activityID string) error

// stage1ModifierTagFaultHook holds the active fault hook (or nil). It uses
// atomic.Pointer so concurrent tests can install/clear it without racing
// against the production read in runStage1ModifierTagBlock. Production
// builds never store a non-nil pointer here.
var stage1ModifierTagFaultHook atomic.Pointer[stage1ModifierTagFault]

// runStage1ModifierTagBlock writes the modifier columns, the system tag
// upserts, the junction rows, and the auto-tag merge into activities.tags
// in one helper transaction. WithSystemModifierTagSyncSuspendedForUser acquires
// LockUserTagAutomationLifecycleTx first, locks the activity row
// (ORDER BY id FOR NO KEY UPDATE), sets skadia.skip_system_modifier_tag_sync,
// invokes fn, and runs skadia_resync_system_modifier_tags($1) once at commit.
// Inside fn, all resolved tag rows together with all 4 modifier system tags are
// locked in one deterministic PK-ordered query (ORDER BY id FOR NO KEY UPDATE)
// so lock order stays strictly lifecycle -> activities -> tags (complete set).
//
// Any failure inside the block rolls back every write: a partial state
// where modifier flags are set but the system tag is missing (or vice
// versa) is no longer reachable.
func runStage1ModifierTagBlock(
	ctx context.Context,
	db *database.DB,
	activityID, userID string,
	fields map[string]any,
	customAutoTags []string,
	systemTagPlan []stage1SystemTagIntent,
) error {
	return db.WithSystemModifierTagSyncSuspendedForUser(ctx, "stage1_enrichment", userID, []string{activityID}, func(ctx context.Context, tx pgx.Tx) error {
		// 1. Resolve/ensure all planned system tags via system_code (with
		// skadia_ensure_system_tag fallback so existing custom tags are never hijacked).
		resolved := make([]stage1ResolvedTag, 0, len(systemTagPlan)+len(customAutoTags))
		resolvedIDs := make([]string, 0, len(systemTagPlan)+len(customAutoTags))
		seenTagIDs := make(map[string]struct{}, len(systemTagPlan)+len(customAutoTags))

		for _, intent := range systemTagPlan {
			tagID, liveName, err := database.EnsureSystemTagTx(
				ctx, tx, userID, intent.systemCode, intent.defaultName,
				intent.color, intent.textColor, "system", intent.description,
			)
			if err != nil {
				return fmt.Errorf("stage1: ensure tag %q: %w", intent.systemCode, err)
			}
			resolved = append(resolved, stage1ResolvedTag{
				tagID:        tagID,
				liveName:     liveName,
				assignedBy:   intent.assignedBy,
				checkRemoval: intent.checkRemoval,
				label:        intent.systemCode,
			})
			if _, ok := seenTagIDs[tagID]; !ok {
				seenTagIDs[tagID] = struct{}{}
				resolvedIDs = append(resolvedIDs, tagID)
			}
		}

		for _, tagName := range customAutoTags {
			if _, err := tx.Exec(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
				VALUES ($1, $2, '#6B7280', '#FFFFFF', 'custom', false, false)
				ON CONFLICT (user_id, name) DO NOTHING
			`, userID, tagName); err != nil {
				return fmt.Errorf("stage1: ensure custom tag %q: %w", tagName, err)
			}
			var tagID string
			if err := tx.QueryRow(ctx, `
				SELECT id::text FROM tags WHERE user_id = $1 AND name = $2 AND NOT is_system
			`, userID, tagName).Scan(&tagID); err != nil {
				return fmt.Errorf("stage1: lookup custom tag %q: %w", tagName, err)
			}
			resolved = append(resolved, stage1ResolvedTag{
				tagID:        tagID,
				liveName:     tagName,
				assignedBy:   "enrichment",
				checkRemoval: true,
				label:        tagName,
			})
			if _, ok := seenTagIDs[tagID]; !ok {
				seenTagIDs[tagID] = struct{}{}
				resolvedIDs = append(resolvedIDs, tagID)
			}
		}

		// 2. Lock the complete required tag set (all resolved tags UNION all 4
		// modifier system tags since resync runs at commit) in one deterministic
		// PK-ordered query AFTER the activity lock, and reload live names.
		liveNames := make(map[string]string, len(resolvedIDs)+4)
		rows, err := tx.Query(ctx, `
			SELECT id::text, name
			FROM tags
			WHERE user_id = $1
			  AND (
			      id = ANY($2::uuid[])
			      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
			  )
			ORDER BY id
			FOR NO KEY UPDATE
		`, userID, resolvedIDs)
		if err != nil {
			return fmt.Errorf("stage1: lock resolved tags: %w", err)
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return fmt.Errorf("stage1: scan locked tag: %w", err)
			}
			liveNames[id] = name
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("stage1: iterate locked tags: %w", err)
		}

		tagsToMerge := make([]string, 0, len(resolved))
		appendTagName := func(name string) {
			if name == "" || slices.Contains(tagsToMerge, name) {
				return
			}
			tagsToMerge = append(tagsToMerge, name)
		}

		// 3. Link each resolved tag after checking activity_tag_removals
		// (for non-modifier system and custom tags) so removed tags are neither linked nor
		// merged into activities.tags.
		for _, item := range resolved {
			if item.checkRemoval {
				var removed bool
				if err := tx.QueryRow(ctx,
					`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
					activityID, item.tagID,
				).Scan(&removed); err != nil {
					return fmt.Errorf("stage1: check removal %q: %w", item.label, err)
				}
				if removed {
					continue
				}
			}
			if err := db.LinkActivityTagTx(ctx, tx, activityID, item.tagID, item.assignedBy); err != nil {
				return fmt.Errorf("stage1: link tag %q: %w", item.label, err)
			}
			name := liveNames[item.tagID]
			if name == "" {
				name = item.liveName
			}
			appendTagName(name)
		}

		// 4. Write enrichment fields (is_commute, sub_type, exclude_from_heatmap,
		// timezone, …) inside the same tx so they roll back on any later error.
		if len(fields) > 0 {
			if err := db.UpdateEnrichmentFieldsTx(ctx, tx, activityID, fields); err != nil {
				return fmt.Errorf("stage1: update enrichment fields: %w", err)
			}
		}

		// 5. Merge resolved tag names atomically. The Direction-A leg of the
		// trigger (tags array → modifier flag) still runs even with the skip
		// flag set, so writing the live modifier tag names here keeps the
		// modifier flags in sync; resync at commit handles the modifier
		// junction denormalization once for the activity.
		if len(tagsToMerge) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE activities
				SET tags = (
					SELECT ARRAY(SELECT DISTINCT unnest(COALESCE(tags, '{}') || $2::text[]))
				)
				WHERE id = $1
			`, activityID, tagsToMerge); err != nil {
				return fmt.Errorf("stage1: merge auto-tags: %w", err)
			}
		}

		// 6. Test fault-injection seam. Production builds leave the pointer
		// nil; tests Store a hook to assert rollback behaviour without having
		// to corrupt the SQL surface. atomic.Pointer keeps this race-free
		// when other tests in the same package run in parallel.
		if hookPtr := stage1ModifierTagFaultHook.Load(); hookPtr != nil {
			if err := (*hookPtr)(ctx, tx, activityID); err != nil {
				return err
			}
		}
		return nil
	})
}

// fetchAndInsertWeather fetches weather data for an activity and inserts readings + tags.
func fetchAndInsertWeather(parentCtx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, weather WeatherFetcher) {
	if weather == nil {
		weather = defaultWeatherFetcher{}
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()

	var minElevPtr, maxElevPtr *float64
	if data.MinElevationM != 0 {
		v := data.MinElevationM
		minElevPtr = &v
	}
	if data.MaxElevationM != 0 {
		v := data.MaxElevationM
		maxElevPtr = &v
	}
	weatherReqs := BuildWeatherRequests(
		data.StartLat, data.StartLng, data.StartedAt,
		data.ElapsedTimeS,
		minElevPtr, maxElevPtr,
		nil, nil, 0, // summit point not yet known
		0, 0, 0, // midpoint GPS not yet known
		nil, nil,
		model.DefaultWeatherPrefs(),
	)
	if len(weatherReqs) == 0 {
		return
	}
	readings, err := weather.FetchReadings(ctx, weatherReqs)
	if err != nil {
		slog.Warn("stage1: weather fetch failed (non-fatal)", "activity_id", activityID, "error", err)
		return
	}
	prefs, err := db.GetWeatherPrefs(ctx, userID)
	if err == nil {
		err = db.ReplaceActivityWeather(ctx, userID, activityID, readings, prefs.AutoTags)
	}
	if err != nil {
		slog.Warn("stage1: weather update failed", "activity_id", activityID, "error", err)
	}
}

// dayPeriod defines a named time-of-day period with its boundaries.
type dayPeriod struct {
	name  string
	start time.Time // inclusive
	end   time.Time // exclusive
}

// TimeOfDayPeriods returns all time-of-day periods an activity passes through,
// based on astronomical sun position at the given coordinates.
//
// Periods (chronological order for a day):
//   - nacht:               astronomical night (sun below -18°)
//   - astronomische-daemmerung: astronomical twilight (-18° to -12°)
//   - nautische-daemmerung:     nautical twilight (-12° to -6°)
//   - buergerliche-daemmerung:  civil twilight (-6° to sunrise/sunset)
//   - goldene-stunde:           golden hour (sun 0° to 6°)
//   - tag:                      full daylight (sun above 6°)
//
// Morning and evening periods of the same type are merged (e.g. only one
// "goldene-stunde" even if both morning and evening golden hour are touched).
func TimeOfDayPeriods(lat, lng float64, start, end time.Time) []string {
	times := suncalc.GetTimes(start, lat, lng)

	// Build ordered periods for the day. Some times can be zero (polar regions);
	// we skip those and let the surrounding periods absorb the gap.
	nightEnd := times[suncalc.NightEnd].Value // astro dawn
	nauticalDawn := times[suncalc.NauticalDawn].Value
	dawn := times[suncalc.Dawn].Value // civil dawn
	sunrise := times[suncalc.Sunrise].Value
	goldenHourEnd := times[suncalc.GoldenHourEnd].Value
	goldenHourStart := times[suncalc.GoldenHour].Value
	sunset := times[suncalc.Sunset].Value
	dusk := times[suncalc.Dusk].Value // civil dusk
	nauticalDusk := times[suncalc.NauticalDusk].Value
	night := times[suncalc.Night].Value // astro night

	// The first altitude crossed on a summer morning determines the
	// twilight that lasts across midnight. Extend just that period on
	// either side of the start day's solar events.
	early, late := start.Add(-24*time.Hour), start.Add(48*time.Hour)
	switch {
	case nightEnd.IsZero() && !nauticalDawn.IsZero():
		nightEnd, night = early, late
	case nauticalDawn.IsZero() && !dawn.IsZero():
		nauticalDawn, nauticalDusk = early, late
	case dawn.IsZero() && !sunrise.IsZero():
		dawn, dusk = early, late
	}

	// Build the period list; skip periods where boundaries are zero (polar)
	var periods []dayPeriod

	addPeriod := func(name string, s, e time.Time) {
		if s.IsZero() || e.IsZero() {
			return
		}
		if !e.After(s) {
			return
		}
		periods = append(periods, dayPeriod{name, s, e})
	}

	// Morning half
	addPeriod("nacht", early, nightEnd)
	addPeriod("astronomische-daemmerung", nightEnd, nauticalDawn)
	addPeriod("nautische-daemmerung", nauticalDawn, dawn)
	addPeriod("buergerliche-daemmerung", dawn, sunrise)
	addPeriod("goldene-stunde", sunrise, goldenHourEnd)

	// Daytime
	addPeriod("tag", goldenHourEnd, goldenHourStart)

	// Evening half
	addPeriod("goldene-stunde", goldenHourStart, sunset)
	addPeriod("buergerliche-daemmerung", sunset, dusk)
	addPeriod("nautische-daemmerung", dusk, nauticalDusk)
	addPeriod("astronomische-daemmerung", nauticalDusk, night)
	addPeriod("nacht", night, late)

	// Intervals are half-open. An instantaneous activity belongs to the
	// period beginning at that timestamp, never the one ending there.
	seen := make(map[string]bool)
	var result []string
	for _, p := range periods {
		overlaps := start.Before(p.end) && end.After(p.start)
		if start.Equal(end) {
			overlaps = !start.Before(p.start) && start.Before(p.end)
		}
		if overlaps && !seen[p.name] {
			seen[p.name] = true
			result = append(result, p.name)
		}
	}

	return result
}

// Intensity returns intensity category based on heart rate zones.
// Returns: locker (< 60% max), moderat (60-80% max), intensiv (> 80% max)
func Intensity(avgHR, maxHR float64) string {
	if maxHR <= 0 || avgHR <= 0 {
		return ""
	}
	ratio := avgHR / maxHR
	switch {
	case ratio < 0.6:
		return "locker"
	case ratio < 0.8:
		return "moderat"
	default:
		return "" // needs better criteria: power zones, TSS, training type — see roadmap
	}
}

// SunResult holds the calculated sunrise and sunset times for an activity.
type SunResult struct {
	SunriseAt *time.Time
	SunsetAt  *time.Time
}

// CalculateSunTimes computes sunrise/sunset times for an activity, using
// the GPS coordinates at the time of each event for accuracy on long tracks.
//
// Algorithm:
//  1. Compute preliminary times at the start point
//  2. If sunrise falls WITHIN [startedAt, endedAt]: find the stream point
//     closest to that time and recompute with its coordinates
//  3. If sunset falls WITHIN [startedAt, endedAt]: same refinement
//  4. If sunrise is BEFORE the activity: use start point coordinates
//  5. If sunset is AFTER the activity: use end point coordinates
//  6. If an event is completely irrelevant (e.g. next day): return nil
func CalculateSunTimes(
	startLat, startLng, endLat, endLng float64,
	startedAt, endedAt time.Time,
	streams []model.StreamPoint,
) SunResult {
	var result SunResult

	// Preliminary calculation at start point
	times := suncalc.GetTimes(startedAt, startLat, startLng)
	prelimSunrise := times[suncalc.Sunrise].Value
	prelimSunset := times[suncalc.Sunset].Value

	// Handle sunrise
	if !prelimSunrise.IsZero() {
		if prelimSunrise.After(startedAt) && prelimSunrise.Before(endedAt) {
			// Sunrise during activity — refine with track coordinates
			lat, lng := findCoordsAtTime(prelimSunrise, startLat, startLng, streams)
			refined := suncalc.GetTimes(startedAt, lat, lng)
			t := refined[suncalc.Sunrise].Value
			if !t.IsZero() {
				result.SunriseAt = &t
			}
		} else if !prelimSunrise.After(startedAt) {
			// Sunrise before activity — use start point value
			result.SunriseAt = &prelimSunrise
		}
		// else: sunrise after activity end → irrelevant (nil)
	}

	// Handle sunset
	if !prelimSunset.IsZero() {
		if prelimSunset.After(startedAt) && prelimSunset.Before(endedAt) {
			// Sunset during activity — refine with track coordinates
			lat, lng := findCoordsAtTime(prelimSunset, startLat, startLng, streams)
			refined := suncalc.GetTimes(startedAt, lat, lng)
			t := refined[suncalc.Sunset].Value
			if !t.IsZero() {
				result.SunsetAt = &t
			}
		} else if !prelimSunset.Before(endedAt) {
			// Sunset after activity — use end point (or start if no end GPS)
			if endLat != 0 || endLng != 0 {
				t := suncalc.GetTimes(startedAt, endLat, endLng)[suncalc.Sunset].Value
				if !t.IsZero() {
					result.SunsetAt = &t
				}
			} else {
				result.SunsetAt = &prelimSunset
			}
		}
		// else: sunset before activity start → irrelevant (nil)
	}

	return result
}

// findCoordsAtTime returns the GPS coordinates of the stream point closest to
// the given time. Uses binary search since streams are chronologically sorted.
// Falls back to the provided default coordinates if no streams have GPS data.
func findCoordsAtTime(t time.Time, defaultLat, defaultLng float64, streams []model.StreamPoint) (float64, float64) {
	if len(streams) == 0 {
		return defaultLat, defaultLng
	}

	target := t.UnixMilli()

	// Binary search for the closest timestamp
	lo, hi := 0, len(streams)-1
	for lo < hi {
		mid := (lo + hi) / 2
		if streams[mid].Time.UnixMilli() < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}

	// Check lo and lo-1 to find the closest
	bestIdx := lo
	if lo > 0 {
		diffLo := abs64(streams[lo].Time.UnixMilli() - target)
		diffPrev := abs64(streams[lo-1].Time.UnixMilli() - target)
		if diffPrev < diffLo {
			bestIdx = lo - 1
		}
	}

	// Walk outward from bestIdx to find a point with GPS data
	for d := range streams {
		for _, idx := range []int{bestIdx + d, bestIdx - d} {
			if idx < 0 || idx >= len(streams) {
				continue
			}
			if streams[idx].Lat != nil && streams[idx].Lng != nil {
				return *streams[idx].Lat, *streams[idx].Lng
			}
		}
	}

	return defaultLat, defaultLng
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// RefreshImportWeather uses the committed stream and replaces weather and tags
// exactly once, including successful empty and non-applicable results.
func RefreshImportWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return refreshWeather(parent, db, userID, activityID, data, deps, false)
}

// RefreshBackfillWeather also accepts a non-GPS activity with a verified
// location tag. Such activities get one reading at the start time.
func RefreshBackfillWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return refreshWeather(parent, db, userID, activityID, data, deps, true)
}

func refreshWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps, allowLocationTag bool) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if (!data.HasGPS && !allowLocationTag) || !usableLocation(data) {
		return db.ReplaceActivityWeather(ctx, userID, activityID, nil, false)
	}
	settings, err := db.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return err
	}
	if !settings.EnableWeatherEnrichment {
		return errors.New("weather enrichment disabled")
	}
	prefs, err := db.GetWeatherPrefs(ctx, userID)
	if err != nil {
		return err
	}
	var reqs []WeatherRequest
	if data.HasGPS {
		reqs, err = trackWeatherRequests(ctx, db, activityID, data, prefs)
		if err != nil {
			return err
		}
	} else {
		reqs = []WeatherRequest{{ReadingType: "single", Lat: data.StartLat, Lng: data.StartLng, At: data.StartedAt}}
	}
	weather, _ := resolveStage1Deps(deps)
	readings, err := weather.FetchReadings(ctx, reqs)
	if err != nil {
		return err
	}
	return db.ReplaceActivityWeather(ctx, userID, activityID, readings, prefs.AutoTags)
}

func trackWeatherRequests(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData, prefs model.WeatherPrefs) ([]WeatherRequest, error) {
	var minPtr, maxPtr *float64
	if data.MinElevationM != 0 {
		v := data.MinElevationM
		minPtr = &v
	}
	if data.MaxElevationM != 0 {
		v := data.MaxElevationM
		maxPtr = &v
	}

	var summitLat, summitLng *float64
	var summitAlt float64
	var summitAt *time.Time
	var midLat, midLng, midMeanAlt float64
	var midAt *time.Time

	c := DetermineWeatherCase(data.ElapsedTimeS, data.MinElevationM, data.MaxElevationM, prefs)
	if c == CaseMountain {
		if slat, slng, salt, sat, ok, err := summitPointForWeather(ctx, db.Pool, activityID); err != nil {
			return nil, err
		} else if ok {
			summitLat, summitLng, summitAlt = &slat, &slng, salt
			summitAt = &sat
		}
	}
	if c == CaseMountain || c == CaseLong {
		if mlat, mlng, malt, mat, ok, err := midpointGPSForWeather(ctx, db.Pool, activityID); err != nil {
			return nil, err
		} else if ok {
			midLat, midLng, midMeanAlt = mlat, mlng, malt
			midAt = &mat
		}
	}

	return BuildWeatherRequests(
		data.StartLat, data.StartLng, data.StartedAt,
		data.ElapsedTimeS, minPtr, maxPtr,
		summitLat, summitLng, summitAlt,
		midLat, midLng, midMeanAlt,
		summitAt, midAt,
		prefs,
	), nil
}

// PowerRatioFields returns the activity fields derived from the power totals:
// the variability index and the efficiency factor. A ratio without its inputs is
// left out.
func PowerRatioFields(avgPowerW, normalizedPowerW, avgHeartRate float64) map[string]any {
	fields := map[string]any{}
	if normalizedPowerW > 0 && avgPowerW > 0 {
		fields["variability_index"] = normalizedPowerW / avgPowerW
	}
	if avgPowerW > 0 && avgHeartRate > 0 {
		fields["efficiency_factor"] = avgPowerW / avgHeartRate
	}
	return fields
}
