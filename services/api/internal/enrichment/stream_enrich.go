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

	// RequireLifts says that the user asked for a new detection of the lifts. It
	// waits for another detection of the activity, too. If it cannot run, the
	// stored lifts stay and the result is ErrNoLiftDetection.
	RequireLifts bool

	// OnlyLift limits the detection to the ride of this stored lift from map data
	// (its id) and leaves all other lifts as they are. It goes with RequireLifts.
	OnlyLift string

	// DiscardLiftDecisions forgets the confirmed and rejected lifts as soon as
	// the new ones are stored.
	DiscardLiftDecisions bool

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

	// TotalsStayReady leaves the rule source of the totals alone while the lifts
	// are detected. The background job refuses an activity without totals, so an
	// attempt that ends in between would block every later one.
	TotalsStayReady bool

	// DerivedFollows: the caller recomputes every result derived from the
	// effective stream right after the enrichment (the importer's
	// post-processing), so neither the lift detection nor the totals
	// re-evaluation after it enqueues the stream-only recompute
	// (database.WithDerivedFollows, database.TotalsOptions.DerivedFollows).
	DerivedFollows bool

	// Bulk marks a run over many activities (a batch job or CLI): the
	// totals re-evaluation after lift detection is a batch call
	// (database.TotalsOptions.Bulk), whose follow-up steps send no push or
	// e-mail notifications.
	Bulk bool
}

func (s StreamEnrichmentSettings) publishTotals() bool {
	return s.PublishRuleSources && !s.TotalsStayReady
}

func (s StreamEnrichmentSettings) liftRun() liftRun {
	return liftRun{
		skipGearRefresh:     s.SkipGearRefresh,
		forceDisableOSMSnap: s.ForceDisableOSMSnap,
		replace:             s.ReplaceLifts,
		require:             s.RequireLifts,
		onlyLift:            s.OnlyLift,
		discardDecisions:    s.DiscardLiftDecisions,
		segments:            s.Segments,
		derivedFollows:      s.DerivedFollows,
		bulk:                s.Bulk,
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
// Lifts and stops need positions. For an activity without GPS every result that
// needs them is removed instead, also those of other detections
// (settleWithoutPositions); ascents and intervals are detected all the same. A
// multisport parent has no recording of its own and is left alone.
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

	// The activity is gone if it was deleted meanwhile: the post-commit
	// fusion-cleanup goroutine outlives its request.
	act, parent, err := detectionTarget(ctx, db, userID, activityID)
	if err != nil {
		return err
	}
	if act == nil {
		return nil
	}
	if parent {
		if settings.RequireLifts {
			return ErrNoLiftDetection
		}
		return nil
	}
	var moduleErr error
	if settings.RequireLifts && (!act.HasGPS || isWaterSport(act.SportType)) {
		return ErrNoLiftDetection
	}
	if !act.HasGPS {
		if err := settleWithoutPositions(ctx, db, userID, activityID, settings, positionSources); err != nil {
			slog.Warn("stream enrichment: results that need positions were not all removed", "activity_id", activityID, "error", err)
			if settings.FailOnModuleError {
				moduleErr = err
			}
		}
	}

	// Load activity_streams ONCE — decompression happens here, not per module.
	stream, err := getEnrichmentStream(ctx, db, userID, activityID)
	if err != nil {
		slog.Warn("stream enrichment: failed to load stream, skipping all modules",
			"activity_id", activityID,
			"error", err,
		)
		return errors.Join(moduleErr, err)
	}
	if len(stream) == 0 {
		slog.Debug("stream enrichment: empty stream, nothing to do", "activity_id", activityID)
		if settings.RequireLifts {
			return ErrNoLiftDetection
		}
		if act.HasGPS {
			return nil
		}
		return errors.Join(moduleErr, settleWithoutPoints(ctx, db, userID, activityID, settings))
	}

	if isWaterSport(act.SportType) {
		slog.Debug("stream enrichment: skipping for water sport",
			"activity_id", activityID,
			"sport_type", act.SportType,
		)
		if settings.ReplaceLifts && act.HasGPS {
			return ClearLifts(ctx, db, userID, activityID, settings)
		}
		return moduleErr
	}
	var completed []string
	if act.HasGPS {
		lifts, liftErr, err := runLiftModule(ctx, db, userID, activityID, stream, settings)
		moduleErr = errors.Join(moduleErr, liftErr)
		if err != nil {
			return errors.Join(moduleErr, err)
		}
		completed = lifts
	}
	detected, detectErr := runEffectiveModules(ctx, db, userID, act, stream, settings)
	completed = append(completed, detected...)
	return errors.Join(moduleErr, detectErr, publishDetections(ctx, db, userID, activityID, settings, completed...))
}

// runLiftModule detects the lifts, or removes them if the detection is switched
// off and settings.ReplaceLifts asks for it. It returns the rule sources that
// are complete. A failed module is in moduleErr; err ends the enrichment.
//
// Lift detection reads the stored (raw) stream: it must not depend on value
// decisions. Its result is a check input, so the totals are re-evaluated before
// the other modules read the effective stream.
func runLiftModule(ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint, settings StreamEnrichmentSettings) (completed []string, moduleErr, err error) {
	failed := func(err error) error {
		slog.Warn("stream enrichment module failed", "module", "lifts", "activity_id", activityID, "error", err)
		if !settings.FailOnModuleError {
			return nil
		}
		return fmt.Errorf("stream enrichment module lifts: %w", err)
	}
	if !settings.EnableLiftDetection {
		if settings.RequireLifts {
			return nil, failed(ErrNoLiftDetection), nil
		}
		if !settings.ReplaceLifts {
			slog.Debug("stream enrichment module disabled, skipping", "module", "lifts", "activity_id", activityID)
			return nil, nil, nil
		}
		if err := ClearLifts(ctx, db, userID, activityID, settings); err != nil {
			moduleErr = failed(err)
		}
		return nil, moduleErr, nil
	}
	if settings.publishTotals() {
		if err := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "totals"); err != nil {
			return nil, nil, err
		}
	}
	lifts, liftErr := enrichStreamLiftsOpts(ctx, db, userID, activityID, stream, settings.liftRun())
	if liftErr != nil {
		moduleErr = failed(liftErr)
	}
	if err := recheckTotalsAfterLifts(ctx, db, userID, activityID, settings); err != nil {
		return nil, moduleErr, err
	}
	if !settings.TotalsStayReady {
		completed = append(completed, "totals")
	}
	if lifts.detected && liftErr == nil {
		completed = append(completed, "lift")
	}
	return completed, moduleErr, nil
}

// runEffectiveModules runs the modules that read the effective stream and
// returns the rule sources that are complete.
func runEffectiveModules(ctx context.Context, db *database.DB, userID string, act *model.Activity, stream []EnrichmentStreamPoint, settings StreamEnrichmentSettings) (completed []string, err error) {
	modules := []struct {
		name                 string
		enabled              bool
		needsPositions       bool // settleWithoutPositions stands in for it without GPS
		alwaysPropagateError bool
		fn                   func(context.Context, *database.DB, string, string, []EnrichmentStreamPoint) error
	}{
		{name: "stops", enabled: settings.EnableStopDetection, needsPositions: true, fn: enrichStreamStops},
		{name: "ascents", enabled: settings.EnableAscentDetection, fn: enrichStreamAscents},
		{name: "intervals", enabled: settings.EnableIntervalDetection, alwaysPropagateError: true, fn: enrichStreamIntervals},
	}
	if !settings.EnableStopDetection && !settings.EnableAscentDetection && !settings.EnableIntervalDetection {
		slog.Debug("stream enrichment: stops, ascents and intervals disabled, skipping", "activity_id", act.ID)
		return nil, nil
	}
	effective, err := effectiveEnrichmentStream(ctx, db, act.ID, stream)
	if err != nil {
		slog.Warn("stream enrichment: failed to load effective stream, skipping stops, ascents and intervals",
			"activity_id", act.ID, "error", err)
		return nil, err
	}

	var errs []error
	for _, m := range modules {
		if !m.enabled || m.needsPositions && !act.HasGPS {
			slog.Debug("stream enrichment module skipped", "module", m.name, "activity_id", act.ID)
			continue
		}
		if err := m.fn(ctx, db, userID, act.ID, effective); err != nil {
			slog.Warn("stream enrichment module failed", "module", m.name, "activity_id", act.ID, "error", err)
			if settings.FailOnModuleError || m.alwaysPropagateError {
				errs = append(errs, fmt.Errorf("stream enrichment module %s: %w", m.name, err))
			}
			continue
		}
		completed = append(completed, m.name)
	}
	return completed, errors.Join(errs...)
}
