package activityutil

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ConflictPolicy controls how non-nil conflicting values at the same timestamp
// are handled during stream consolidation.
type ConflictPolicy int

const (
	// ConflictSkip merges only exact duplicates and lossless NULL/non-NULL
	// complements. Any timestamp group with a genuine non-nil conflict retains
	// its original rows verbatim in ConsolidateResult.Points and is recorded in
	// ConsolidateResult.Report.Conflicts.
	ConflictSkip ConflictPolicy = iota

	// ConflictLastNonNil resolves non-nil conflicts deterministically by taking
	// the last non-nil value in input order. MUST ONLY be used by file parsers
	// where input order is deterministic file order — NEVER on DB reads.
	ConflictLastNonNil

	// ConflictMostComplete resolves non-nil conflicts by selecting the row in
	// the timestamp group with the highest count of non-nil fields (excluding
	// Time), breaking ties deterministically by lexicographically largest
	// canonical SHA-256 row hash (independent of DB row scan order).
	ConflictMostComplete
)

// TimestampConflict describes a timestamp group that contained at least one
// genuine non-nil conflict across rows.
type TimestampConflict struct {
	Time     time.Time
	RowCount int
	Columns  []string // sorted unique snake_case column names that differed
}

// ConsolidateReport summarizes what happened during stream consolidation.
type ConsolidateReport struct {
	InputRows                    int
	OutputRows                   int
	ExactDuplicates              int // extra rows dropped identically in lossless groups
	LosslessMerged               int // extra rows merged without conflict in lossless groups
	ConflictGroups               int // distinct timestamps with >= 1 non-nil conflict
	ConflictRows                 int // total input rows belonging to conflict groups
	ClockJumpsDetected           int // non-monotonic timestamp regressions observed
	ClockJumpDuplicateTimestamps int // distinct timestamps that reappeared after a clock jump
	Conflicts                    []TimestampConflict
}

// ConsolidateResult separates consolidated output points from conflict metadata.
type ConsolidateResult struct {
	Points []model.StreamPoint
	Report ConsolidateReport
}

type scalarUse int

const (
	reading scalarUse = iota
	positive
	technical
)

type scalarField[N float64 | float32 | int16 | int32] struct {
	colName   string
	fieldName string
	use       scalarUse
	ptr       func(*model.StreamPoint) **N
}

// StreamScalar describes a stored scalar and how to recognise a measurement
// in a parsed point. Calculated fields and counters have no presence test.
type StreamScalar struct {
	Column, Field string
	PositiveOnly  bool
	Present       func(*model.StreamPoint) bool
}

// StreamScalars supplies the same ordered fields for parsed and stored counts.
func StreamScalars() []StreamScalar {
	var fields []StreamScalar
	fields = appendScalars(fields, streamF64Fields)
	fields = appendScalars(fields, streamF32Fields)
	fields = appendScalars(fields, streamI16Fields)
	return appendScalars(fields, streamI32Fields)
}

func appendScalars[N float64 | float32 | int16 | int32](out []StreamScalar, fields []scalarField[N]) []StreamScalar {
	for _, f := range fields {
		scalar := StreamScalar{Column: f.colName, Field: f.fieldName, PositiveOnly: f.use == positive}
		if f.use != technical {
			scalar.Present = func(p *model.StreamPoint) bool {
				v := *f.ptr(p)
				return v != nil && (f.use != positive || *v > 0)
			}
		}
		out = append(out, scalar)
	}
	return out
}

// Field descriptor tables covering every scalar pointer field of
// model.StreamPoint (all fields except Time, Lat, Lng, DeveloperFields, and
// DeveloperFieldsFormat, which have dedicated handling). Completeness is
// enforced by TestConsolidateStreamsCoversAllStreamPointFields.
var (
	streamF64Fields = []scalarField[float64]{
		{"altitude_m", "AltitudeM", reading, func(p *model.StreamPoint) **float64 { return &p.AltitudeM }},
		{"speed_ms", "SpeedMS", reading, func(p *model.StreamPoint) **float64 { return &p.SpeedMS }},
		{"distance_m", "DistanceM", technical, func(p *model.StreamPoint) **float64 { return &p.DistanceM }},
		{"grade_pct", "GradePct", technical, func(p *model.StreamPoint) **float64 { return &p.GradePct }},
		{"vertical_speed_ms", "VerticalSpeedMs", technical, func(p *model.StreamPoint) **float64 { return &p.VerticalSpeedMs }},
		{"ascent_rate_ms", "AscentRateMs", technical, func(p *model.StreamPoint) **float64 { return &p.AscentRateMs }},
		{"time_from_course_s", "TimeFromCourseS", technical, func(p *model.StreamPoint) **float64 { return &p.TimeFromCourseS }},
		{"step_length_mm", "StepLengthMm", reading, func(p *model.StreamPoint) **float64 { return &p.StepLengthMm }},
		{"vertical_ratio_pct", "VerticalRatioPct", reading, func(p *model.StreamPoint) **float64 { return &p.VerticalRatioPct }},
		{"stance_time_balance_pct", "StanceTimeBalancePct", reading, func(p *model.StreamPoint) **float64 { return &p.StanceTimeBalancePct }},
		{"cycle_length_m", "CycleLengthM", reading, func(p *model.StreamPoint) **float64 { return &p.CycleLengthM }},
		{"fractional_cadence", "FractionalCadence", technical, func(p *model.StreamPoint) **float64 { return &p.FractionalCadence }},
		{"left_torque_effectiveness_pct", "LeftTorqueEffectivenessPct", reading, func(p *model.StreamPoint) **float64 { return &p.LeftTorqueEffectivenessPct }},
		{"right_torque_effectiveness_pct", "RightTorqueEffectivenessPct", reading, func(p *model.StreamPoint) **float64 { return &p.RightTorqueEffectivenessPct }},
		{"left_pedal_smoothness_pct", "LeftPedalSmoothnessPct", reading, func(p *model.StreamPoint) **float64 { return &p.LeftPedalSmoothnessPct }},
		{"right_pedal_smoothness_pct", "RightPedalSmoothnessPct", reading, func(p *model.StreamPoint) **float64 { return &p.RightPedalSmoothnessPct }},
		{"combined_pedal_smoothness_pct", "CombinedPedalSmoothnessPct", reading, func(p *model.StreamPoint) **float64 { return &p.CombinedPedalSmoothnessPct }},
		{"left_power_phase_start_deg", "LeftPowerPhaseStartDeg", reading, func(p *model.StreamPoint) **float64 { return &p.LeftPowerPhaseStartDeg }},
		{"left_power_phase_end_deg", "LeftPowerPhaseEndDeg", reading, func(p *model.StreamPoint) **float64 { return &p.LeftPowerPhaseEndDeg }},
		{"left_power_phase_peak_start_deg", "LeftPowerPhasePeakStartDeg", reading, func(p *model.StreamPoint) **float64 { return &p.LeftPowerPhasePeakStartDeg }},
		{"left_power_phase_peak_end_deg", "LeftPowerPhasePeakEndDeg", reading, func(p *model.StreamPoint) **float64 { return &p.LeftPowerPhasePeakEndDeg }},
		{"right_power_phase_start_deg", "RightPowerPhaseStartDeg", reading, func(p *model.StreamPoint) **float64 { return &p.RightPowerPhaseStartDeg }},
		{"right_power_phase_end_deg", "RightPowerPhaseEndDeg", reading, func(p *model.StreamPoint) **float64 { return &p.RightPowerPhaseEndDeg }},
		{"right_power_phase_peak_start_deg", "RightPowerPhasePeakStartDeg", reading, func(p *model.StreamPoint) **float64 { return &p.RightPowerPhasePeakStartDeg }},
		{"right_power_phase_peak_end_deg", "RightPowerPhasePeakEndDeg", reading, func(p *model.StreamPoint) **float64 { return &p.RightPowerPhasePeakEndDeg }},
		{"total_hemoglobin_conc", "TotalHemoglobinConc", reading, func(p *model.StreamPoint) **float64 { return &p.TotalHemoglobinConc }},
		{"total_hemoglobin_conc_min", "TotalHemoglobinConcMin", reading, func(p *model.StreamPoint) **float64 { return &p.TotalHemoglobinConcMin }},
		{"total_hemoglobin_conc_max", "TotalHemoglobinConcMax", reading, func(p *model.StreamPoint) **float64 { return &p.TotalHemoglobinConcMax }},
		{"saturated_hemoglobin_pct", "SaturatedHemoglobinPct", reading, func(p *model.StreamPoint) **float64 { return &p.SaturatedHemoglobinPct }},
		{"saturated_hemoglobin_pct_min", "SaturatedHemoglobinPctMin", reading, func(p *model.StreamPoint) **float64 { return &p.SaturatedHemoglobinPctMin }},
		{"saturated_hemoglobin_pct_max", "SaturatedHemoglobinPctMax", reading, func(p *model.StreamPoint) **float64 { return &p.SaturatedHemoglobinPctMax }},
		{"core_temperature_c", "CoreTemperatureC", reading, func(p *model.StreamPoint) **float64 { return &p.CoreTemperatureC }},
		{"enhanced_respiration_rate", "EnhancedRespirationRate", reading, func(p *model.StreamPoint) **float64 { return &p.EnhancedRespirationRate }},
		{"current_stress", "CurrentStress", reading, func(p *model.StreamPoint) **float64 { return &p.CurrentStress }},
		{"battery_soc_pct", "BatterySocPct", reading, func(p *model.StreamPoint) **float64 { return &p.BatterySocPct }},
		{"grit", "Grit", reading, func(p *model.StreamPoint) **float64 { return &p.Grit }},
		{"flow", "Flow", reading, func(p *model.StreamPoint) **float64 { return &p.Flow }},
		{"gap_speed_ms", "GapSpeedMS", technical, func(p *model.StreamPoint) **float64 { return &p.GapSpeedMS }},
		{"ball_speed_ms", "BallSpeedMs", reading, func(p *model.StreamPoint) **float64 { return &p.BallSpeedMs }},
		{"depth_m", "DepthM", reading, func(p *model.StreamPoint) **float64 { return &p.DepthM }},
		{"next_stop_depth_m", "NextStopDepthM", reading, func(p *model.StreamPoint) **float64 { return &p.NextStopDepthM }},
		{"pressure_sac", "PressureSac", reading, func(p *model.StreamPoint) **float64 { return &p.PressureSac }},
		{"volume_sac", "VolumeSac", reading, func(p *model.StreamPoint) **float64 { return &p.VolumeSac }},
		{"rmv", "Rmv", reading, func(p *model.StreamPoint) **float64 { return &p.Rmv }},
		{"po2", "Po2", reading, func(p *model.StreamPoint) **float64 { return &p.Po2 }},
		{"running_smoothness_pct", "RunningSmoothnessPct", reading, func(p *model.StreamPoint) **float64 { return &p.RunningSmoothnessPct }},
		{"glucose_mg_dl", "GlucoseMgDl", reading, func(p *model.StreamPoint) **float64 { return &p.GlucoseMgDl }},
	}

	streamF32Fields = []scalarField[float32]{
		{"stance_time_percent", "StanceTimePercent", reading, func(p *model.StreamPoint) **float32 { return &p.StanceTimePercent }},
		{"heading", "Heading", reading, func(p *model.StreamPoint) **float32 { return &p.Heading }},
	}

	streamI16Fields = []scalarField[int16]{
		{"heart_rate", "HeartRate", positive, func(p *model.StreamPoint) **int16 { return &p.HeartRate }},
		{"power_w", "PowerW", positive, func(p *model.StreamPoint) **int16 { return &p.PowerW }},
		{"cadence", "Cadence", positive, func(p *model.StreamPoint) **int16 { return &p.Cadence }},
		{"temperature_c", "TemperatureC", reading, func(p *model.StreamPoint) **int16 { return &p.TemperatureC }},
		{"respiration_rate", "RespirationRate", reading, func(p *model.StreamPoint) **int16 { return &p.RespirationRate }},
		{"stress_level", "StressLevel", reading, func(p *model.StreamPoint) **int16 { return &p.StressLevel }},
		{"ground_contact_time_ms", "GroundContactTimeMs", reading, func(p *model.StreamPoint) **int16 { return &p.GroundContactTimeMs }},
		{"vertical_oscillation_mm", "VerticalOscillationMm", reading, func(p *model.StreamPoint) **int16 { return &p.VerticalOscillationMm }},
		{"left_right_balance", "LeftRightBalance", reading, func(p *model.StreamPoint) **int16 { return &p.LeftRightBalance }},
		{"gps_accuracy_m", "GpsAccuracyM", technical, func(p *model.StreamPoint) **int16 { return &p.GpsAccuracyM }},
		{"resistance", "Resistance", reading, func(p *model.StreamPoint) **int16 { return &p.Resistance }},
		{"activity_type", "ActivityType", technical, func(p *model.StreamPoint) **int16 { return &p.ActivityType }},
		{"device_index", "DeviceIndex", technical, func(p *model.StreamPoint) **int16 { return &p.DeviceIndex }},
		{"left_pco_mm", "LeftPcoMm", reading, func(p *model.StreamPoint) **int16 { return &p.LeftPcoMm }},
		{"right_pco_mm", "RightPcoMm", reading, func(p *model.StreamPoint) **int16 { return &p.RightPcoMm }},
		{"ebike_battery_level_pct", "EbikeBatteryLevelPct", reading, func(p *model.StreamPoint) **int16 { return &p.EbikeBatteryLevelPct }},
		{"ebike_assist_mode", "EbikeAssistMode", reading, func(p *model.StreamPoint) **int16 { return &p.EbikeAssistMode }},
		{"ebike_assist_level_pct", "EbikeAssistLevelPct", reading, func(p *model.StreamPoint) **int16 { return &p.EbikeAssistLevelPct }},
		{"potential_stamina", "PotentialStamina", reading, func(p *model.StreamPoint) **int16 { return &p.PotentialStamina }},
		{"stamina", "Stamina", reading, func(p *model.StreamPoint) **int16 { return &p.Stamina }},
		{"stroke_type", "StrokeType", reading, func(p *model.StreamPoint) **int16 { return &p.StrokeType }},
		{"zone", "Zone", reading, func(p *model.StreamPoint) **int16 { return &p.Zone }},
		{"cns_load_pct", "CnsLoadPct", reading, func(p *model.StreamPoint) **int16 { return &p.CnsLoadPct }},
		{"radar_vehicle_count", "RadarVehicleCount", reading, func(p *model.StreamPoint) **int16 { return &p.RadarVehicleCount }},
		{"radar_nearest_range_m", "RadarNearestRangeM", reading, func(p *model.StreamPoint) **int16 { return &p.RadarNearestRangeM }},
		{"radar_total_count", "RadarTotalCount", technical, func(p *model.StreamPoint) **int16 { return &p.RadarTotalCount }},
	}

	streamI32Fields = []scalarField[int32]{
		{"calories", "Calories", technical, func(p *model.StreamPoint) **int32 { return &p.Calories }},
		{"total_cycles", "TotalCycles", technical, func(p *model.StreamPoint) **int32 { return &p.TotalCycles }},
		{"accumulated_power_w", "AccumulatedPowerW", technical, func(p *model.StreamPoint) **int32 { return &p.AccumulatedPowerW }},
		{"absolute_pressure_pa", "AbsolutePressurePa", reading, func(p *model.StreamPoint) **int32 { return &p.AbsolutePressurePa }},
		{"motor_power_w", "MotorPowerW", reading, func(p *model.StreamPoint) **int32 { return &p.MotorPowerW }},
		{"ebike_travel_range_km", "EbikeTravelRangeKm", reading, func(p *model.StreamPoint) **int32 { return &p.EbikeTravelRangeKm }},
		{"next_stop_time_s", "NextStopTimeS", reading, func(p *model.StreamPoint) **int32 { return &p.NextStopTimeS }},
		{"time_to_surface_s", "TimeToSurfaceS", reading, func(p *model.StreamPoint) **int32 { return &p.TimeToSurfaceS }},
		{"ndl_time_s", "NdlTimeS", reading, func(p *model.StreamPoint) **int32 { return &p.NdlTimeS }},
		{"n2_load_pct", "N2LoadPct", reading, func(p *model.StreamPoint) **int32 { return &p.N2LoadPct }},
		{"air_time_remaining_s", "AirTimeRemainingS", reading, func(p *model.StreamPoint) **int32 { return &p.AirTimeRemainingS }},
	}
)

// canonicalTimeKey normalizes t to UTC and strips Go's monotonic clock reading
// so equal instants always produce identical map[time.Time] keys while
// preserving full nanosecond precision.
func canonicalTimeKey(t time.Time) time.Time {
	return t.UTC().Round(0)
}

// HasNonMonotonicTimestamps reports whether points contain any backward
// timestamp regression (points[i].Time < points[i-1].Time).
func HasNonMonotonicTimestamps(points []model.StreamPoint) bool {
	for i := 1; i < len(points); i++ {
		if points[i].Time.Before(points[i-1].Time) {
			return true
		}
	}
	return false
}

// IsStrictlyMonotonicUnique reports whether points are already in strictly
// increasing timestamp order with zero duplicate timestamps. Callers can use
// this zero-allocation fast-path to skip consolidation on clean streams.
func IsStrictlyMonotonicUnique(points []model.StreamPoint) bool {
	for i := 1; i < len(points); i++ {
		if !points[i].Time.After(points[i-1].Time) {
			return false
		}
	}
	return true
}

// ConsolidateStreamsByTime groups stream points by exact UTC timestamp
// (preserving sub-second precision) and consolidates duplicate timestamps
// according to policy. The caller's slice and any DeveloperFields maps/slices
// are never mutated.
func ConsolidateStreamsByTime(points []model.StreamPoint, policy ConflictPolicy) ConsolidateResult {
	res := ConsolidateResult{
		Report: ConsolidateReport{
			InputRows: len(points),
		},
	}
	if len(points) == 0 {
		return res
	}

	type group struct {
		key  time.Time
		rows []model.StreamPoint
	}
	groups := make([]group, 0, len(points))
	idxByTime := make(map[time.Time]int, len(points))

	var prevKey time.Time
	for i := range points {
		pt := points[i]
		key := canonicalTimeKey(pt.Time)
		if i > 0 && key.Before(prevKey) {
			res.Report.ClockJumpsDetected++
		}
		prevKey = key
		if gi, ok := idxByTime[key]; ok {
			groups[gi].rows = append(groups[gi].rows, pt)
		} else {
			idxByTime[key] = len(groups)
			groups = append(groups, group{key: key, rows: []model.StreamPoint{pt}})
		}
	}

	out := make([]model.StreamPoint, 0, len(groups))
	for _, g := range groups {
		out = consolidateGroup(out, g.key, g.rows, policy, &res.Report)
	}
	res.Points = out
	res.Report.OutputRows = len(out)
	return res
}

// ConsolidateParsedStreams consolidates duplicate timestamps within each
// monotonic run in file order. When a timestamp jumps backward relative to the
// immediately preceding point, a new monotonic run begins instead of globally
// fusing physically distant samples across a device clock reset. Power and
// cadence of a parsed file (ConflictLastNonNil) are cleaned in points first.
func ConsolidateParsedStreams(points []model.StreamPoint, policy ConflictPolicy) ConsolidateResult {
	res := ConsolidateResult{
		Report: ConsolidateReport{
			InputRows: len(points),
		},
	}
	if len(points) == 0 {
		return res
	}
	if policy == ConflictLastNonNil {
		cleanParsedZeros(points, func(p *model.StreamPoint) **int16 { return &p.PowerW })
		cleanParsedZeros(points, func(p *model.StreamPoint) **int16 { return &p.Cadence })
	}

	out := make([]model.StreamPoint, 0, len(points))
	seenInPreviousRuns := make(map[time.Time]struct{})
	currentRunSeen := make(map[time.Time]struct{})

	runStart := 0
	prevKey := canonicalTimeKey(points[0].Time)

	flushGroup := func(start, end int, key time.Time) {
		if _, dupAcrossJump := seenInPreviousRuns[key]; dupAcrossJump {
			res.Report.ClockJumpDuplicateTimestamps++
		}
		currentRunSeen[key] = struct{}{}
		out = consolidateGroup(out, key, points[start:end], policy, &res.Report)
	}

	for i := 1; i < len(points); i++ {
		key := canonicalTimeKey(points[i].Time)
		if key.Equal(prevKey) {
			continue
		}
		flushGroup(runStart, i, prevKey)
		if key.Before(prevKey) {
			res.Report.ClockJumpsDetected++
			for k := range currentRunSeen {
				seenInPreviousRuns[k] = struct{}{}
			}
			clear(currentRunSeen)
		}
		runStart = i
		prevKey = key
	}
	flushGroup(runStart, len(points), prevKey)

	if res.Report.ClockJumpDuplicateTimestamps > 0 {
		slog.Warn("consolidate parsed streams: duplicate timestamps reappeared after clock jump",
			"clock_jumps", res.Report.ClockJumpsDetected,
			"reappearing_timestamps", res.Report.ClockJumpDuplicateTimestamps)
	}

	res.Points = out
	res.Report.OutputRows = len(out)
	return res
}

func consolidateGroup(
	out []model.StreamPoint,
	key time.Time,
	rows []model.StreamPoint,
	policy ConflictPolicy,
	report *ConsolidateReport,
) []model.StreamPoint {
	if len(rows) == 1 {
		return append(out, cloneStreamPoint(rows[0]))
	}

	merged, conflictCols := mergeGroup(rows, policy)
	if len(conflictCols) > 0 {
		report.ConflictGroups++
		report.ConflictRows += len(rows)
		report.Conflicts = append(report.Conflicts, TimestampConflict{
			Time:     key,
			RowCount: len(rows),
			Columns:  conflictCols,
		})
		switch policy {
		case ConflictSkip:
			for _, r := range rows {
				out = append(out, cloneStreamPoint(r))
			}
			return out
		case ConflictMostComplete:
			return append(out, resolveMostComplete(rows, merged, conflictCols))
		case ConflictLastNonNil:
			return append(out, merged)
		default:
			for _, r := range rows {
				out = append(out, cloneStreamPoint(r))
			}
			return out
		}
	}

	exactDups, losslessMerges := countLosslessDupBreakdown(rows)
	report.ExactDuplicates += exactDups
	report.LosslessMerged += losslessMerges
	return append(out, merged)
}

// countLosslessDupBreakdown splits the (len(rows)-1) collapsed rows in a
// lossless group into exact duplicates vs complementary merges in O(k) time
// using canonicalRowHash buckets with streamPointsEqual verification.
func countLosslessDupBreakdown(rows []model.StreamPoint) (exactDups, losslessMerges int) {
	seenBuckets := make(map[string][]int, len(rows))
	for i := range rows {
		h := canonicalRowHash(&rows[i])
		if i == 0 {
			seenBuckets[h] = []int{0}
			continue
		}
		matched := false
		for _, prevIdx := range seenBuckets[h] {
			if streamPointsEqual(&rows[i], &rows[prevIdx]) {
				matched = true
				break
			}
		}
		if matched {
			exactDups++
		} else {
			losslessMerges++
			seenBuckets[h] = append(seenBuckets[h], i)
		}
	}
	return exactDups, losslessMerges
}

func mergeGroup(rows []model.StreamPoint, policy ConflictPolicy) (merged model.StreamPoint, conflictCols []string) {
	conflictSet := make(map[string]struct{})
	addConflict := func(col string) {
		conflictSet[col] = struct{}{}
	}

	merged.Time = rows[0].Time

	// 1. Lat / Lng atomic pair.
	var hasCompletePair bool
	for i := range rows {
		r := &rows[i]
		if hasPartialLatLng(r) {
			addConflict("lat_lng_partial")
			continue
		}
		if !hasCompleteLatLng(r) {
			continue
		}
		if !hasCompletePair {
			lat, lng := *r.Lat, *r.Lng
			merged.Lat = &lat
			merged.Lng = &lng
			hasCompletePair = true
			continue
		}
		if *merged.Lat != *r.Lat || *merged.Lng != *r.Lng {
			addConflict("lat")
			addConflict("lng")
			if policy == ConflictLastNonNil {
				lat, lng := *r.Lat, *r.Lng
				merged.Lat = &lat
				merged.Lng = &lng
			}
		}
	}

	// 2. Scalar *float64 fields.
	for _, fd := range streamF64Fields {
		dst := fd.ptr(&merged)
		for i := range rows {
			src := *fd.ptr(&rows[i])
			if src == nil {
				continue
			}
			if *dst == nil {
				v := *src
				*dst = &v
				continue
			}
			if !f64Equal(**dst, *src) {
				addConflict(fd.colName)
				if policy == ConflictLastNonNil {
					v := *src
					*dst = &v
				}
			}
		}
	}

	// 3. Scalar *float32 fields.
	for _, fd := range streamF32Fields {
		dst := fd.ptr(&merged)
		for i := range rows {
			src := *fd.ptr(&rows[i])
			if src == nil {
				continue
			}
			if *dst == nil {
				v := *src
				*dst = &v
				continue
			}
			if !f32Equal(**dst, *src) {
				addConflict(fd.colName)
				if policy == ConflictLastNonNil {
					v := *src
					*dst = &v
				}
			}
		}
	}

	// 4. Scalar *int16 fields.
	for _, fd := range streamI16Fields {
		dst := fd.ptr(&merged)
		for i := range rows {
			src := *fd.ptr(&rows[i])
			if src == nil {
				continue
			}
			if *dst == nil {
				v := *src
				*dst = &v
				continue
			}
			if **dst != *src {
				addConflict(fd.colName)
				if policy == ConflictLastNonNil {
					v := *src
					*dst = &v
				}
			}
		}
	}

	// 5. Scalar *int32 fields.
	for _, fd := range streamI32Fields {
		dst := fd.ptr(&merged)
		for i := range rows {
			src := *fd.ptr(&rows[i])
			if src == nil {
				continue
			}
			if *dst == nil {
				v := *src
				*dst = &v
				continue
			}
			if **dst != *src {
				addConflict(fd.colName)
				if policy == ConflictLastNonNil {
					v := *src
					*dst = &v
				}
			}
		}
	}

	// 6. DeveloperFields (copy-on-merge; never mutate caller maps/slices) and
	// DeveloperFieldsFormat.
	var devMerged map[string]any
	var formatSet bool
	var formatVal int
	for i := range rows {
		r := &rows[i]
		hasFields := len(r.DeveloperFields) > 0
		if hasFields || r.DeveloperFieldsFormat != 0 {
			if !formatSet {
				formatVal = r.DeveloperFieldsFormat
				formatSet = true
			} else if formatVal != r.DeveloperFieldsFormat {
				addConflict("developer_fields_format")
				if policy == ConflictLastNonNil {
					formatVal = r.DeveloperFieldsFormat
				}
			}
		}
		if !hasFields {
			continue
		}
		if devMerged == nil {
			devMerged = make(map[string]any, len(r.DeveloperFields))
		}
		for k, v := range r.DeveloperFields {
			existing, exists := devMerged[k]
			if !exists {
				devMerged[k] = cloneAny(v)
				continue
			}
			if !devFieldValuesEqual(existing, v) {
				addConflict("developer_fields." + k)
				if policy == ConflictLastNonNil {
					devMerged[k] = cloneAny(v)
				}
			}
		}
	}
	merged.DeveloperFields = devMerged
	merged.DeveloperFieldsFormat = formatVal

	if len(conflictSet) > 0 {
		conflictCols = make([]string, 0, len(conflictSet))
		for col := range conflictSet {
			conflictCols = append(conflictCols, col)
		}
		sort.Strings(conflictCols)
	}
	return merged, conflictCols
}

func isFiniteF64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func isFiniteF32(v float32) bool {
	f := float64(v)
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func hasCompleteLatLng(p *model.StreamPoint) bool {
	return p.Lat != nil && p.Lng != nil && isFiniteF64(*p.Lat) && isFiniteF64(*p.Lng)
}

func hasPartialLatLng(p *model.StreamPoint) bool {
	if p.Lat == nil && p.Lng == nil {
		return false
	}
	return !hasCompleteLatLng(p)
}

func f64Equal(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	if math.IsNaN(a) || math.IsNaN(b) {
		return false
	}
	return a == b
}

func f32Equal(a, b float32) bool {
	if math.IsNaN(float64(a)) && math.IsNaN(float64(b)) {
		return true
	}
	if math.IsNaN(float64(a)) || math.IsNaN(float64(b)) {
		return false
	}
	return a == b
}

func streamPointsEqual(a, b *model.StreamPoint) bool {
	if hasPartialLatLng(a) || hasPartialLatLng(b) {
		return false
	}
	aGPS := hasCompleteLatLng(a)
	bGPS := hasCompleteLatLng(b)
	if aGPS != bGPS {
		return false
	}
	if aGPS && (*a.Lat != *b.Lat || *a.Lng != *b.Lng) {
		return false
	}

	for _, fd := range streamF64Fields {
		pa, pb := *fd.ptr(a), *fd.ptr(b)
		if (pa == nil) != (pb == nil) {
			return false
		}
		if pa != nil && !f64Equal(*pa, *pb) {
			return false
		}
	}
	for _, fd := range streamF32Fields {
		pa, pb := *fd.ptr(a), *fd.ptr(b)
		if (pa == nil) != (pb == nil) {
			return false
		}
		if pa != nil && !f32Equal(*pa, *pb) {
			return false
		}
	}
	for _, fd := range streamI16Fields {
		pa, pb := *fd.ptr(a), *fd.ptr(b)
		if (pa == nil) != (pb == nil) {
			return false
		}
		if pa != nil && *pa != *pb {
			return false
		}
	}
	for _, fd := range streamI32Fields {
		pa, pb := *fd.ptr(a), *fd.ptr(b)
		if (pa == nil) != (pb == nil) {
			return false
		}
		if pa != nil && *pa != *pb {
			return false
		}
	}

	if a.DeveloperFieldsFormat != b.DeveloperFieldsFormat {
		return false
	}
	if len(a.DeveloperFields) != len(b.DeveloperFields) {
		return false
	}
	for k, va := range a.DeveloperFields {
		vb, ok := b.DeveloperFields[k]
		if !ok || !devFieldValuesEqual(va, vb) {
			return false
		}
	}
	return true
}

// resolveMostComplete preserves every non-conflicting column already losslessly
// merged into merged, and resolves ONLY conflicting columns from the single
// highest-completeness row in rows (keeping Lat/Lng coupled and never emitting
// a partial coordinate pair).
func resolveMostComplete(rows []model.StreamPoint, merged model.StreamPoint, conflictCols []string) model.StreamPoint {
	winner := pickMostComplete(rows)
	conflictSet := make(map[string]struct{}, len(conflictCols))
	for _, col := range conflictCols {
		conflictSet[col] = struct{}{}
	}

	_, latConflict := conflictSet["lat"]
	_, lngConflict := conflictSet["lng"]
	_, partialConflict := conflictSet["lat_lng_partial"]
	if latConflict || lngConflict {
		if hasCompleteLatLng(&winner) {
			lat, lng := *winner.Lat, *winner.Lng
			merged.Lat = &lat
			merged.Lng = &lng
		} else {
			merged.Lat = nil
			merged.Lng = nil
		}
	} else if partialConflict {
		if hasCompleteLatLng(&winner) {
			lat, lng := *winner.Lat, *winner.Lng
			merged.Lat = &lat
			merged.Lng = &lng
		} else if !hasCompleteLatLng(&merged) {
			merged.Lat = nil
			merged.Lng = nil
		}
	}

	for _, fd := range streamF64Fields {
		if _, ok := conflictSet[fd.colName]; !ok {
			continue
		}
		if src := *fd.ptr(&winner); src != nil {
			v := *src
			*fd.ptr(&merged) = &v
		} else {
			*fd.ptr(&merged) = nil
		}
	}
	for _, fd := range streamF32Fields {
		if _, ok := conflictSet[fd.colName]; !ok {
			continue
		}
		if src := *fd.ptr(&winner); src != nil {
			v := *src
			*fd.ptr(&merged) = &v
		} else {
			*fd.ptr(&merged) = nil
		}
	}
	for _, fd := range streamI16Fields {
		if _, ok := conflictSet[fd.colName]; !ok {
			continue
		}
		if src := *fd.ptr(&winner); src != nil {
			v := *src
			*fd.ptr(&merged) = &v
		} else {
			*fd.ptr(&merged) = nil
		}
	}
	for _, fd := range streamI32Fields {
		if _, ok := conflictSet[fd.colName]; !ok {
			continue
		}
		if src := *fd.ptr(&winner); src != nil {
			v := *src
			*fd.ptr(&merged) = &v
		} else {
			*fd.ptr(&merged) = nil
		}
	}

	if _, fmtConflict := conflictSet["developer_fields_format"]; fmtConflict {
		merged.DeveloperFieldsFormat = winner.DeveloperFieldsFormat
		if len(winner.DeveloperFields) > 0 {
			cp := make(map[string]any, len(winner.DeveloperFields))
			for k, v := range winner.DeveloperFields {
				cp[k] = cloneAny(v)
			}
			merged.DeveloperFields = cp
		} else {
			merged.DeveloperFields = nil
		}
	} else if merged.DeveloperFields != nil {
		const prefix = "developer_fields."
		for col := range conflictSet {
			if len(col) <= len(prefix) || col[:len(prefix)] != prefix {
				continue
			}
			k := col[len(prefix):]
			if v, ok := winner.DeveloperFields[k]; ok {
				merged.DeveloperFields[k] = cloneAny(v)
			} else {
				delete(merged.DeveloperFields, k)
			}
		}
		if len(merged.DeveloperFields) == 0 {
			merged.DeveloperFields = nil
		}
	}

	return merged
}

func pickMostComplete(rows []model.StreamPoint) model.StreamPoint {
	bestIdx := 0
	bestScore := completenessScore(&rows[0])
	bestHash := ""

	for i := 1; i < len(rows); i++ {
		score := completenessScore(&rows[i])
		if score > bestScore {
			bestIdx = i
			bestScore = score
			bestHash = ""
			continue
		}
		if score == bestScore {
			if bestHash == "" {
				bestHash = canonicalRowHash(&rows[bestIdx])
			}
			candHash := canonicalRowHash(&rows[i])
			if candHash > bestHash {
				bestIdx = i
				bestHash = candHash
			}
		}
	}
	return rows[bestIdx]
}

func completenessScore(p *model.StreamPoint) int {
	score := 0
	if hasCompleteLatLng(p) {
		score += 2
	}
	for _, fd := range streamF64Fields {
		if v := *fd.ptr(p); v != nil && isFiniteF64(*v) {
			score++
		}
	}
	for _, fd := range streamF32Fields {
		if v := *fd.ptr(p); v != nil && isFiniteF32(*v) {
			score++
		}
	}
	for _, fd := range streamI16Fields {
		if *fd.ptr(p) != nil {
			score++
		}
	}
	for _, fd := range streamI32Fields {
		if *fd.ptr(p) != nil {
			score++
		}
	}
	if len(p.DeveloperFields) > 0 {
		score++
	}
	return score
}

func canonicalRowHash(p *model.StreamPoint) string {
	h := sha256.New()
	var buf [8]byte

	writeTag := func(present bool) {
		if present {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	writeF64 := func(v *float64) {
		if v == nil {
			writeTag(false)
			return
		}
		writeTag(true)
		f := *v
		if f == 0 {
			f = 0 // normalize -0.0 to +0.0
		}
		if math.IsNaN(f) {
			binary.BigEndian.PutUint64(buf[:], math.Float64bits(math.NaN()))
		} else {
			binary.BigEndian.PutUint64(buf[:], math.Float64bits(f))
		}
		_, _ = h.Write(buf[:])
	}
	writeF32 := func(v *float32) {
		if v == nil {
			writeTag(false)
			return
		}
		writeTag(true)
		f := *v
		if f == 0 {
			f = 0
		}
		if math.IsNaN(float64(f)) {
			binary.BigEndian.PutUint32(buf[:4], math.Float32bits(float32(math.NaN())))
		} else {
			binary.BigEndian.PutUint32(buf[:4], math.Float32bits(f))
		}
		_, _ = h.Write(buf[:4])
	}
	writeI16 := func(v *int16) {
		if v == nil {
			writeTag(false)
			return
		}
		writeTag(true)
		binary.BigEndian.PutUint16(buf[:2], uint16(*v))
		_, _ = h.Write(buf[:2])
	}
	writeI32 := func(v *int32) {
		if v == nil {
			writeTag(false)
			return
		}
		writeTag(true)
		binary.BigEndian.PutUint32(buf[:4], uint32(*v))
		_, _ = h.Write(buf[:4])
	}

	writeF64(p.Lat)
	writeF64(p.Lng)
	for _, fd := range streamF64Fields {
		writeF64(*fd.ptr(p))
	}
	for _, fd := range streamF32Fields {
		writeF32(*fd.ptr(p))
	}
	for _, fd := range streamI16Fields {
		writeI16(*fd.ptr(p))
	}
	for _, fd := range streamI32Fields {
		writeI32(*fd.ptr(p))
	}

	binary.BigEndian.PutUint64(buf[:], uint64(p.DeveloperFieldsFormat))
	_, _ = h.Write(buf[:])

	if len(p.DeveloperFields) == 0 {
		writeTag(false)
	} else {
		writeTag(true)
		keys := make([]string, 0, len(p.DeveloperFields))
		for k := range p.DeveloperFields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			binary.BigEndian.PutUint32(buf[:4], uint32(len(k)))
			_, _ = h.Write(buf[:4])
			_, _ = h.Write([]byte(k))
			writeCanonicalDevValue(h, p.DeveloperFields[k])
		}
	}

	return hex.EncodeToString(h.Sum(nil))
}

// writeCanonicalDevValue encodes arbitrary DeveloperFields values with explicit
// type tags into h so numeric types, special floats (NaN/±Inf), typed Go slices
// (including []uint8), and maps produce collision-free, order-independent hashes.
func writeCanonicalDevValue(h hash.Hash, v any) {
	var buf [8]byte
	if v == nil {
		_, _ = h.Write([]byte{0x00})
		return
	}
	if f, ok := toNumericFloat64(v); ok {
		_, _ = h.Write([]byte{0x02})
		if f == 0 {
			f = 0
		}
		if math.IsNaN(f) {
			binary.BigEndian.PutUint64(buf[:], math.Float64bits(math.NaN()))
		} else {
			binary.BigEndian.PutUint64(buf[:], math.Float64bits(f))
		}
		_, _ = h.Write(buf[:])
		return
	}
	switch tv := v.(type) {
	case bool:
		if tv {
			_, _ = h.Write([]byte{0x01, 1})
		} else {
			_, _ = h.Write([]byte{0x01, 0})
		}
		return
	case string:
		_, _ = h.Write([]byte{0x03})
		binary.BigEndian.PutUint32(buf[:4], uint32(len(tv)))
		_, _ = h.Write(buf[:4])
		_, _ = h.Write([]byte(tv))
		return
	case map[string]any:
		_, _ = h.Write([]byte{0x05})
		keys := make([]string, 0, len(tv))
		for k := range tv {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		binary.BigEndian.PutUint32(buf[:4], uint32(len(keys)))
		_, _ = h.Write(buf[:4])
		for _, k := range keys {
			binary.BigEndian.PutUint32(buf[:4], uint32(len(k)))
			_, _ = h.Write(buf[:4])
			_, _ = h.Write([]byte(k))
			writeCanonicalDevValue(h, tv[k])
		}
		return
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		_, _ = h.Write([]byte{0x04})
		n := rv.Len()
		binary.BigEndian.PutUint32(buf[:4], uint32(n))
		_, _ = h.Write(buf[:4])
		for i := range n {
			writeCanonicalDevValue(h, rv.Index(i).Interface())
		}
		return
	}
	// Fallback for any other Go type.
	_, _ = h.Write([]byte{0xFF})
	s := fmt.Sprintf("%T:%v", v, v)
	binary.BigEndian.PutUint32(buf[:4], uint32(len(s)))
	_, _ = h.Write(buf[:4])
	_, _ = h.Write([]byte(s))
}

func cloneStreamPoint(p model.StreamPoint) model.StreamPoint {
	cp := p
	if p.Lat != nil {
		v := *p.Lat
		cp.Lat = &v
	}
	if p.Lng != nil {
		v := *p.Lng
		cp.Lng = &v
	}
	for _, fd := range streamF64Fields {
		if src := *fd.ptr(&p); src != nil {
			v := *src
			*fd.ptr(&cp) = &v
		}
	}
	for _, fd := range streamF32Fields {
		if src := *fd.ptr(&p); src != nil {
			v := *src
			*fd.ptr(&cp) = &v
		}
	}
	for _, fd := range streamI16Fields {
		if src := *fd.ptr(&p); src != nil {
			v := *src
			*fd.ptr(&cp) = &v
		}
	}
	for _, fd := range streamI32Fields {
		if src := *fd.ptr(&p); src != nil {
			v := *src
			*fd.ptr(&cp) = &v
		}
	}
	if p.DeveloperFields != nil {
		cp.DeveloperFields = cloneDevFields(p.DeveloperFields)
	}
	return cp
}

func cloneDevFields(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}

func cloneAny(v any) any {
	if v == nil {
		return nil
	}
	switch tv := v.(type) {
	case map[string]any:
		return cloneDevFields(tv)
	case []any:
		if tv == nil {
			return ([]any)(nil)
		}
		cp := make([]any, len(tv))
		for i, elem := range tv {
			cp[i] = cloneAny(elem)
		}
		return cp
	case []int8:
		return slices.Clone(tv)
	case []uint8:
		return slices.Clone(tv)
	case []int16:
		return slices.Clone(tv)
	case []uint16:
		return slices.Clone(tv)
	case []int32:
		return slices.Clone(tv)
	case []uint32:
		return slices.Clone(tv)
	case []int64:
		return slices.Clone(tv)
	case []uint64:
		return slices.Clone(tv)
	case []int:
		return slices.Clone(tv)
	case []float32:
		return slices.Clone(tv)
	case []float64:
		return slices.Clone(tv)
	case []string:
		return slices.Clone(tv)
	case []bool:
		return slices.Clone(tv)
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		if rv.IsNil() {
			return v
		}
		cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := range rv.Len() {
			elem := cloneAny(rv.Index(i).Interface())
			if elem != nil {
				cp.Index(i).Set(reflect.ValueOf(elem))
			}
		}
		return cp.Interface()
	}
	return v
}

func devFieldValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if ia, okA := toSignedInt64(a); okA {
		if ib, okB := toSignedInt64(b); okB {
			return ia == ib
		}
		if ub, okB := toUnsignedUint64(b); okB {
			return ia >= 0 && uint64(ia) == ub
		}
	}
	if ua, okA := toUnsignedUint64(a); okA {
		if ub, okB := toUnsignedUint64(b); okB {
			return ua == ub
		}
		if ib, okB := toSignedInt64(b); okB {
			return ib >= 0 && ua == uint64(ib)
		}
	}
	if na, okA := toNumericFloat64(a); okA {
		if nb, okB := toNumericFloat64(b); okB {
			return f64Equal(na, nb)
		}
		return false
	}
	if ma, okA := a.(map[string]any); okA {
		mb, okB := b.(map[string]any)
		if !okB || len(ma) != len(mb) {
			return false
		}
		for k, elemA := range ma {
			elemB, exists := mb[k]
			if !exists || !devFieldValuesEqual(elemA, elemB) {
				return false
			}
		}
		return true
	}
	rva := reflect.ValueOf(a)
	rvb := reflect.ValueOf(b)
	if (rva.Kind() == reflect.Slice || rva.Kind() == reflect.Array) &&
		(rvb.Kind() == reflect.Slice || rvb.Kind() == reflect.Array) {
		if rva.Len() != rvb.Len() {
			return false
		}
		for i := range rva.Len() {
			if !devFieldValuesEqual(rva.Index(i).Interface(), rvb.Index(i).Interface()) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

func toSignedInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return i, true
	default:
		return 0, false
	}
}

func toUnsignedUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case uint:
		return uint64(n), true
	case uint8:
		return uint64(n), true
	case uint16:
		return uint64(n), true
	case uint32:
		return uint64(n), true
	case uint64:
		return n, true
	default:
		return 0, false
	}
}

func toNumericFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}
