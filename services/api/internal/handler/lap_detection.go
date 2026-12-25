package handler

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	lapGridCellSizeM      = 25.0  // spatial hash grid cell size
	lapMinDistanceM       = 100.0 // minimum lap distance
	lapMinTimeS           = 20    // minimum lap time
	lapMedianTolerance    = 0.50  // ±50% of median distance
	lapMinLaps            = 2     // minimum number of laps for detection
	lapHotspotRadiusCells = 1     // 3x3 neighborhood (center ± 1)
)

// gridCell is a spatial hash grid cell key.
type gridCell struct {
	x, y int
}

// lapBoundary marks a passage through the hotspot area.
type lapBoundary struct {
	firstIdx int // first stream index in this passage
	lastIdx  int // last stream index in this passage
}

// DetectAndStoreLaps replaces the activity's detected laps with the result of
// DetectLaps on the effective GPS stream (windowed for derived activities).
// It is a no-op when the user disabled lap detection: existing rows are kept.
// Without GPS there are no laps, whatever the setting.
func DetectAndStoreLaps(ctx context.Context, db *database.DB, activityID, userID string) error {
	if settled, err := enrichment.SettleWithoutPositions(ctx, db, userID, activityID, "laps"); err != nil || settled {
		return err
	}
	if err := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "laps"); err != nil {
		return err
	}
	enabled, err := db.LapDetectionEnabled(ctx, userID)
	if err != nil || !enabled {
		return err
	}
	gpsStream, _, err := db.GetEffectiveGPSStream(ctx, activityID)
	if err != nil {
		return fmt.Errorf("load effective gps stream: %w", err)
	}
	laps := DetectLaps(activityID, gpsStream)
	if err := db.ReplaceDetectedLaps(ctx, userID, activityID, laps); err != nil {
		return err
	}
	return db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "laps")
}

// DetectLaps automatically detects laps/rounds within an activity's GPS stream.
// Algorithm:
//  1. Build spatial hash grid (25m cells)
//  2. Find most-visited cell (= likely start/finish area)
//  3. Cluster passages through the hotspot (3x3 neighborhood)
//  4. Extract laps between consecutive passages
//  5. Validate: min 2 laps, min distance, min time, similar lengths
func DetectLaps(activityID string, gpsStream []database.GPSStreamPoint) []model.DetectedLap {
	if len(gpsStream) < 20 {
		return nil
	}

	// 1. Build spatial hash grid
	grid := buildSpatialGrid(gpsStream)
	if len(grid) == 0 {
		return nil
	}

	// 2. Find most-visited cell
	hotspot := findMostVisitedCell(grid)
	if grid[hotspot] < 3 {
		// Need at least 3 visits (2 laps = enter, leave, enter again)
		return nil
	}

	// 3. Find passages through hotspot (3x3 neighborhood)
	boundaries := extractLapBoundaries(gpsStream, hotspot)
	if len(boundaries) < lapMinLaps+1 {
		// Need at least 3 passages for 2 laps
		return nil
	}

	// 4. Extract laps between consecutive passages
	type rawLap struct {
		startIdx int
		endIdx   int
	}
	var rawLaps []rawLap
	for i := 0; i < len(boundaries)-1; i++ {
		startIdx := boundaries[i].lastIdx + 1
		endIdx := boundaries[i+1].firstIdx - 1
		if endIdx > startIdx+2 {
			rawLaps = append(rawLaps, rawLap{startIdx: startIdx, endIdx: endIdx})
		}
	}

	if len(rawLaps) < lapMinLaps {
		return nil
	}

	// 5. Compute distances and validate
	distances := make([]float64, len(rawLaps))
	for i, rl := range rawLaps {
		distances[i] = estimateSubTrackLength(gpsStream[rl.startIdx : rl.endIdx+1])
	}

	// Filter by minimum distance and time
	var validLaps []rawLap
	var validDistances []float64
	for i, rl := range rawLaps {
		elapsed := gpsStream[rl.endIdx].Time.Sub(gpsStream[rl.startIdx].Time).Seconds()
		if distances[i] >= lapMinDistanceM && elapsed >= float64(lapMinTimeS) {
			validLaps = append(validLaps, rl)
			validDistances = append(validDistances, distances[i])
		}
	}

	if len(validLaps) < lapMinLaps {
		return nil
	}

	// Filter by median distance tolerance
	medianDist := median(validDistances)
	minDist := medianDist * (1.0 - lapMedianTolerance)
	maxDist := medianDist * (1.0 + lapMedianTolerance)

	var filteredLaps []rawLap
	for i, rl := range validLaps {
		if validDistances[i] >= minDist && validDistances[i] <= maxDist {
			filteredLaps = append(filteredLaps, rl)
		}
	}

	if len(filteredLaps) < lapMinLaps {
		return nil
	}

	// 6. Build result with metrics
	laps := make([]model.DetectedLap, 0, len(filteredLaps))
	for i, rl := range filteredLaps {
		sub := gpsStream[rl.startIdx : rl.endIdx+1]
		startTime := sub[0].Time
		endTime := sub[len(sub)-1].Time
		elapsedS := int(endTime.Sub(startTime).Seconds())
		dist := estimateSubTrackLength(sub)

		lap := model.DetectedLap{
			ActivityID:   activityID,
			LapNumber:    i + 1,
			StartTime:    startTime,
			EndTime:      endTime,
			ElapsedTimeS: elapsedS,
			DistanceM:    &dist,
			StartLat:     &sub[0].Lat,
			StartLng:     &sub[0].Lng,
		}

		if dist > 0 && elapsedS > 0 {
			avgSpeed := dist / float64(elapsedS)
			lap.AvgSpeedMs = &avgSpeed
		}

		// In-memory metrics from GPS stream (no DB round-trip).
		_, avgHR, avgPower, _ := computeEffortMetrics(gpsStream, rl.startIdx, rl.endIdx)
		lap.AvgHeartRate = avgHR
		lap.AvgPowerW = avgPower

		// Ascent/descent from GPS stream altitude data (no DB round-trip).
		ascent, descent := computeAscentDescentFromStream(gpsStream, rl.startIdx, rl.endIdx)
		if ascent > 0 {
			lap.TotalAscentM = &ascent
		}
		if descent > 0 {
			lap.TotalDescentM = &descent
		}

		laps = append(laps, lap)
	}

	return laps
}

// buildSpatialGrid assigns each GPS point to a grid cell and counts visits.
func buildSpatialGrid(stream []database.GPSStreamPoint) map[gridCell]int {
	if len(stream) == 0 {
		return nil
	}

	// Use first point as reference for meter-based grid
	refLat := stream[0].Lat
	refLng := stream[0].Lng
	cosLat := math.Cos(refLat * math.Pi / 180.0)

	grid := make(map[gridCell]int)
	prevCell := gridCell{math.MinInt32, math.MinInt32}

	for _, p := range stream {
		// Convert lat/lng to approximate meters from reference
		dy := (p.Lat - refLat) * geo.MetersPerDegreeLat
		dx := (p.Lng - refLng) * geo.MetersPerDegreeLat * cosLat

		cell := gridCell{
			x: int(math.Floor(dx / lapGridCellSizeM)),
			y: int(math.Floor(dy / lapGridCellSizeM)),
		}

		// Only count when entering a new cell (avoid counting slow movement in one cell)
		if cell != prevCell {
			grid[cell]++
			prevCell = cell
		}
	}

	return grid
}

// findMostVisitedCell returns the grid cell with the highest visit count.
func findMostVisitedCell(grid map[gridCell]int) gridCell {
	var best gridCell
	bestCount := 0
	for cell, count := range grid {
		if count > bestCount {
			bestCount = count
			best = cell
		}
	}
	return best
}

// extractLapBoundaries finds passages through the hotspot (3x3 neighborhood).
// Each passage is a contiguous group of stream indices within the hotspot.
func extractLapBoundaries(stream []database.GPSStreamPoint, hotspot gridCell) []lapBoundary {
	if len(stream) == 0 {
		return nil
	}

	refLat := stream[0].Lat
	refLng := stream[0].Lng
	cosLat := math.Cos(refLat * math.Pi / 180.0)

	// Find all indices within hotspot neighborhood
	var inHotspot []int
	for i, p := range stream {
		dy := (p.Lat - refLat) * geo.MetersPerDegreeLat
		dx := (p.Lng - refLng) * geo.MetersPerDegreeLat * cosLat
		cell := gridCell{
			x: int(math.Floor(dx / lapGridCellSizeM)),
			y: int(math.Floor(dy / lapGridCellSizeM)),
		}

		if abs(cell.x-hotspot.x) <= lapHotspotRadiusCells &&
			abs(cell.y-hotspot.y) <= lapHotspotRadiusCells {
			inHotspot = append(inHotspot, i)
		}
	}

	if len(inHotspot) == 0 {
		return nil
	}

	// Cluster consecutive indices (gap > 3 points = separate passage)
	var boundaries []lapBoundary
	first := inHotspot[0]
	last := inHotspot[0]
	for i := 1; i < len(inHotspot); i++ {
		if inHotspot[i]-last > 3 {
			boundaries = append(boundaries, lapBoundary{firstIdx: first, lastIdx: last})
			first = inHotspot[i]
		}
		last = inHotspot[i]
	}
	boundaries = append(boundaries, lapBoundary{firstIdx: first, lastIdx: last})

	return boundaries
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[mid-1] + sorted[mid]) / 2
	}
	return sorted[mid]
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
