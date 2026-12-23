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
	minSegmentMatchPoints      = 5    // minimum number of GPS points of an activity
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

	activityContext, bucketKey, ok, err := segmentMatchBucket(ctx, db, activityID, sportType, subType)
	if err != nil {
		return nil, nil, nil, nil, 0, err
	}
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

	if len(gpsStream) < minSegmentMatchPoints || len(candidates) == 0 {
		return allEfforts, checkpointMatches, matchedSegmentIDs, candidateSegmentIDs, matchCount, nil
	}

	// 3. Batch-load the endpoints and lengths of all candidates
	versionIDs := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		versionIDs = append(versionIDs, cand.VersionID)
	}
	endpointMap, err := db.GetSegmentEndpointsBatch(ctx, versionIDs)
	if err != nil {
		return nil, nil, nil, nil, 0, fmt.Errorf("batch endpoint load: %w", err)
	}

	source := effortSource{activityID: activityID, userID: userID, sportType: sportType, subType: subType, gearID: gearID}

	for _, cand := range candidates {
		// Look up endpoints from batch result
		endpoints := endpointMap[cand.VersionID]
		if endpoints == nil {
			continue
		}

		// Lap courses: passes of the finish instead of sub-track matching
		if cand.SegmentType == database.SegmentTypeLap {
			ride := newFinishRide(gpsStream, endpoints.StartLat, endpoints.StartLng)
			laps := ride.laps(endpoints.LengthM)
			for _, lap := range laps {
				allEfforts = append(allEfforts, source.effort(cand, ride.points(lap), ride.elapsedSeconds(lap), false)) // laps have no direction
			}
			if len(laps) > 0 {
				matchCount += len(laps)
				matchedSegmentIDs[cand.SegmentID] = struct{}{}
				slog.Info("lap segment matched", "activity_id", activityID, "segment_id", cand.SegmentID, "laps", len(laps))
			}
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

			// 7. Elapsed time
			elapsedS := elapsedSeconds(gpsStream, trav.startIdx, trav.endIdx)
			if elapsedS < minSegmentEffortTimeS {
				continue
			}

			// 8. In-memory metrics from GPS stream (no DB round-trip).
			effort := source.effort(cand, gpsStream[trav.startIdx:trav.endIdx+1], elapsedS, trav.isReverse)
			allEfforts = append(allEfforts, effort)
			matchedSegmentIDs[cand.SegmentID] = struct{}{}
			matchCount++
			slog.Info("segment matched",
				"activity_id", activityID,
				"segment_id", cand.SegmentID,
				"hausdorff_m", hausdorffM,
				"elapsed_s", effort.ElapsedTimeS,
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

// segmentMatchBucket returns the trait bucket that decides which segments take
// an activity. It is false for an activity that no segment takes.
func segmentMatchBucket(ctx context.Context, db *database.DB, activityID, sportType, subType string) (database.SegmentMatchActivityContext, string, bool, error) {
	activityContext, err := db.GetSegmentMatchActivityContext(ctx, activityID)
	if err != nil {
		return activityContext, "", false, fmt.Errorf("get segment match activity context: %w", err)
	}
	bucketKey, ok := sport.ActivityTraitBucketKeyForActivityLegacyCandidate(sportType, subType, sport.ActivityModifierState{
		IsIndoor:   activityContext.IsIndoor,
		IsVirtual:  activityContext.IsVirtual,
		IsElectric: activityContext.IsElectric,
	})
	return activityContext, bucketKey, ok, nil
}

// effortSource is the activity that efforts are taken from.
type effortSource struct {
	activityID, userID string
	sportType, subType string
	gearID             *string
}

// effort is a ride over a segment, from the first to the last of its points.
func (a effortSource) effort(cand database.CandidateSegment, ride []database.GPSStreamPoint, elapsedS int, isReverse bool) *model.SegmentEffort {
	avgSpeed, avgHR, avgPower, elevGain := computeEffortMetrics(ride, 0, len(ride)-1)
	var distance *float64
	if distM := estimateSubTrackLength(ride); distM > 0 {
		distance = &distM
	}
	effort := &model.SegmentEffort{
		SegmentID:        cand.SegmentID,
		SegmentVersionID: cand.VersionID,
		ActivityID:       a.activityID,
		UserID:           a.userID,
		StartedAt:        ride[0].Time,
		ElapsedTimeS:     elapsedS,
		IsReverse:        isReverse,
		SportType:        a.sportType,
		SubType:          a.subType,
		GearID:           a.gearID,
		AvgSpeedMs:       avgSpeed,
		AvgHeartRate:     avgHR,
		AvgPowerW:        avgPower,
		DistanceM:        distance,
		ElevationGainM:   elevGain,
	}
	database.ApplyCandidateEligibilityToEffort(effort, cand)
	return effort
}

func elapsedSeconds(stream []database.GPSStreamPoint, startIdx, endIdx int) int {
	return int(stream[endIdx].Time.Sub(stream[startIdx].Time).Seconds())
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

	minLen, maxLen := reasonableLengths(segmentLengthM)
	subTrackLength := estimateSubTrackLength(subTrack)
	return subTrackLength >= minLen && subTrackLength <= maxLen
}

// reasonableLengths returns the shortest and longest ride that counts for a segment of the length.
func reasonableLengths(segmentLengthM float64) (minM, maxM float64) {
	return segmentLengthM * (1 - subTrackLengthTolerancePct), segmentLengthM * (1 + subTrackLengthTolerancePct)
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
