package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const (
	segmentMatchThresholdM     = 30.0 // Hausdorff threshold for sub-track match
	endpointProximityM         = 40.0 // proximity to segment start/end
	subTrackLengthTolerancePct = 0.40 // ±40% length tolerance
	minSegmentEffortTimeS      = 5    // minimum effort duration
)

// MatchActivitySegments matches an activity against all segments visible to the user.
// Uses sub-track extraction: finds traversals through segments by detecting
// entry/exit points near segment start/end, then verifies with Hausdorff distance.
func MatchActivitySegments(ctx context.Context, db *database.DB, activityID, userID, sportType, subType string, gearID *string, activityDate time.Time) error {
	return matchActivitySegments(ctx, db, activityID, userID, sportType, subType, gearID, activityDate, nil)
}

func matchActivitySegments(ctx context.Context, db *database.DB, activityID, userID, sportType, subType string, gearID *string, activityDate time.Time, collector *segCollector) error {
	if err := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "segments"); err != nil {
		return err
	}
	slog.Info("segment matching started", "activity_id", activityID, "sport_type", sportType)

	matchCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	affectedSegmentIDs, affectedErr := db.GetAffectedSegmentIDs(matchCtx, activityID)
	if affectedErr != nil {
		return fmt.Errorf("read affected segments: %w", affectedErr)
	}

	allEfforts, checkpointMatches, matchedSegmentIDs, candidateSegmentIDs, matchCount, err := collectSegmentEfforts(matchCtx, db, activityID, userID, sportType, subType, gearID, activityDate)
	if err != nil {
		return fmt.Errorf("collect segment efforts: %w", err)
	}

	replacementSegmentIDs := make(map[string]struct{}, len(candidateSegmentIDs)+len(affectedSegmentIDs))
	for segID := range candidateSegmentIDs {
		replacementSegmentIDs[segID] = struct{}{}
	}
	for _, segID := range affectedSegmentIDs {
		replacementSegmentIDs[segID] = struct{}{}
	}
	for segID := range matchedSegmentIDs {
		replacementSegmentIDs[segID] = struct{}{}
	}
	segmentIDs := make([]string, 0, len(replacementSegmentIDs))
	for segID := range replacementSegmentIDs {
		segmentIDs = append(segmentIDs, segID)
	}
	slices.Sort(segmentIDs)
	if len(segmentIDs) > 0 {
		if _, err := db.SupersedeSegmentEffortsForActivitySegmentsWithCheckpoint(matchCtx, activityID, userID, segmentIDs, allEfforts, checkpointMatches, nil, nil, nil); err != nil {
			return fmt.Errorf("replace segment efforts: %w", err)
		}
	}

	var result error
	for _, segID := range segmentIDs {
		if collector != nil {
			collector.add(segID)
			continue
		}
		if err := db.UpdateSegmentEffortRanks(matchCtx, segID); err != nil {
			result = errors.Join(result, err)
		}
		if _, err := db.RebuildTargetObservationsFromSegmentEfforts(matchCtx, segID, 1000); err != nil {
			result = errors.Join(result, err)
		}
	}
	if result != nil {
		return result
	}
	slog.Info("segment matching complete", "activity_id", activityID, "matched", matchCount)
	return db.SetRuleSourcesUnavailable(matchCtx, userID, activityID, false, "segments")
}

// collectSegmentEfforts performs the read-only and in-memory phases of segment matching:
// spatial pre-filter, GPS stream load, endpoint batch-load, and traversal detection.
// It returns the computed efforts and matched segment IDs without writing to the database.
// This separation allows callers such as recomputeSegmentEffortsForActivity to wrap
// the subsequent INSERT inside an existing transaction.
// With onlySegmentIDs, only these segments are matched.
func collectSegmentEfforts(ctx context.Context, db *database.DB, activityID, userID, sportType, subType string, gearID *string, activityDate time.Time, onlySegmentIDs ...string) (allEfforts []*model.SegmentEffort, checkpointMatches []model.CheckpointMatchedEffort, matchedSegmentIDs map[string]struct{}, candidateSegmentIDs map[string]struct{}, matchCount int, err error) {
	matchedSegmentIDs = make(map[string]struct{})
	candidateSegmentIDs = make(map[string]struct{})

	activityContext, err := db.GetSegmentMatchActivityContext(ctx, activityID)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("get segment match activity context: %w", err)
	}
	bucketKey, ok := sport.ActivityTraitBucketKeyForActivityLegacyCandidate(sportType, subType, sport.ActivityModifierState{
		IsIndoor:   activityContext.IsIndoor,
		IsVirtual:  activityContext.IsVirtual,
		IsElectric: activityContext.IsElectric,
	})
	if !ok {
		slog.Debug("segment matching: no activity trait bucket", "activity_id", activityID, "sport_type", sportType, "sub_type", subType)
		return nil, nil, matchedSegmentIDs, candidateSegmentIDs, 0, nil
	}

	// 1. Spatial pre-filter: only segments within 50m of activity track
	candidates, err := db.GetSpatialCandidateSegments(ctx, activityID, userID, bucketKey, activityDate, onlySegmentIDs...)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("spatial pre-filter: %w", err)
	}
	checkpointCandidates, err := db.GetCheckpointCandidateSegments(ctx, activityID, userID, bucketKey, activityDate, onlySegmentIDs...)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("checkpoint candidate pre-filter: %w", err)
	}
	if len(candidates) == 0 && len(checkpointCandidates) == 0 {
		slog.Debug("segment matching: no spatial candidates", "activity_id", activityID)
		return nil, nil, matchedSegmentIDs, candidateSegmentIDs, 0, nil
	}
	for _, cand := range candidates {
		candidateSegmentIDs[cand.SegmentID] = struct{}{}
	}
	for _, cand := range checkpointCandidates {
		candidateSegmentIDs[cand.SegmentID] = struct{}{}
	}

	// 2. Load the effective GPS stream once: geometry and elapsed times are the file values, speed is the effective speed.
	gpsStream, _, err := db.GetEffectiveGPSStream(ctx, activityID)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("get GPS stream: %w", err)
	}
	if len(gpsStream) < 2 {
		slog.Debug("segment matching: GPS stream too short", "activity_id", activityID, "points", len(gpsStream))
		return nil, nil, matchedSegmentIDs, candidateSegmentIDs, 0, nil
	}

	checkpointSamples := checkpointSamplesFromGPSStream(gpsStream)
	for _, cand := range checkpointCandidates {
		attempts, err := database.MatchCheckpointSequenceV1(checkpointSamples, cand.Controls)
		if err != nil {
			return nil, nil, nil, nil, 0, fmt.Errorf("match checkpoint segment %s: %w", cand.SegmentID, err)
		}
		for _, attempt := range attempts {
			effort := &model.SegmentEffort{
				SegmentID:        cand.SegmentID,
				SegmentVersionID: cand.VersionID,
				ActivityID:       activityID,
				UserID:           userID,
				StartedAt:        attempt.StartedAt,
				ElapsedTimeS:     attempt.ElapsedTimeS,
				IsReverse:        false,
				SportType:        sportType,
				SubType:          subType,
				GearID:           gearID,
				DistanceM:        attempt.DistanceM,
				ElevationGainM:   attempt.ElevationGainM,
				OccurrenceIndex:  attempt.OccurrenceIndex,
				OccurrenceHash:   &attempt.OccurrenceHash,
			}
			database.ApplyCandidateEligibilityToEffort(effort, cand.CandidateSegment)
			database.PrepareCheckpointSequenceV1EffortMetadata(effort, activityContext)
			checkpointMatches = append(checkpointMatches, model.CheckpointMatchedEffort{Effort: effort, ControlHits: attempt.ControlHits})
			matchedSegmentIDs[cand.SegmentID] = struct{}{}
			matchCount++
		}
	}

	if len(gpsStream) < 5 || len(candidates) == 0 {
		return allEfforts, checkpointMatches, matchedSegmentIDs, candidateSegmentIDs, matchCount, nil
	}

	// 3. Batch-load endpoints for all non-lap candidates
	var nonLapVersionIDs []string
	for _, cand := range candidates {
		if cand.SegmentType != "lap" {
			nonLapVersionIDs = append(nonLapVersionIDs, cand.VersionID)
		}
	}
	endpointMap, err := db.GetSegmentEndpointsBatch(ctx, nonLapVersionIDs)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("batch endpoint load: %w", err)
	}

	for _, cand := range candidates {
		// Lap segments: use crossing detection instead of sub-track matching
		if cand.SegmentType == "lap" {
			lapEfforts, count := matchLapSegment(activityID, userID, sportType, subType, gearID, &cand, gpsStream)
			allEfforts = append(allEfforts, lapEfforts...)
			matchCount += count
			if count > 0 {
				matchedSegmentIDs[cand.SegmentID] = struct{}{}
			}
			continue
		}

		// Look up endpoints from batch result
		endpoints := endpointMap[cand.VersionID]
		if endpoints == nil {
			continue
		}

		// 4. Find traversals (forward and reverse)
		traversals := findTraversals(gpsStream, endpoints)
		if shouldSkipReverseTraversal(cand) {
			// Segment is not bidirectional: filter out reverse traversals.
			// Forward traversals remain eligible. §4.2 Item 10.
			filtered := traversals[:0]
			for _, t := range traversals {
				if !t.isReverse {
					filtered = append(filtered, t)
				}
			}
			traversals = filtered
		}
		if len(traversals) == 0 {
			continue
		}

		// Parse segment track from WKB for in-memory Hausdorff
		var segLSMerc orb.LineString
		if len(cand.TrackWKB) > 0 {
			segGeom, wkbErr := geo.UnmarshalWKB(cand.TrackWKB)
			if wkbErr == nil {
				if ls, ok := segGeom.(orb.LineString); ok {
					segLSMerc = geo.LineStringToMercator(ls)
				}
			}
		}

		for _, trav := range traversals {
			subTrack := gpsStream[trav.startIdx : trav.endIdx+1]

			// 5. Length validation
			if !isReasonableLength(subTrack, endpoints.LengthM) {
				continue
			}

			// 6. In-memory Hausdorff distance (Mercator projection)
			// TrackWKB is always present since Task 18; skip if somehow nil.
			if segLSMerc == nil {
				continue
			}
			subLS := geo.LineStringFromLatLng(subTrack, func(p database.GPSStreamPoint) (float64, float64) {
				return p.Lat, p.Lng
			})
			subLSMerc := geo.LineStringToMercator(subLS)
			hausdorffM := geo.HausdorffDistancePlanar(subLSMerc, segLSMerc)

			if hausdorffM > segmentMatchThresholdM {
				continue
			}

			// 7. Compute elapsed time
			startTime := subTrack[0].Time
			endTime := subTrack[len(subTrack)-1].Time
			elapsedS := int(endTime.Sub(startTime).Seconds())
			if elapsedS < minSegmentEffortTimeS {
				continue
			}

			// 8+9. In-memory metrics from GPS stream (no DB round-trip).
			avgSpeed, avgHR, avgPower, elevGain := computeEffortMetrics(gpsStream, trav.startIdx, trav.endIdx)

			// 9. Compute distance for this effort.
			distM := estimateSubTrackLength(subTrack)
			var distPtr *float64
			if distM > 0 {
				distPtr = &distM
			}

			effort := &model.SegmentEffort{
				SegmentID:        cand.SegmentID,
				SegmentVersionID: cand.VersionID,
				ActivityID:       activityID,
				UserID:           userID,
				StartedAt:        startTime,
				ElapsedTimeS:     elapsedS,
				IsReverse:        trav.isReverse,
				SportType:        sportType,
				SubType:          subType,
				GearID:           gearID,
				AvgSpeedMs:       avgSpeed,
				AvgHeartRate:     avgHR,
				AvgPowerW:        avgPower,
				DistanceM:        distPtr,
				ElevationGainM:   elevGain,
			}
			database.ApplyCandidateEligibilityToEffort(effort, cand)

			allEfforts = append(allEfforts, effort)
			matchedSegmentIDs[cand.SegmentID] = struct{}{}
			matchCount++
			slog.Info("segment matched",
				"activity_id", activityID,
				"segment_id", cand.SegmentID,
				"hausdorff_m", hausdorffM,
				"elapsed_s", elapsedS,
				"is_reverse", trav.isReverse)
		}
	}

	occurrenceCounters := make(map[string]int)
	for _, effort := range allEfforts {
		occurrenceBase := database.BuildCourseGPSV1OccurrenceBase(
			effort.ActivityID,
			effort.SegmentID,
			effort.SegmentVersionID,
			effort.StartedAt,
			effort.IsReverse,
		)
		effort.OccurrenceIndex = occurrenceCounters[occurrenceBase]
		occurrenceCounters[occurrenceBase]++
		database.PrepareCourseGPSV1EffortMetadata(effort, activityContext)
	}

	return allEfforts, checkpointMatches, matchedSegmentIDs, candidateSegmentIDs, matchCount, nil
}

// traversal represents a detected pass through a segment.
type traversal struct {
	startIdx  int
	endIdx    int
	isReverse bool
}

// findTraversals finds all traversals through a segment by detecting entry/exit
// points near the segment's start and end coordinates.
func findTraversals(stream []database.GPSStreamPoint, ep *database.SegmentEndpoints) []traversal {
	// Find all stream indices near segment start and end
	nearStart := findProximityIndices(stream, ep.StartLat, ep.StartLng, endpointProximityM)
	nearEnd := findProximityIndices(stream, ep.EndLat, ep.EndLng, endpointProximityM)

	if len(nearStart) == 0 || len(nearEnd) == 0 {
		return nil
	}

	// Cluster consecutive indices
	startClusters := clusterConsecutive(nearStart, 5)
	endClusters := clusterConsecutive(nearEnd, 5)

	result := make([]traversal, 0, 4)

	// Forward traversals: enter near start, exit near end.
	// Use the cluster point nearest to the actual segment endpoint so the sub-track
	// starts/ends as close as possible to the segment geometry, minimising Hausdorff error.
	for _, sc := range startClusters {
		entryIdx := nearestInCluster(stream, sc, ep.StartLat, ep.StartLng)
		for _, ec := range endClusters {
			exitIdx := nearestInCluster(stream, ec, ep.EndLat, ep.EndLng)
			if exitIdx > entryIdx && (exitIdx-entryIdx) >= 3 {
				result = append(result, traversal{
					startIdx:  entryIdx,
					endIdx:    exitIdx,
					isReverse: false,
				})
				break // only first matching end cluster per start
			}
		}
	}

	// Reverse traversals: enter near end, exit near start.
	for _, ec := range endClusters {
		entryIdx := nearestInCluster(stream, ec, ep.EndLat, ep.EndLng)
		for _, sc := range startClusters {
			exitIdx := nearestInCluster(stream, sc, ep.StartLat, ep.StartLng)
			if exitIdx > entryIdx && (exitIdx-entryIdx) >= 3 {
				result = append(result, traversal{
					startIdx:  entryIdx,
					endIdx:    exitIdx,
					isReverse: true,
				})
				break
			}
		}
	}

	return result
}

// shouldSkipReverseTraversal is a pure-function gate used by
// collectSegmentEfforts. Returns true when the segment is not bidirectional and
// reverse-traversal efforts must be discarded. Extracted for testability — see
// TestShouldSkipReverseTraversal. Spec §4.2 Item 10.
func shouldSkipReverseTraversal(seg database.CandidateSegment) bool {
	return !seg.Bidirectional
}

// nearestInCluster returns the stream index within cluster that is closest to (lat, lng).
func nearestInCluster(stream []database.GPSStreamPoint, cluster []int, lat, lng float64) int {
	best := cluster[0]
	bestDist := geo.DistanceHaversine(stream[cluster[0]].Lat, stream[cluster[0]].Lng, lat, lng)
	for _, idx := range cluster[1:] {
		d := geo.DistanceHaversine(stream[idx].Lat, stream[idx].Lng, lat, lng)
		if d < bestDist {
			best = idx
			bestDist = d
		}
	}
	return best
}

// findProximityIndices returns all stream indices where the point is within
// thresholdM meters of the target coordinate.
func findProximityIndices(stream []database.GPSStreamPoint, lat, lng, thresholdM float64) []int {
	result := make([]int, 0, len(stream)/10+1)
	for i, p := range stream {
		if geo.DistanceHaversine(p.Lat, p.Lng, lat, lng) <= thresholdM {
			result = append(result, i)
		}
	}
	return result
}

// clusterConsecutive groups consecutive indices with a maximum gap.
func clusterConsecutive(indices []int, maxGap int) [][]int {
	if len(indices) == 0 {
		return nil
	}

	clusters := make([][]int, 0, 8)
	current := []int{indices[0]}
	for i := 1; i < len(indices); i++ {
		if indices[i]-indices[i-1] <= maxGap {
			current = append(current, indices[i])
		} else {
			clusters = append(clusters, current)
			current = []int{indices[i]}
		}
	}
	clusters = append(clusters, current)
	return clusters
}

// isReasonableLength checks if a sub-track's estimated length is within tolerance
// of the segment's known length.
func isReasonableLength(subTrack []database.GPSStreamPoint, segmentLengthM float64) bool {
	if segmentLengthM <= 0 {
		return true // unknown segment length, skip check
	}

	subTrackLength := estimateSubTrackLength(subTrack)
	minLen := segmentLengthM * (1.0 - subTrackLengthTolerancePct)
	maxLen := segmentLengthM * (1.0 + subTrackLengthTolerancePct)
	return subTrackLength >= minLen && subTrackLength <= maxLen
}

// estimateSubTrackLength computes the total haversine distance of a sub-track.
func estimateSubTrackLength(stream []database.GPSStreamPoint) float64 {
	if len(stream) < 2 {
		return 0
	}
	ls := geo.LineStringFromLatLng(stream, func(p database.GPSStreamPoint) (float64, float64) {
		return p.Lat, p.Lng
	})
	return geo.Length(ls)
}

func checkpointSamplesFromGPSStream(stream []database.GPSStreamPoint) []database.CheckpointActivitySample {
	samples := make([]database.CheckpointActivitySample, 0, len(stream))
	var cumulativeDistance float64
	var cumulativeAscent float64
	for i, point := range stream {
		if i > 0 {
			prev := stream[i-1]
			cumulativeDistance += databaseCheckpointDistanceM(prev.Lat, prev.Lng, point.Lat, point.Lng)
			if prev.AltitudeM != nil && point.AltitudeM != nil && *point.AltitudeM > *prev.AltitudeM {
				cumulativeAscent += *point.AltitudeM - *prev.AltitudeM
			}
		}
		distance := cumulativeDistance
		ascent := cumulativeAscent
		samples = append(samples, database.CheckpointActivitySample{
			Index:     i,
			Time:      point.Time,
			Lat:       point.Lat,
			Lng:       point.Lng,
			DistanceM: &distance,
			AscentM:   &ascent,
		})
	}
	return samples
}

func databaseCheckpointDistanceM(lat1, lng1, lat2, lng2 float64) float64 {
	return geo.DistanceHaversine(lat1, lng1, lat2, lng2)
}

const lapFinishProximityM = 30.0
const lapMinGapM = 100.0 // minimum GPS distance between two crossings

// matchLapSegment detects each individual lap traversal for a closed-loop segment.
// It finds all GPS points within lapFinishProximityM of the finish_point stored in
// segment_type_meta, groups them into crossing events separated by lapMinGapM,
// and creates one segment_effort per crossing pair.
func matchLapSegment(
	activityID, userID, sportType, subType string,
	gearID *string,
	cand *database.CandidateSegment,
	gpsStream []database.GPSStreamPoint,
) ([]*model.SegmentEffort, int) {
	// Extract finish_point from segment_type_meta
	finishLat, finishLng, ok := extractFinishPoint(cand.TypeMeta)
	if !ok {
		slog.Warn("lap segment missing finish_point in type_meta", "segment_id", cand.SegmentID)
		return nil, 0
	}

	// Find all indices near finish point
	nearFinish := findProximityIndices(gpsStream, finishLat, finishLng, lapFinishProximityM)
	if len(nearFinish) < 2 {
		return nil, 0
	}

	// Group into crossing events (separated by at least lapMinGapM of GPS distance)
	crossings := groupLapCrossings(gpsStream, nearFinish, lapMinGapM)
	if len(crossings) < 2 {
		return nil, 0
	}

	var efforts []*model.SegmentEffort
	for i := 1; i < len(crossings); i++ {
		startIdx := crossings[i-1]
		endIdx := crossings[i]
		subTrack := gpsStream[startIdx : endIdx+1]

		startTime := subTrack[0].Time
		endTime := subTrack[len(subTrack)-1].Time
		elapsedS := int(endTime.Sub(startTime).Seconds())
		if elapsedS < minSegmentEffortTimeS {
			continue
		}

		// In-memory metrics from GPS stream (no DB round-trip).
		avgSpeed, avgHR, avgPower, elevGain := computeEffortMetrics(gpsStream, startIdx, endIdx)

		// Compute distance for this lap effort.
		distM := estimateSubTrackLength(subTrack)
		var distPtr *float64
		if distM > 0 {
			distPtr = &distM
		}

		effort := &model.SegmentEffort{
			SegmentID:        cand.SegmentID,
			SegmentVersionID: cand.VersionID,
			ActivityID:       activityID,
			UserID:           userID,
			StartedAt:        startTime,
			ElapsedTimeS:     elapsedS,
			IsReverse:        false, // laps have no direction concept
			SportType:        sportType,
			SubType:          subType,
			GearID:           gearID,
			AvgSpeedMs:       avgSpeed,
			AvgHeartRate:     avgHR,
			AvgPowerW:        avgPower,
			DistanceM:        distPtr,
			ElevationGainM:   elevGain,
		}
		database.ApplyCandidateEligibilityToEffort(effort, *cand)
		efforts = append(efforts, effort)
	}

	count := len(efforts)
	if count > 0 {
		slog.Info("lap segment matched", "activity_id", activityID,
			"segment_id", cand.SegmentID, "laps", count)
	}
	return efforts, count
}

// extractFinishPoint reads finish_lat and finish_lng from segment_type_meta.
func extractFinishPoint(meta map[string]any) (lat, lng float64, ok bool) {
	if meta == nil {
		return 0, 0, false
	}
	latV, hasLat := meta["finish_lat"]
	lngV, hasLng := meta["finish_lng"]
	if !hasLat || !hasLng {
		return 0, 0, false
	}
	lat, ok1 := latV.(float64)
	lng, ok2 := lngV.(float64)
	return lat, lng, ok1 && ok2
}

func gpsPointPower(p *database.GPSStreamPoint) (time.Time, *int) { return p.Time, p.PowerW }

// computeEffortMetrics computes average speed, heart rate, power and total
// elevation gain from the GPS stream slice [startIdx, endIdx] (inclusive).
// Returns nil pointers for metrics that have no data points.
func computeEffortMetrics(stream []database.GPSStreamPoint, startIdx, endIdx int) (avgSpeed, avgHR, avgPower, elevGain *float64) {
	sub := stream[startIdx : endIdx+1]
	if len(sub) == 0 {
		return
	}

	var sumSpeed float64
	var speedCount int
	var sumHR float64
	var hrCount int

	for _, p := range sub {
		if p.SpeedMs != nil {
			sumSpeed += *p.SpeedMs
			speedCount++
		}
		if p.HeartRate != nil {
			sumHR += float64(*p.HeartRate)
			hrCount++
		}
	}

	if speedCount > 0 {
		v := sumSpeed / float64(speedCount)
		avgSpeed = &v
	}
	if hrCount > 0 {
		v := sumHR / float64(hrCount)
		avgHR = &v
	}
	if v, ok := activityutil.MeanPower(sub, gpsPointPower); ok {
		avgPower = &v
	}

	// Elevation gain: sum of positive altitude differences
	var gain float64
	var hasGain bool
	var prevAlt *float64
	for _, p := range sub {
		if p.AltitudeM != nil {
			if prevAlt != nil {
				diff := *p.AltitudeM - *prevAlt
				if diff > 0 {
					gain += diff
					hasGain = true
				}
			}
			prevAlt = p.AltitudeM
		}
	}
	if hasGain {
		elevGain = &gain
	}

	return
}

// computeAscentDescentFromStream computes total ascent and descent from
// the GPS stream slice [startIdx, endIdx] (inclusive) using altitude data.
func computeAscentDescentFromStream(stream []database.GPSStreamPoint, startIdx, endIdx int) (ascent, descent float64) {
	sub := stream[startIdx : endIdx+1]
	var prevAlt *float64
	for _, p := range sub {
		if p.AltitudeM != nil {
			if prevAlt != nil {
				diff := *p.AltitudeM - *prevAlt
				if diff > 0 {
					ascent += diff
				} else {
					descent -= diff
				}
			}
			prevAlt = p.AltitudeM
		}
	}
	return
}

// groupLapCrossings takes all indices near the finish point and returns
// one representative index per crossing event, separated by minGapM of travel.
func groupLapCrossings(stream []database.GPSStreamPoint, indices []int, minGapM float64) []int {
	if len(indices) == 0 {
		return nil
	}
	var crossings []int
	crossings = append(crossings, indices[0])

	for _, idx := range indices[1:] {
		last := crossings[len(crossings)-1]
		dist := estimateSubTrackLength(stream[last : idx+1])
		if dist >= minGapM {
			crossings = append(crossings, idx)
		}
	}
	return crossings
}
