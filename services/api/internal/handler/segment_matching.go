package handler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
func MatchActivitySegments(ctx context.Context, db *database.DB, activityID, userID string) error {
	return matchActivitySegments(ctx, db, activityID, userID, nil)
}

func matchActivitySegments(ctx context.Context, db *database.DB, activityID, userID string, segments *database.SegmentCollector) error {
	if settled, err := enrichment.SettleWithoutPositions(ctx, db, userID, activityID, "segments"); err != nil || settled {
		return err
	}
	if err := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "segments"); err != nil {
		return err
	}

	// The limit also covers the refresh of the segments.
	matchCtx, cancel := context.WithTimeout(ctx, segmentEffortTimeout)
	defer cancel()

	segmentIDs, err := replaceSegmentEfforts(matchCtx, db, database.SegmentMatchScope{ActivityID: activityID, UserID: userID}, nil)
	if err != nil {
		return err
	}
	if err := db.SegmentEffortsChanged(matchCtx, segments, segmentIDs...); err != nil {
		return err
	}
	return db.SetRuleSourcesUnavailable(matchCtx, userID, activityID, false, "segments")
}

// matchSegments computes the efforts of an activity without storing them: it
// loads what the match depends on, then the GPS stream, and finds the
// traversals of each candidate. It returns nil if the activity does not exist.
func matchSegments(ctx context.Context, db *database.DB, scope database.SegmentMatchScope) (*database.SegmentMatch, error) {
	// The basis comes before the points: points that change later raise the
	// revision it contains, and the result is discarded.
	basis, err := database.LoadSegmentMatchBasis(ctx, db.Pool, scope)
	if err != nil || basis == nil {
		return nil, err
	}
	match := &database.SegmentMatch{Basis: basis}
	if len(basis.Courses) == 0 && len(basis.Checkpoints) == 0 {
		slog.Debug("segment matching: no candidates", "activity_id", scope.ActivityID, "bucket", basis.BucketKey)
		return match, nil
	}

	// Load the effective GPS stream once: geometry and elapsed times are the file values, speed is the effective speed.
	gpsStream, _, err := db.GetEffectiveGPSStream(ctx, scope.ActivityID)
	if err != nil {
		return nil, fmt.Errorf("get GPS stream: %w", err)
	}
	if len(gpsStream) < 2 {
		slog.Debug("segment matching: GPS stream too short", "activity_id", scope.ActivityID, "points", len(gpsStream))
		return match, nil
	}

	source := effortSource{activityID: scope.ActivityID, userID: scope.UserID, activity: basis.Activity}
	if match.CheckpointEfforts, err = source.checkpointEfforts(gpsStream, basis.Checkpoints); err != nil {
		return nil, err
	}
	if len(gpsStream) < minSegmentMatchPoints || len(basis.Courses) == 0 {
		return match, nil
	}

	// Batch-load the endpoints and lengths of all candidates
	versionIDs := make([]string, 0, len(basis.Courses))
	for _, cand := range basis.Courses {
		versionIDs = append(versionIDs, cand.VersionID)
	}
	endpointMap, err := db.GetSegmentEndpointsBatch(ctx, versionIDs)
	if err != nil {
		return nil, fmt.Errorf("batch endpoint load: %w", err)
	}
	for _, cand := range basis.Courses {
		endpoints := endpointMap[cand.VersionID]
		switch {
		case endpoints == nil:
		case cand.SegmentType == database.SegmentTypeLap:
			match.Efforts = append(match.Efforts, source.lapEfforts(gpsStream, cand, endpoints)...)
		default:
			match.Efforts = append(match.Efforts, source.courseEfforts(gpsStream, cand, endpoints)...)
		}
	}
	source.identifyCourseEfforts(match.Efforts)
	return match, nil
}

// effortSource is the activity that efforts are taken from.
type effortSource struct {
	activityID, userID string
	activity           database.SegmentMatchActivity
}

func (a effortSource) checkpointEfforts(gpsStream []database.GPSStreamPoint, candidates []database.CheckpointCandidateSegment) ([]model.CheckpointMatchedEffort, error) {
	var efforts []model.CheckpointMatchedEffort
	samples := checkpointSamplesFromGPSStream(gpsStream)
	for _, cand := range candidates {
		attempts, err := database.MatchCheckpointSequenceV1(samples, cand.Controls)
		if err != nil {
			return nil, fmt.Errorf("match checkpoint segment %s: %w", cand.SegmentID, err)
		}
		for _, attempt := range attempts {
			effort := &model.SegmentEffort{
				SegmentID:        cand.SegmentID,
				SegmentVersionID: cand.VersionID,
				ActivityID:       a.activityID,
				UserID:           a.userID,
				StartedAt:        attempt.StartedAt,
				ElapsedTimeS:     attempt.ElapsedTimeS,
				IsReverse:        false,
				SportType:        a.activity.SportType,
				SubType:          a.activity.SubType,
				GearID:           a.activity.GearID,
				DistanceM:        attempt.DistanceM,
				ElevationGainM:   attempt.ElevationGainM,
				OccurrenceIndex:  attempt.OccurrenceIndex,
				OccurrenceHash:   &attempt.OccurrenceHash,
			}
			database.ApplyCandidateEligibilityToEffort(effort, cand.CandidateSegment)
			database.PrepareCheckpointSequenceV1EffortMetadata(effort, a.activity.SegmentMatchActivityContext)
			efforts = append(efforts, model.CheckpointMatchedEffort{Effort: effort, ControlHits: attempt.ControlHits})
		}
	}
	return efforts, nil
}

// lapEfforts finds the passes of the finish of a lap course instead of matching
// parts of the track.
func (a effortSource) lapEfforts(gpsStream []database.GPSStreamPoint, cand database.CandidateSegment, endpoints *database.SegmentEndpoints) []*model.SegmentEffort {
	ride := newFinishRide(gpsStream, endpoints.StartLat, endpoints.StartLng)
	laps := ride.laps(endpoints.LengthM)
	efforts := make([]*model.SegmentEffort, 0, len(laps))
	for _, lap := range laps {
		efforts = append(efforts, a.effort(cand, ride.points(lap), ride.elapsedSeconds(lap), false)) // laps have no direction
	}
	if len(laps) > 0 {
		slog.Info("lap segment matched", "activity_id", a.activityID, "segment_id", cand.SegmentID, "laps", len(laps))
	}
	return efforts
}

// courseEfforts finds the rides along a course, in both directions if it allows
// that.
func (a effortSource) courseEfforts(gpsStream []database.GPSStreamPoint, cand database.CandidateSegment, endpoints *database.SegmentEndpoints) []*model.SegmentEffort {
	var efforts []*model.SegmentEffort
	course := courseInMercator(cand.TrackWKB)
	if course == nil {
		return nil
	}
	for _, trav := range findTraversals(gpsStream, endpoints) {
		if trav.isReverse && shouldSkipReverseTraversal(cand) {
			continue
		}
		subTrack := gpsStream[trav.startIdx : trav.endIdx+1]
		if !isReasonableLength(subTrack, endpoints.LengthM) {
			continue
		}
		subLS := geo.LineStringFromLatLng(subTrack, func(p database.GPSStreamPoint) (float64, float64) {
			return p.Lat, p.Lng
		})
		hausdorffM := geo.HausdorffDistancePlanar(geo.LineStringToMercator(subLS), course)
		if hausdorffM > segmentMatchThresholdM {
			continue
		}
		elapsedS := elapsedSeconds(gpsStream, trav.startIdx, trav.endIdx)
		if elapsedS < minSegmentEffortTimeS {
			continue
		}
		effort := a.effort(cand, subTrack, elapsedS, trav.isReverse)
		efforts = append(efforts, effort)
		slog.Info("segment matched",
			"activity_id", a.activityID,
			"segment_id", cand.SegmentID,
			"hausdorff_m", hausdorffM,
			"elapsed_s", effort.ElapsedTimeS,
			"is_reverse", trav.isReverse)
	}
	return efforts
}

// courseInMercator returns the course of a segment in the projection that
// distances are compared in, or nil if it is no line.
func courseInMercator(trackWKB []byte) orb.LineString {
	if len(trackWKB) == 0 {
		return nil
	}
	geom, err := geo.UnmarshalWKB(trackWKB)
	if err != nil {
		return nil
	}
	line, ok := geom.(orb.LineString)
	if !ok {
		return nil
	}
	return geo.LineStringToMercator(line)
}

// identifyCourseEfforts gives each effort the identity that tells it from the
// others of the activity.
func (a effortSource) identifyCourseEfforts(efforts []*model.SegmentEffort) {
	occurrences := make(map[string]int)
	for _, effort := range efforts {
		base := database.BuildCourseGPSV1OccurrenceBase(
			effort.ActivityID,
			effort.SegmentID,
			effort.SegmentVersionID,
			effort.StartedAt,
			effort.IsReverse,
		)
		effort.OccurrenceIndex = occurrences[base]
		occurrences[base]++
		database.PrepareCourseGPSV1EffortMetadata(effort, a.activity.SegmentMatchActivityContext)
	}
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
		SportType:        a.activity.SportType,
		SubType:          a.activity.SubType,
		GearID:           a.activity.GearID,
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
// courseEfforts. Returns true when the version of the segment is not
// bidirectional and reverse-traversal efforts must be discarded. Extracted for
// testability — see TestShouldSkipReverseTraversal.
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
