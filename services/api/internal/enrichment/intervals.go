package enrichment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const (
	intervalMinActivityS    = 600  // minimum activity duration in seconds (10 min)
	intervalMinSegmentS     = 30   // minimum segment duration in seconds
	intervalMaxDepth        = 10   // maximum recursion depth for binary split
	intervalHardRatio       = 1.20 // was 1.10 — raised to reduce false positives
	intervalModerateRatio   = 0.90
	intervalEasyRatio       = 0.70
	intervalSmoothWindow    = 30 // was 10 — HR needs 30s smoothing (HR-lag)
	intervalMinHardSegments = 3  // was 2 (implicit) — 2 hills != interval training
)

// workoutSplitTypes are FIT split types that indicate structured interval training.
// See: github.com/muktihari/fit/profile/typedef (SplitType)
var workoutSplitTypes = map[string]bool{
	"interval_active":   true,
	"interval_rest":     true,
	"interval_warmup":   true,
	"interval_cooldown": true,
	"interval_recovery": true,
	"interval_other":    true,
	"workout_round":     true,
}

// intervalEligibleGroups are segment groups where interval detection is allowed
// by default (whitelist, not blacklist).
var intervalEligibleGroups = map[string]bool{
	"bike": true,
	"swim": true,
}

// intervalEligibleFoot lists the specific foot-group sports that are eligible.
// Running yes, hiking no.
var intervalEligibleFoot = map[string]bool{
	"running": true,
}

// intervalEligibleExtra lists sports eligible regardless of their segment group.
var intervalEligibleExtra = map[string]bool{
	"cross_country_skiing": true,
	"inline_skating":       true,
	"rowing":               true,
	"fitness_equipment":    true,
	"hiit":                 true,
	"training":             true,
}

// splitTypeToIntensity maps a FIT split_type to an intensity classification.
// Returns "" for non-workout split types.
func splitTypeToIntensity(splitType string) string {
	switch splitType {
	case "interval_active":
		return "hard"
	case "interval_rest", "interval_recovery":
		return "recovery"
	case "interval_warmup", "interval_cooldown":
		return "easy"
	case "interval_other", "workout_round":
		return "moderate"
	default:
		return ""
	}
}

// extractIntervalsFromSplits reads activity_splits for structured workout data.
// Returns the number of intervals inserted, or 0 if no workout splits found.
// This is Tier-1 detection: zero false positives, only works for FIT files
// with explicit structured workout data from the device.
func extractIntervalsFromSplits(ctx context.Context, db *database.DB, activityID, userID string) (int, error) {
	effective, _, _, err := db.GetEffectiveSplits(ctx, activityID)
	if err != nil {
		return 0, fmt.Errorf("intervals: load effective splits: %w", err)
	}

	type splitRow struct {
		SplitType    string
		StartTime    time.Time
		EndTime      time.Time
		ElapsedTimeS *float64
		AvgSpeedMS   *float64
	}

	var splits []splitRow
	for i := range effective {
		e := &effective[i]
		if !workoutSplitTypes[e.SplitType] {
			continue
		}
		if e.StartTime == nil || e.EndTime == nil {
			continue
		}
		splits = append(splits, splitRow{
			SplitType:    e.SplitType,
			StartTime:    *e.StartTime,
			EndTime:      *e.EndTime,
			ElapsedTimeS: e.TotalElapsedTimeS,
			AvgSpeedMS:   e.AvgSpeedMS,
		})
	}

	// Need at least 2 splits with at least 1 interval_active
	if len(splits) < 2 {
		return 0, nil
	}
	hasActive := false
	for _, s := range splits {
		if s.SplitType == "interval_active" {
			hasActive = true
			break
		}
	}
	if !hasActive {
		return 0, nil
	}

	// Delete existing intervals + insert from splits — wrapped in a transaction
	// so a partial failure cannot leave the table in an inconsistent state.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("intervals: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		"DELETE FROM activity_intervals WHERE activity_id = $1",
		activityID); err != nil {
		return 0, fmt.Errorf("intervals: delete existing: %w", err)
	}

	count := 0
	for i, s := range splits {
		intensity := splitTypeToIntensity(s.SplitType)
		if intensity == "" {
			continue
		}

		durationS := int(s.EndTime.Sub(s.StartTime).Seconds())
		if s.ElapsedTimeS != nil && *s.ElapsedTimeS > 0 {
			durationS = int(*s.ElapsedTimeS)
		}
		if durationS < 1 {
			durationS = 1
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_intervals
			    (activity_id, segment_num, start_time, end_time,
			     duration_s, avg_speed_ms, intensity)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
		`, activityID, i+1, s.StartTime, s.EndTime,
			durationS, s.AvgSpeedMS, intensity); err != nil {
			slog.Warn("intervals: insert split-interval failed",
				"activity_id", activityID, "segment", i+1, "error", err)
			continue
		}
		count++
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("intervals: commit tx: %w", err)
	}

	slog.Info("intervals: extracted from FIT splits",
		"activity_id", activityID, "intervals", count)
	return count, nil
}

// intervalStream holds a single row from activity_streams.
type intervalStream struct {
	T         time.Time
	PowerW    *float64
	HeartRate *int
	SpeedMS   *float64
	Cadence   *float64
}

func intervalPower(p *intervalStream) (time.Time, *float64) { return p.T, p.PowerW }

// intervalSegment is a contiguous slice of the stream.
type intervalSegment struct {
	startIdx int
	endIdx   int
	startT   time.Time
	endT     time.Time
}

// classifiedSegment is an intervalSegment with aggregated stats.
type classifiedSegment struct {
	startT    time.Time
	endT      time.Time
	durationS int
	avgPower  *float64
	avgHR     *int
	avgSpeed  *float64
	avgCad    *float64
	intensity string
}

// enrichStreamIntervals is the entry point for interval detection.
// It runs a two-tier strategy:
//
//  1. Tier-1 (FIT Splits): structured workout data from the device — zero false
//     positives; only available for FIT files with explicit workout records.
//  2. Tier-2 (Heuristic): binary segmentation on power/HR/speed signal — only
//     fires when Tier-1 found nothing; gated by sport type, hard-segment count
//     and confidence score.
func enrichStreamIntervals(ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint) error {
	// Sport gate: whitelist approach — only eligible sports get interval detection.
	var sportType string
	var isElectric bool
	if err := db.Pool.QueryRow(ctx,
		"SELECT sport_type, COALESCE(is_electric, false) FROM activities WHERE id = $1 AND user_id = $2",
		activityID, userID).Scan(&sportType, &isElectric); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("intervals: load sport: %w", err)
	}

	eligible := intervalEligibleExtra[sportType]
	if !eligible {
		if def, ok := sport.GetSportDef(sportType); ok {
			if def.SegmentGroup == "foot" {
				eligible = intervalEligibleFoot[sportType]
			} else {
				eligible = intervalEligibleGroups[def.SegmentGroup]
			}
		}
	}
	if !eligible {
		return clearActivityIntervals(ctx, db, activityID)
	}

	// Tier 1: FIT Splits (zero false positives).
	inserted, err := extractIntervalsFromSplits(ctx, db, activityID, userID)
	if err != nil {
		return err
	}
	if inserted > 0 {
		return nil // Tier-1 found intervals, done
	}

	// Tier 2: Heuristic (only for GPX/TCX or FIT without structured workouts).
	return enrichStreamIntervalsHeuristic(ctx, db, userID, activityID, stream, isElectric)
}

// enrichStreamIntervalsHeuristic is the Tier-2 binary-segmentation detector.
// It mirrors services/ml/enrichment/intervals.py but with additional gates:
//   - minimum intervalMinHardSegments (3) hard phases required
//   - confidence score >= 0.7 required before storing intervals
//
// The recommended Intervalltraining rule is additive. Losing the evidence
// clears intervals but does not remove previously assigned tags.
//
// isElectric suppresses the Power channel (motor assist dominates the signal
// on e-bikes, so high power does not imply a hard training phase).
func enrichStreamIntervalsHeuristic(ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint, isElectric bool) error {
	// 1. Map shared stream — all points included, nulls handled per-field in extractSignal.
	pts := make([]intervalStream, len(stream))
	for i, sp := range stream {
		pts[i] = intervalStream{
			T:         sp.Time,
			PowerW:    sp.PowerW,
			HeartRate: sp.HeartRate,
			SpeedMS:   sp.SpeedMs,
			Cadence:   sp.Cadence,
		}
	}

	// Any early exit path below clears stale activity_intervals rows from a
	// previous enrichment so downstream automation rules (has_structured_intervals)
	// see accurate interval state. Tag ownership lives exclusively in the
	// automation rule, so enrichment never mutates tags directly.
	if len(pts) < 2 {
		return clearActivityIntervals(ctx, db, activityID)
	}
	durationS := pts[len(pts)-1].T.Sub(pts[0].T).Seconds()
	if durationS < intervalMinActivityS {
		return clearActivityIntervals(ctx, db, activityID)
	}

	// 2. Extract + smooth primary signal.
	signal := extractSignal(pts, isElectric)
	if signal == nil {
		return clearActivityIntervals(ctx, db, activityID)
	}

	// 3. Binary segmentation.
	times := make([]time.Time, len(pts))
	for i, p := range pts {
		times[i] = p.T
	}
	var segs []intervalSegment
	binarySplit(signal, times, 0, len(signal)-1, 0, &segs)
	sortSegments(segs)

	if len(segs) == 0 {
		return clearActivityIntervals(ctx, db, activityID)
	}

	// 4. Classify segments.
	classified := classifySegments(segs, signal, pts)

	hardCount := 0
	for _, s := range classified {
		if s.intensity == "hard" {
			hardCount++
		}
	}
	if hardCount < intervalMinHardSegments {
		return clearActivityIntervals(ctx, db, activityID)
	}

	// 5. Confidence check — only persist intervals at confidence >= 0.7.
	confidence := computeIntervalConfidence(classified)
	if confidence < 0.7 {
		slog.Debug("intervals: rejected — confidence too low",
			"activity_id", activityID, "confidence", confidence, "hard_segments", hardCount)
		return clearActivityIntervals(ctx, db, activityID)
	}

	// Replace all intervals atomically so a partial detection cannot feed rules.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("intervals: begin replacement: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx,
		"DELETE FROM activity_intervals WHERE activity_id = $1",
		activityID,
	); err != nil {
		return fmt.Errorf("intervals: delete existing: %w", err)
	}

	for i, seg := range classified {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_intervals
			    (activity_id, segment_num, start_time, end_time,
			     duration_s, avg_power_w, avg_heart_rate,
			     avg_speed_ms, avg_cadence, intensity)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		`, activityID, i+1,
			seg.startT, seg.endT, seg.durationS,
			seg.avgPower, seg.avgHR,
			seg.avgSpeed, seg.avgCad,
			seg.intensity,
		); err != nil {
			return fmt.Errorf("intervals: insert segment %d: %w", i+1, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("intervals: commit replacement: %w", err)
	}

	slog.Info("intervals: heuristic enrichment complete",
		"activity_id", activityID,
		"segments", len(classified),
		"hard", hardCount,
		"confidence", confidence,
	)
	return nil
}

// computeIntervalConfidence returns a confidence score for detected intervals.
// Based on: number of work phases, duration regularity (CV), intensity
// regularity, and work/rest alternation pattern.
//
// Score thresholds (from spec):
//
//	3 work phases, CV < 0.40              → 0.5
//	4+ work phases, CV < 0.30            → 0.7
//	5+ work phases, CV < 0.25, strict alt → 0.9
//	FIT Splits (Tier-1)                   → 1.0
//
// Tag "Intervalltraining" only at confidence >= 0.7.
func computeIntervalConfidence(classified []classifiedSegment) float64 {
	// Collect work phase stats — filter out implausible durations.
	// Determine primary intensity metric from the first hard segment that has data,
	// then collect only that metric so all values are on the same scale.
	var primaryMetric string
	for _, s := range classified {
		if s.intensity == "hard" {
			if s.avgPower != nil {
				primaryMetric = "power"
			} else if s.avgHR != nil {
				primaryMetric = "hr"
			} else if s.avgSpeed != nil {
				primaryMetric = "speed"
			}
			break
		}
	}

	var workDurations []float64
	var workIntensities []float64
	for _, s := range classified {
		if s.intensity == "hard" && s.durationS >= 20 && s.durationS <= 1800 {
			workDurations = append(workDurations, float64(s.durationS))
			// Use the primary metric consistently to avoid mixing scales.
			switch primaryMetric {
			case "power":
				if s.avgPower != nil {
					workIntensities = append(workIntensities, *s.avgPower)
				}
			case "hr":
				if s.avgHR != nil {
					workIntensities = append(workIntensities, float64(*s.avgHR))
				}
			case "speed":
				if s.avgSpeed != nil {
					workIntensities = append(workIntensities, *s.avgSpeed)
				}
			}
		}
	}

	workCount := len(workDurations)
	if workCount < 3 {
		return 0.0 // not enough work phases
	}

	// Duration CV (Coefficient of Variation = stddev / mean).
	durationMean := meanSlice(workDurations)
	durationCV := 1.0
	if durationMean > 0 {
		durationCV = stddev(workDurations) / durationMean
	}
	if durationCV >= 0.40 {
		return 0.0 // too irregular
	}

	// Intensity CV (optional — only if we have intensity data).
	// Default 1.0 (= "irregular") when no data → prevents false 0.9 score.
	intensityCV := 1.0
	if len(workIntensities) >= 3 {
		intMean := meanSlice(workIntensities)
		if intMean > 0 {
			intensityCV = stddev(workIntensities) / intMean
		}
	}

	// Work/rest alternation check.
	alternationCount := 0
	for i := 1; i < len(classified); i++ {
		prevHard := classified[i-1].intensity == "hard"
		currHard := classified[i].intensity == "hard"
		if prevHard != currHard {
			alternationCount++
		}
	}
	alternationRatio := 0.0
	if len(classified) > 1 {
		alternationRatio = float64(alternationCount) / float64(len(classified)-1)
	}

	// Score calculation.
	switch {
	case workCount >= 5 && durationCV < 0.25 && alternationRatio >= 0.60 && intensityCV < 0.25:
		return 0.9
	case workCount >= 4 && durationCV < 0.30:
		return 0.7
	default:
		return 0.5
	}
}

// clearActivityIntervals deletes stale activity_intervals rows when the
// detector determines an activity does not contain structured intervals.
func clearActivityIntervals(ctx context.Context, db *database.DB, activityID string) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_intervals WHERE activity_id = $1", activityID); err != nil {
		return fmt.Errorf("intervals: clear stale evidence: %w", err)
	}
	return nil
}

// forwardBackfill fills null gaps in raw using forward-fill then backfill.
// isValid[i] indicates whether raw[i] was a real measurement.
func forwardBackfill(raw []float64, isValid []bool) {
	// forward fill
	last := -1
	for i := range raw {
		if isValid[i] {
			last = i
		} else if last >= 0 {
			raw[i] = raw[last]
		}
	}
	// backfill leading nulls
	first := -1
	for i := range raw {
		if isValid[i] {
			first = i
			break
		}
	}
	if first > 0 {
		for i := range first {
			raw[i] = raw[first]
		}
	}
}

// extractSignal picks the best signal channel (power > HR) and applies
// forward-backfill for nulls then rolling-mean smoothing.
// Returns nil if neither power nor HR has >50 % non-null coverage. Power also has
// to be above 0 W in more than a quarter of the points: an interval session with
// long recoveries spends more than half of its time freewheeling, but little
// pedalling is no training signal.
//
// Speed is intentionally NOT used as a fallback. Speed variations on outdoor
// activities are driven by terrain (hills, traffic lights, wind) and, for
// e-bikes, by motor-assist mode changes — not by training intensity. Feeding
// speed into the binary-segmentation detector produces confident-looking false
// positives on pure endurance rides. Without power or HR, the device simply
// does not have enough signal to claim "Intervalltraining".
//
// Power is ALSO skipped when isElectric is true. On an e-bike, the recorded
// power is the rider+motor combined output; a "high power" phase can be pure
// Turbo-mode assist, not effort. Only HR remains as a trustworthy signal.
func extractSignal(pts []intervalStream, isElectric bool) []float64 {
	n := len(pts)

	// Power — skipped on e-bikes (motor assistance masks rider effort).
	if !isElectric {
		raw := make([]float64, n)
		valid := make([]bool, n)
		cnt, pedalling := 0, 0
		for sample := range activityutil.Samples(pts, intervalPower) {
			for i := sample.First; i < sample.End; i++ {
				raw[i], valid[i] = sample.Value, !sample.Missing
				if !sample.Missing {
					cnt++
				}
				if sample.Value > 0 {
					pedalling++
				}
			}
		}
		if cnt > n/2 && pedalling > n/4 {
			forwardBackfill(raw, valid)
			return rollingMean(raw, intervalSmoothWindow)
		}
	}

	// Heart rate
	{
		cnt := 0
		for _, p := range pts {
			if p.HeartRate != nil {
				cnt++
			}
		}
		if cnt > n/2 {
			raw := make([]float64, n)
			valid := make([]bool, n)
			for i, p := range pts {
				if p.HeartRate != nil {
					raw[i] = float64(*p.HeartRate)
					valid[i] = true
				}
			}
			forwardBackfill(raw, valid)
			return rollingMean(raw, intervalSmoothWindow)
		}
	}

	return nil
}

// rollingMean applies numpy.convolve(arr, ones(w)/w, mode="same").
// For "same" mode the output length equals the input length; near the edges the
// window is implicitly clipped (zero-padded on both sides like numpy).
func rollingMean(arr []float64, window int) []float64 {
	n := len(arr)
	out := make([]float64, n)
	half := window / 2
	for i := range arr {
		sum := 0.0
		cnt := 0
		for j := i - half; j < i-half+window; j++ {
			if j >= 0 && j < n {
				sum += arr[j]
				cnt++
			}
		}
		if cnt > 0 {
			out[i] = sum / float64(cnt)
		}
	}
	return out
}

// variance computes the population variance of a slice.
func variance(s []float64) float64 {
	if len(s) == 0 {
		return 0
	}
	mean := 0.0
	for _, v := range s {
		mean += v
	}
	mean /= float64(len(s))
	vr := 0.0
	for _, v := range s {
		d := v - mean
		vr += d * d
	}
	return vr / float64(len(s))
}

// stddev returns the population standard deviation.
func stddev(s []float64) float64 {
	return math.Sqrt(variance(s))
}

// meanSlice returns the arithmetic mean of a slice (0 for empty).
func meanSlice(s []float64) float64 {
	if len(s) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range s {
		sum += v
	}
	return sum / float64(len(s))
}

// binarySplit recursively splits [left, right] at the index that maximises
// variance reduction, mirroring _binary_split in intervals.py.
func binarySplit(signal []float64, times []time.Time, left, right, depth int, out *[]intervalSegment) {
	segDur := times[right].Sub(times[left]).Seconds()
	if segDur < intervalMinSegmentS || depth > intervalMaxDepth {
		*out = append(*out, intervalSegment{
			startIdx: left, endIdx: right,
			startT: times[left], endT: times[right],
		})
		return
	}

	sub := signal[left : right+1]
	totalVar := variance(sub) * float64(len(sub))

	bestIdx := -1
	bestScore := -1.0

	for i := left + 1; i < right; i++ {
		if times[i].Sub(times[left]).Seconds() < intervalMinSegmentS {
			continue
		}
		if times[right].Sub(times[i]).Seconds() < intervalMinSegmentS {
			break
		}
		lSeg := signal[left:i]
		rSeg := signal[i : right+1]
		if len(lSeg) < 2 || len(rSeg) < 2 {
			continue
		}
		score := totalVar - (variance(lSeg)*float64(len(lSeg)) + variance(rSeg)*float64(len(rSeg)))
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}

	if bestIdx < 0 || bestScore < stddev(sub)*0.5 {
		*out = append(*out, intervalSegment{
			startIdx: left, endIdx: right,
			startT: times[left], endT: times[right],
		})
		return
	}

	binarySplit(signal, times, left, bestIdx, depth+1, out)
	binarySplit(signal, times, bestIdx+1, right, depth+1, out)
}

// sortSegments sorts segments by startIdx (insertion sort — typically few segments).
func sortSegments(segs []intervalSegment) {
	for i := 1; i < len(segs); i++ {
		key := segs[i]
		j := i - 1
		for j >= 0 && segs[j].startIdx > key.startIdx {
			segs[j+1] = segs[j]
			j--
		}
		segs[j+1] = key
	}
}

// classifySegments mirrors _classify_segments in intervals.py.
func classifySegments(segs []intervalSegment, signal []float64, pts []intervalStream) []classifiedSegment {
	globalMean := meanSlice(signal)
	result := make([]classifiedSegment, 0, len(segs))

	for _, seg := range segs {
		sl := signal[seg.startIdx : seg.endIdx+1]
		segMean := meanSlice(sl)

		ratio := 1.0
		if globalMean > 0 {
			ratio = segMean / globalMean
		}

		intensity := "recovery"
		switch {
		case ratio > intervalHardRatio:
			intensity = "hard"
		case ratio >= intervalModerateRatio:
			intensity = "moderate"
		case ratio >= intervalEasyRatio:
			intensity = "easy"
		}

		segPts := pts[seg.startIdx : seg.endIdx+1]

		var hrSum, hrCnt int
		var speedSum float64
		var speedCnt int
		var cadSum float64
		var cadCnt int

		for _, p := range segPts {
			if p.HeartRate != nil {
				hrSum += *p.HeartRate
				hrCnt++
			}
			if p.SpeedMS != nil {
				speedSum += *p.SpeedMS
				speedCnt++
			}
			if p.Cadence != nil {
				cadSum += *p.Cadence
				cadCnt++
			}
		}

		durationS := max(int(seg.endT.Sub(seg.startT).Seconds()), 1)

		cs := classifiedSegment{
			startT:    seg.startT,
			endT:      seg.endT,
			durationS: durationS,
			intensity: intensity,
		}
		if v, ok := activityutil.MeanPower(segPts, intervalPower); ok {
			cs.avgPower = &v
		}
		if hrCnt > 0 {
			// avgHR column is INT (services/api/internal/migrate/migrations/000101_activity_intervals.up.sql)
			// so we round to nearest instead of relying on Go int-division truncation.
			v := int(math.Round(float64(hrSum) / float64(hrCnt)))
			cs.avgHR = &v
		}
		if speedCnt > 0 {
			v := speedSum / float64(speedCnt)
			cs.avgSpeed = &v
		}
		if cadCnt > 0 {
			v := cadSum / float64(cadCnt)
			cs.avgCad = &v
		}

		result = append(result, cs)
	}

	return result
}
