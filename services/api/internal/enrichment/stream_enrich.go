package enrichment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// EnrichmentStreamPoint is a single row from activity_streams loaded once and
// shared across all stream-enrichment modules to avoid repeated decompression
// of the TimescaleDB hypertable.
type EnrichmentStreamPoint struct {
	Time      time.Time
	Lat       *float64
	Lng       *float64
	AltitudeM *float64
	SpeedMs   *float64
	DistanceM *float64
	HeartRate *int
	PowerW    *float64
	Cadence   *float64
	// DeveloperPowerW is the developer field model.DeveloperPowerField.
	DeveloperPowerW *float64
}

// getEnrichmentStream loads the stored rows of the part of the recording the
// activity shows after its trims and splits, all fields in a single query with
// no NULL filter — each module filters the in-memory slice itself.
func getEnrichmentStream(ctx context.Context, db *database.DB, userID, activityID string) ([]EnrichmentStreamPoint, error) {
	window, _, err := database.ActivityEditWindow(ctx, db.Pool, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("getEnrichmentStream: %w", err)
	}
	bounds, args := database.EditWindowSQL(window, []any{activityID})
	rows, err := db.Pool.Query(ctx, `
		SELECT time, lat, lng, altitude_m, speed_ms, distance_m,
		       heart_rate, power_w, cadence, `+database.DeveloperPowerSQL+`
		FROM activity_streams
		WHERE activity_id = $1`+bounds+`
		ORDER BY time ASC
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("getEnrichmentStream: query: %w", err)
	}
	defer rows.Close()

	var pts []EnrichmentStreamPoint
	for rows.Next() {
		var p EnrichmentStreamPoint
		if err := rows.Scan(
			&p.Time, &p.Lat, &p.Lng, &p.AltitudeM, &p.SpeedMs, &p.DistanceM,
			&p.HeartRate, &p.PowerW, &p.Cadence, &p.DeveloperPowerW,
		); err != nil {
			return nil, fmt.Errorf("getEnrichmentStream: scan: %w", err)
		}
		pts = append(pts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("getEnrichmentStream: rows: %w", err)
	}
	return pts, nil
}

// GetEnrichmentStream loads the shown stored rows for callers outside this
// package (surfaces / track analysis read only the geometry).
func GetEnrichmentStream(ctx context.Context, db *database.DB, userID, activityID string) ([]EnrichmentStreamPoint, error) {
	return getEnrichmentStream(ctx, db, userID, activityID)
}

// effectiveEnrichmentStream returns the stream the stops, ascents and
// intervals modules read: the rows of raw (the stored rows, ordered by time)
// inside the activity window when the activity's effective per-point values
// are the stored ones (windowEnrichmentStream); otherwise the effective
// stream (database.GetEffectiveStreamPointsFor: windowed rows with the
// effective distance and speed). Its power is filled (activityutil.FillPower).
func effectiveEnrichmentStream(ctx context.Context, db *database.DB, activityID string, raw []EnrichmentStreamPoint) ([]EnrichmentStreamPoint, error) {
	srcs, err := database.LoadEffectiveStreamSources(ctx, db.Pool, []string{activityID})
	if err != nil {
		return nil, fmt.Errorf("effective enrichment stream: %w", err)
	}
	src, ok := srcs[activityID]
	if !ok {
		return raw, nil
	}
	if !src.Derives() {
		// raw also serves modules that read the stored values.
		pts := slices.Clone(windowEnrichmentStream(raw, src))
		activityutil.FillPower(pts, src.RecordingKind,
			func(p *EnrichmentStreamPoint) (time.Time, **float64) { return p.Time, &p.PowerW },
			func(p *EnrichmentStreamPoint) *float64 { return p.DeveloperPowerW })
		return pts, nil
	}
	pts, meta, err := db.GetEffectiveStreamPointsFor(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("effective enrichment stream: %w", err)
	}
	if meta.Stale {
		slog.Debug("stream enrichment: effective stream is stale", "activity_id", activityID)
	}
	return enrichmentPointsFromStream(pts), nil
}

// windowEnrichmentStream returns the rows of raw (ordered by time) inside
// the window [StartedAt, EndedAt] of src (open end when EndedAt is nil), a
// subslice of raw, like the effective stream loads. A window that ends at or
// before its start, or holds none of the rows, returns raw unchanged.
func windowEnrichmentStream(raw []EnrichmentStreamPoint, src model.EffectiveStreamSources) []EnrichmentStreamPoint {
	if src.WindowDegenerate() {
		slog.Debug("stream enrichment: degenerate activity window, stored rows used", "activity_id", src.ActivityID)
		return raw
	}
	lo := sort.Search(len(raw), func(i int) bool { return !raw[i].Time.Before(src.StartedAt) })
	hi := len(raw)
	if src.EndedAt != nil {
		hi = sort.Search(len(raw), func(i int) bool { return raw[i].Time.After(*src.EndedAt) })
	}
	if lo >= hi {
		if len(raw) > 0 {
			slog.Debug("stream enrichment: no stream row inside the activity window, stored rows used", "activity_id", src.ActivityID)
		}
		return raw
	}
	return raw[lo:hi]
}

// enrichmentPointsFromStream converts stream points to enrichment points
// with the conversions getEnrichmentStream's scan applies.
func enrichmentPointsFromStream(pts []model.StreamPoint) []EnrichmentStreamPoint {
	out := make([]EnrichmentStreamPoint, len(pts))
	for i := range pts {
		p := &pts[i]
		out[i] = EnrichmentStreamPoint{
			Time:      p.Time,
			Lat:       p.Lat,
			Lng:       p.Lng,
			AltitudeM: p.AltitudeM,
			SpeedMs:   p.SpeedMS,
			DistanceM: p.DistanceM,
			HeartRate: int16PtrToInt(p.HeartRate),
			PowerW:    int16PtrToFloat(p.PowerW),
			Cadence:   int16PtrToFloat(p.Cadence),
		}
	}
	return out
}

func int16PtrToInt(v *int16) *int {
	if v == nil {
		return nil
	}
	x := int(*v)
	return &x
}

func int16PtrToFloat(v *int16) *float64 {
	if v == nil {
		return nil
	}
	x := float64(*v)
	return &x
}

// reevaluateTotalsAfterLifts re-evaluates the activity's governed totals
// after lift detection: lift segments are a check input, and
// the stops, ascents and intervals modules read the effective stream that
// follows the decisions. Activities without decision rows are left alone
// (ExistingOnly). derivedFollows is TotalsOptions.DerivedFollows: the
// caller recomputes the derived results itself afterwards.
func reevaluateTotalsAfterLifts(ctx context.Context, db *database.DB, activityID string, bulk, derivedFollows bool) (bool, error) {
	change, err := db.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{
		ExistingOnly: true, Bulk: bulk, DerivedFollows: derivedFollows,
	})
	if err != nil {
		slog.Warn("stream enrichment: apply totals after lift detection failed",
			"activity_id", activityID, "error", err)
		return false, err
	}
	return change.EffectiveChanged, nil
}

// recheckTotalsAfterLifts re-evaluates the totals after a change of the lifts.
func recheckTotalsAfterLifts(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings) error {
	changed, err := reevaluateTotalsAfterLifts(ctx, db, activityID, settings.Bulk, settings.DerivedFollows)
	if err != nil || !changed || !settings.PublishRuleSources {
		return err
	}
	// The queued refresh cannot run until the activity lock is released.
	// Suppress stale load in the meantime.
	return db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "load")
}

// StreamEnrichmentSettings contains the per-user flags that gate individual
// stream-enrichment modules. Pass allStreamEnabled() to run every module
// regardless of user preferences.
type StreamEnrichmentSettings struct {
	EnableLiftDetection     bool
	EnableStopDetection     bool
	EnableAscentDetection   bool
	EnableIntervalDetection bool

	// SkipGearRefresh suppresses the per-activity gear-stats refresh inside
	// enrichStreamLifts / RecomputeLiftStats. Set this in bulk-recompute
	// paths (e.g. the backfill CLI) where a single UpdateGearStats call per
	// affected gear replaces N redundant per-activity refreshes.
	SkipGearRefresh bool

	// ReplaceLifts says that the stored lifts can belong to an earlier
	// recording. They are removed also if the detection is switched off or the
	// sport has no lifts, and the run waits for another detection of the
	// activity instead of leaving the result to it.
	ReplaceLifts bool

	// Segments gathers the lifts from map data whose efforts were replaced. Set
	// it in runs over many activities and refresh it at their end. Without it
	// the detection refreshes the segments itself.
	Segments *database.SegmentCollector

	// ForceDisableOSMSnap preserves heuristic lift detection while disabling
	// OSM-backed snap stages for deployment profiles without local OSM data.
	ForceDisableOSMSnap bool

	// FailOnModuleError returns enabled module failures to the caller.
	FailOnModuleError bool

	// PublishRuleSources is used under the post-process lock after the
	// selected sources have been marked unavailable. Skipped modules stay blocked.
	PublishRuleSources bool

	// DerivedFollows: the caller recomputes every result derived from the
	// effective stream right after the enrichment (the importer's
	// post-processing), so the totals re-evaluation after lift detection
	// does not enqueue the stream-only recompute
	// (database.TotalsOptions.DerivedFollows).
	DerivedFollows bool

	// Bulk marks a run over many activities (a batch job or CLI): the
	// totals re-evaluation after lift detection is a batch call
	// (database.TotalsOptions.Bulk), whose follow-up steps send no push or
	// e-mail notifications.
	Bulk bool
}

func (s StreamEnrichmentSettings) liftRun() liftRun {
	return liftRun{
		skipGearRefresh:     s.SkipGearRefresh,
		forceDisableOSMSnap: s.ForceDisableOSMSnap,
		replace:             s.ReplaceLifts,
		segments:            s.Segments,
	}
}

// StreamSettingsFromModel converts a model.EnrichmentSettings into the smaller
// StreamEnrichmentSettings struct used by RunStreamEnrichment.
func StreamSettingsFromModel(s *model.EnrichmentSettings) StreamEnrichmentSettings {
	return StreamEnrichmentSettings{
		EnableLiftDetection:     s.EnableLiftDetection,
		EnableStopDetection:     s.EnableStopDetection,
		EnableAscentDetection:   s.EnableAscentDetection,
		EnableIntervalDetection: s.EnableIntervalDetection,
	}
}

// streamSettingsFromModel is the package-internal alias kept for stage1.go.
func streamSettingsFromModel(s *model.EnrichmentSettings) StreamEnrichmentSettings {
	return StreamSettingsFromModel(s)
}

// AllStreamEnabled returns a StreamEnrichmentSettings with every flag set to
// true, used as a fallback when no user settings are available.
func AllStreamEnabled() StreamEnrichmentSettings {
	return StreamEnrichmentSettings{
		EnableLiftDetection:     true,
		EnableStopDetection:     true,
		EnableAscentDetection:   true,
		EnableIntervalDetection: true,
	}
}

// allStreamEnabled is the package-internal alias kept for stage1.go.
func allStreamEnabled() StreamEnrichmentSettings {
	return AllStreamEnabled()
}

// RunStreamEnrichment executes stream-based enrichment modules for an activity.
// Analog to RunGeoEnrichment: modules are run in sequence; failures are logged
// per module and returned together when FailOnModuleError is set. Interval
// failures always propagate because the stored evidence feeds automation rules.
//
// The activity stream (a compressed TimescaleDB hypertable) is loaded ONCE and
// shared across all modules to avoid repeated decompression overhead.
//
// Modules:
//   - lifts     → enrichStreamLifts     (Method-A OSM-snap + Method-B heuristic)
//   - stops     → enrichStreamStops     (stop detection + POI matching)
//   - ascents   → enrichStreamAscents   (climb detection)
//   - intervals → enrichStreamIntervals (interval detection)
//
// Lifts read the stored stream. When the lifts module ran, the governed
// totals are re-evaluated (database.TotalsOptions.ExistingOnly); stops,
// ascents and intervals then read the effective stream
// (effectiveEnrichmentStream).
//
// Lift detection runs first because its output (lift time-windows) can serve
// as hint context for downstream stop/ascent modules — a cable-car ride is
// neither a "stop" nor an "ascent" even though it superficially resembles
// both. Cross-module suppression is out of scope for Phase 4 (the slot is
// reserved here so module ordering becomes a deliberate choice rather than
// list-append happenstance).
func RunStreamEnrichment(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings) error {
	slog.Info("running stream enrichment (Go SQL)", "activity_id", activityID)

	// Load activity_streams ONCE — decompression happens here, not per module.
	stream, err := getEnrichmentStream(ctx, db, userID, activityID)
	if err != nil {
		slog.Warn("stream enrichment: failed to load stream, skipping all modules",
			"activity_id", activityID,
			"error", err,
		)
		return err
	}
	if len(stream) == 0 {
		slog.Debug("stream enrichment: empty stream, nothing to do", "activity_id", activityID)
		return nil
	}

	// Skip stream enrichment for water-category sports (diving, swimming, etc.).
	// Ascent detection, stop detection, and interval detection all rely on
	// altitude/speed data that is meaningless or zero underwater.
	//
	// Note: db.GetActivity returns (nil, nil) when the row is not found
	// (cf. pgx.ErrNoRows branch). Guard against nil here — the post-commit
	// fusion-cleanup goroutine outlives the request and can race with test
	// teardown or source-activity deletion.
	act, err := db.GetActivity(ctx, activityID)
	if err != nil {
		return err
	}
	if act == nil {
		return nil
	}
	if def, ok := sport.GetSportDef(act.SportType); ok && def.CategoryKey == "water" {
		slog.Debug("stream enrichment: skipping for water sport",
			"activity_id", activityID,
			"sport_type", act.SportType,
		)
		if settings.ReplaceLifts {
			return ClearLifts(ctx, db, userID, activityID, settings)
		}
		return nil
	}
	var moduleErr error
	var completed []string
	publish := func() error {
		if settings.PublishRuleSources {
			return db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, completed...)
		}
		return nil
	}

	// Lift detection reads the stored (raw) stream: it must not depend on
	// value decisions. Its result is a check input, so the
	// totals are re-evaluated before the other modules read the effective
	// stream.
	if settings.EnableLiftDetection {
		if settings.PublishRuleSources {
			if err := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "totals"); err != nil {
				return err
			}
		}
		lifts, liftErr := enrichStreamLiftsOpts(ctx, db, userID, activityID, stream, settings.liftRun())
		if liftErr != nil {
			slog.Warn("stream enrichment module failed", "module", "lifts", "activity_id", activityID, "error", liftErr)
			if settings.FailOnModuleError {
				moduleErr = fmt.Errorf("stream enrichment module lifts: %w", liftErr)
			}
		}
		if err := recheckTotalsAfterLifts(ctx, db, userID, activityID, settings); err != nil {
			return errors.Join(moduleErr, err)
		}
		completed = append(completed, "totals")
		if lifts.detected && liftErr == nil {
			completed = append(completed, "lift")
		}
	} else if settings.ReplaceLifts {
		if err := ClearLifts(ctx, db, userID, activityID, settings); err != nil {
			slog.Warn("stream enrichment module failed", "module", "lifts", "activity_id", activityID, "error", err)
			if settings.FailOnModuleError {
				moduleErr = fmt.Errorf("stream enrichment module lifts: %w", err)
			}
		}
	} else {
		slog.Debug("stream enrichment module disabled, skipping",
			"module", "lifts",
			"activity_id", activityID,
		)
	}

	type module struct {
		name                 string
		enabled              bool
		alwaysPropagateError bool
		fn                   func(context.Context, *database.DB, string, string, []EnrichmentStreamPoint) error
	}
	modules := []module{
		{name: "stops", enabled: settings.EnableStopDetection, fn: enrichStreamStops},
		{name: "ascents", enabled: settings.EnableAscentDetection, fn: enrichStreamAscents},
		{name: "intervals", enabled: settings.EnableIntervalDetection, alwaysPropagateError: true, fn: enrichStreamIntervals},
	}

	var effective []EnrichmentStreamPoint
	if settings.EnableStopDetection || settings.EnableAscentDetection || settings.EnableIntervalDetection {
		effective, err = effectiveEnrichmentStream(ctx, db, activityID, stream)
		if err != nil {
			slog.Warn("stream enrichment: failed to load effective stream, skipping stops, ascents and intervals",
				"activity_id", activityID,
				"error", err,
			)
			return errors.Join(moduleErr, err, publish())
		}
	}

	for _, m := range modules {
		if !m.enabled {
			slog.Debug("stream enrichment module disabled, skipping",
				"module", m.name,
				"activity_id", activityID,
			)
			continue
		}
		if err := m.fn(ctx, db, userID, activityID, effective); err != nil {
			slog.Warn("stream enrichment module failed",
				"module", m.name,
				"activity_id", activityID,
				"error", err,
			)
			if settings.FailOnModuleError || m.alwaysPropagateError {
				moduleErr = errors.Join(moduleErr, fmt.Errorf("stream enrichment module %s: %w", m.name, err))
			}
			continue
		}
		completed = append(completed, m.name)
	}

	return errors.Join(moduleErr, publish())
}
