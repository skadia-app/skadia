package graph

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"time"
)

// WriteLandmarkSectionsForSet writes one landmark distance set + metadata into each tile.
// Per-Set-Strategie: each set is written separately.
// When writing Set B, Set A's data is carried over from cold sections
// (Serialize overwrites the entire file).
//
// A tile that cannot be loaded, rewritten or whose earlier sets cannot be
// carried over does not stop the other tiles. The function then returns an
// error naming how many tiles failed and the first failure: the landmark data
// of such a tile is missing or incomplete, so the caller must not take the
// preprocessing as complete.
func WriteLandmarkSectionsForSet(
	tileDir string,
	tiles []TileScanResult,
	meta *LandmarkMetaData,
	sectionID uint16,
	tileDistArrays map[uint32][]float32,
) error {
	isFirstSet := sectionID == SectionLandmarkDistA
	written, attempted, failed := 0, 0, 0
	var firstErr error

	for _, tile := range tiles {
		dists, ok := tileDistArrays[tile.TileID]
		if !ok {
			continue
		}
		attempted++

		tilePath := TileFilePath(tileDir, tile.TileID)
		wrote, err := writeLandmarkTile(tilePath, tile.TileID, meta, sectionID, isFirstSet, dists)
		if wrote {
			written++
		}
		if err != nil {
			slog.Warn("landmark write failed", "tile", tile.TileID, "section", sectionID, "error", err)
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("tile %d: %w", tile.TileID, err)
			}
			continue
		}

		if written%100 == 0 {
			slog.Info("landmark sections progress", "section", sectionID,
				"written", written, "total", len(tiles))
		}
	}

	slog.Info("landmark sections written", "section", sectionID,
		"written", written, "failed", failed, "total", len(tiles))
	if failed > 0 {
		return fmt.Errorf("landmark section %d: %d of %d tiles failed: %w",
			sectionID, failed, attempted, firstErr)
	}
	return nil
}

// writeLandmarkTile rewrites the tile at tilePath with dists as section
// sectionID, carrying over the landmark sets written before it. wrote reports
// whether the file was rewritten; err is set when the tile was not rewritten
// or an earlier set could not be carried over (the tile then lacks it).
func writeLandmarkTile(
	tilePath string,
	tileID uint32,
	meta *LandmarkMetaData,
	sectionID uint16,
	isFirstSet bool,
	dists []float32,
) (wrote bool, err error) {
	// Load existing tile via mmap
	g, err := DeserializeMmap(tilePath)
	if err != nil {
		return false, fmt.Errorf("load: %w", err)
	}
	// Release the mmap handle after Serialize, which reads the mmap-backed
	// sections.
	defer g.closeMmap()

	if g.pendingLandmarkSections == nil {
		g.pendingLandmarkSections = make(map[uint16][]float32)
	}

	// Add THIS set's distance array
	g.pendingLandmarkSections[sectionID] = dists

	// Carry over PREVIOUSLY written landmark sets from cold storage
	var carryErr error
	for prevSetID := SectionLandmarkDistA; prevSetID < sectionID; prevSetID++ {
		if _, alreadyPending := g.pendingLandmarkSections[prevSetID]; alreadyPending {
			continue
		}
		entry, hasCold := g.coldSections[prevSetID]
		if !hasCold {
			continue
		}
		prevDists, readErr := ReadColdFloat32Section(g.backingFile, entry, 0,
			uint32(g.NodeCount)*LandmarksPerSet)
		if readErr != nil {
			slog.Warn("could not carry over previous landmark set",
				"tile", tileID, "section", prevSetID, "error", readErr)
			carryErr = errors.Join(carryErr, fmt.Errorf("carry over section %d: %w", prevSetID, readErr))
			continue
		}
		g.pendingLandmarkSections[prevSetID] = prevDists
	}

	// Write LandmarkMeta on first set (or if missing)
	if isFirstSet || g.LandmarkMeta == nil {
		g.LandmarkMeta = meta
	}

	// Re-serialize
	if err := Serialize(g, tilePath); err != nil {
		return false, errors.Join(carryErr, fmt.Errorf("serialize: %w", err))
	}
	return true, carryErr
}

// TileScanResult holds per-tile node coordinates from a landmark scan pass.
type TileScanResult struct {
	TileID    uint32
	NodeCount uint32
	NodeLats  []int32
	NodeLons  []int32
	NodeEles  []int32
}

// ScanTileForLandmarks loads a tile via mmap, copies node coordinates, and releases the mmap.
func ScanTileForLandmarks(tilePath string) (*TileScanResult, error) {
	g, err := DeserializeMmap(tilePath)
	if err != nil {
		return nil, err
	}
	// CRITICAL: Copy slices — mmap-backed zero-copy slices become invalid after mmap release.
	lats := make([]int32, g.NodeCount)
	copy(lats, g.NodeLat)
	lons := make([]int32, g.NodeCount)
	copy(lons, g.NodeLon)
	eles := make([]int32, g.NodeCount)
	copy(eles, g.NodeEle)

	// Release mmap resources.
	g.closeMmap()

	return &TileScanResult{
		TileID:    g.TileID,
		NodeCount: g.NodeCount,
		NodeLats:  lats,
		NodeLons:  lons,
		NodeEles:  eles,
	}, nil
}

// ScanTilesForLandmarks scans all tile_*.bin files in tileDir and returns per-tile node data.
func ScanTilesForLandmarks(tileDir string) ([]TileScanResult, error) {
	pattern := filepath.Join(tileDir, "tile_*.bin")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob tiles: %w", err)
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no tile files found in %s", tileDir)
	}

	var results []TileScanResult
	for _, path := range matches {
		result, err := ScanTileForLandmarks(path)
		if err != nil {
			slog.Warn("skip tile for landmark scan", "path", path, "error", err)
			continue
		}
		results = append(results, *result)
	}

	slog.Info("landmark scan complete", "tiles", len(results))
	return results, nil
}

// DenseIndex maps global node IDs to a contiguous dense integer space for landmark distance arrays.
type DenseIndex struct {
	TileOffset map[uint32]uint32
	TotalNodes uint32
}

// BuildDenseIndex builds a dense index from a list of tile scan results.
func BuildDenseIndex(tiles []TileScanResult) *DenseIndex {
	idx := &DenseIndex{TileOffset: make(map[uint32]uint32, len(tiles))}
	var offset uint32
	for _, t := range tiles {
		idx.TileOffset[t.TileID] = offset
		offset += t.NodeCount
	}
	idx.TotalNodes = offset
	return idx
}

// ToDense maps a global node ID to its dense array index. Returns math.MaxUint32 if not found.
func (idx *DenseIndex) ToDense(globalNodeID uint64) uint32 {
	tileID, localID := SplitGlobalNodeID(globalNodeID)
	offset, ok := idx.TileOffset[tileID]
	if !ok {
		return math.MaxUint32
	}
	dense := offset + localID
	if dense >= idx.TotalNodes {
		return math.MaxUint32
	}
	return dense
}

// LandmarkCandidate is a node selected as a potential ALT landmark.
type LandmarkCandidate struct {
	GlobalNodeID uint64
	Lat, Lon     int32
	Ele          int32
}

// SelectLandmarksLegacy is the pre-2026-03-24 selection strategy.
// Uses BBox corners + OSM pass/peak + Farthest-Point.
// Kept for rollback via LANDMARK_STRATEGY=legacy.
func SelectLandmarksLegacy(
	tiles []TileScanResult,
	farthestDijkstra func(src uint64) (LandmarkCandidate, error),
	osmPassCandidates []LandmarkCandidate,
	osmPeakCandidates []LandmarkCandidate,
) (*LandmarkMetaData, error) {
	if len(tiles) == 0 {
		return nil, fmt.Errorf("no tiles to select landmarks from")
	}

	var minLat, maxLat, minLon, maxLon int32
	minLat, minLon = math.MaxInt32, math.MaxInt32
	maxLat, maxLon = math.MinInt32, math.MinInt32

	var totalNodes int

	for _, t := range tiles {
		totalNodes += int(t.NodeCount)
		for i := range t.NodeCount {
			lat, lon := t.NodeLats[i], t.NodeLons[i]

			if lat < minLat {
				minLat = lat
			}
			if lat > maxLat {
				maxLat = lat
			}
			if lon < minLon {
				minLon = lon
			}
			if lon > maxLon {
				maxLon = lon
			}
		}
	}

	slog.Info("landmark selection: scanned nodes", "total", totalNodes,
		"bbox", fmt.Sprintf("lat[%d,%d] lon[%d,%d]", minLat, maxLat, minLon, maxLon))

	var landmarks [16]LandmarkCandidate
	used := make(map[uint64]bool)
	pickIdx := 0

	pick := func(c LandmarkCandidate) bool {
		if pickIdx >= 16 || used[c.GlobalNodeID] {
			return false
		}
		landmarks[pickIdx] = c
		used[c.GlobalNodeID] = true
		pickIdx++
		return true
	}

	// Slot 0-3: BBox corners with cosLat correction for longitude distances.
	midLatRad := float64(minLat+maxLat) / 2.0 * 1.745329252e-9 // ×1e-7 × π/180
	cosLat := math.Cos(midLatRad)

	corners := [][2]int32{
		{minLat, minLon}, {minLat, maxLon},
		{maxLat, minLon}, {maxLat, maxLon},
	}
	for _, corner := range corners {
		best := findNearestCosLat(tiles, corner[0], corner[1], cosLat, used)
		if best.GlobalNodeID != 0 {
			pick(best)
		}
	}

	// Slot 4-7: OSM Pass/Saddle landmarks.
	for _, c := range osmPassCandidates {
		if pickIdx >= 8 {
			break
		}
		pick(c)
	}

	// Slot 8-11: OSM Peak landmarks.
	for _, c := range osmPeakCandidates {
		if pickIdx >= 12 {
			break
		}
		pick(c)
	}

	// Slot 12-15: Farthest-point iteration via Dijkstra (optional).
	if farthestDijkstra != nil && pickIdx > 0 {
		src := landmarks[0].GlobalNodeID
		for pickIdx < 16 {
			candidate, err := farthestDijkstra(src)
			if err != nil {
				slog.Warn("farthest dijkstra failed", "error", err, "idx", pickIdx)
				break
			}
			if candidate.GlobalNodeID == 0 || used[candidate.GlobalNodeID] {
				break
			}
			pick(candidate)
			src = candidate.GlobalNodeID
		}
	}

	// Elevation-spread fallback if still under 16.
	if pickIdx < 16 {
		slog.Warn("landmark selection incomplete", "count", pickIdx, "target", 16)
		fillLandmarksFromElevSpread(tiles, &landmarks, &pickIdx, used)
	}

	meta := &LandmarkMetaData{
		UphillThreshold:   7.0,
		DownhillThreshold: 7.0,
		LandmarkCount:     pickIdx,
		PreprocessingTime: time.Now(),
	}
	for i := range pickIdx {
		meta.NodeIDs[i] = landmarks[i].GlobalNodeID
		meta.Lats[i] = landmarks[i].Lat
		meta.Lons[i] = landmarks[i].Lon
	}

	slog.Info("landmark selection complete", "total", pickIdx)
	return meta, nil
}

// SelectLandmarks selects up to 16 landmarks using the Crossing-Flanks strategy:
//   - Slots 0-3:   BBox corner-nearest nodes (baseline)
//   - Slots 4-11:  Crossing flank landmarks (up to 8: 2 per crossing seed)
//   - Slots 12-15: Farthest-by-Dijkstra with flank seeds + anti-clustering
//
// flankLandmarks: up to 8 pre-computed flank landmarks from FindFlankLandmarks.
// farthestDijkstra: callback that runs a full Dijkstra from a source and returns
// the farthest reachable node. May be nil to skip farthest fill.
func SelectLandmarks(
	tiles []TileScanResult,
	flankLandmarks []LandmarkCandidate,
	farthestDijkstra func(src uint64) (LandmarkCandidate, error),
) (*LandmarkMetaData, error) {
	if len(tiles) == 0 {
		return nil, fmt.Errorf("no tiles to select landmarks from")
	}

	var minLat, maxLat, minLon, maxLon int32
	minLat, minLon = math.MaxInt32, math.MaxInt32
	maxLat, maxLon = math.MinInt32, math.MinInt32
	var totalNodes int

	for _, t := range tiles {
		totalNodes += int(t.NodeCount)
		for i := range t.NodeCount {
			lat, lon := t.NodeLats[i], t.NodeLons[i]
			if lat < minLat {
				minLat = lat
			}
			if lat > maxLat {
				maxLat = lat
			}
			if lon < minLon {
				minLon = lon
			}
			if lon > maxLon {
				maxLon = lon
			}
		}
	}

	slog.Info("landmark selection: scanned nodes", "total", totalNodes,
		"bbox", fmt.Sprintf("lat[%d,%d] lon[%d,%d]", minLat, maxLat, minLon, maxLon))

	var landmarks [16]LandmarkCandidate
	used := make(map[uint64]bool, 16)
	pickIdx := 0

	pick := func(c LandmarkCandidate) bool {
		if pickIdx >= 16 || c.GlobalNodeID == 0 || used[c.GlobalNodeID] {
			return false
		}
		landmarks[pickIdx] = c
		used[c.GlobalNodeID] = true
		pickIdx++
		return true
	}

	// --- Slot 0-3: BBox corners (identical to legacy) ---
	midLatRad := float64(minLat+maxLat) / 2.0 * 1.745329252e-9
	cosLat := math.Cos(midLatRad)
	corners := [][2]int32{
		{minLat, minLon}, {minLat, maxLon},
		{maxLat, minLon}, {maxLat, maxLon},
	}
	for _, corner := range corners {
		best := findNearestCosLat(tiles, corner[0], corner[1], cosLat, used)
		if best.GlobalNodeID != 0 {
			pick(best)
		}
	}

	// --- Slot 4-11: Crossing flank landmarks ---
	for _, flank := range flankLandmarks {
		if pickIdx >= 12 {
			break
		}
		pick(flank)
	}

	// --- Slot 12-15: Farthest-Point from flank seeds ---
	if farthestDijkstra != nil && pickIdx > 0 {
		// Anti-clustering: minimum Euclidean distance between landmarks.
		// Apply cos²(lat) correction so E-W and N-S spacing are comparable.
		cosLat2 := cosLat * cosLat
		diagSq := float64((maxLat-minLat)*(maxLat-minLat)) +
			float64((maxLon-minLon)*(maxLon-minLon))*cosLat2
		minSpacingSq := diagSq / 36.0 // (diag/6)^2

		// Rotate through flank landmarks as seeds (prefer flanks over BBox corners)
		seedStart := 4 // first flank slot
		if len(flankLandmarks) == 0 {
			seedStart = 0 // fallback: use BBox corners as seeds
		}

		// Cache farthest results per source to avoid redundant full Dijkstras.
		// Each Dijkstra is ~10-30s on ~20M nodes — repeating with same source
		// returns the same deterministic result.
		farthestCache := make(map[uint64]LandmarkCandidate)

		seedIdx := 0
		attempts := 0
		for pickIdx < 16 && attempts < 32 {
			attempts++
			srcSlot := seedStart + (seedIdx % max(1, min(len(flankLandmarks), 8)))
			seedIdx++
			if srcSlot >= pickIdx {
				srcSlot = 0
			}
			src := landmarks[srcSlot].GlobalNodeID

			// Check cache before running expensive Dijkstra
			candidate, cached := farthestCache[src]
			if !cached {
				var err error
				candidate, err = farthestDijkstra(src)
				if err != nil {
					slog.Warn("farthest dijkstra failed", "error", err, "idx", pickIdx)
					break
				}
				farthestCache[src] = candidate
			}
			if candidate.GlobalNodeID == 0 || used[candidate.GlobalNodeID] {
				continue
			}

			// Anti-clustering check (with cos²(lat) correction)
			tooClose := false
			for li := range pickIdx {
				dlat := float64(candidate.Lat - landmarks[li].Lat)
				dlon := float64(candidate.Lon - landmarks[li].Lon)
				if dlat*dlat+dlon*dlon*cosLat2 < minSpacingSq {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}

			pick(candidate)
		}
	}

	// Elevation-spread fallback if still under 16
	if pickIdx < 16 {
		slog.Warn("landmark selection incomplete", "count", pickIdx, "target", 16)
		fillLandmarksFromElevSpread(tiles, &landmarks, &pickIdx, used)
	}

	meta := &LandmarkMetaData{
		UphillThreshold:   7.0,
		DownhillThreshold: 7.0,
		LandmarkCount:     pickIdx,
		PreprocessingTime: time.Now(),
	}
	for i := range pickIdx {
		meta.NodeIDs[i] = landmarks[i].GlobalNodeID
		meta.Lats[i] = landmarks[i].Lat
		meta.Lons[i] = landmarks[i].Lon
	}

	slog.Info("landmark selection complete",
		"total", pickIdx,
		"flanks", min(len(flankLandmarks), 8),
		"bbox", 4)
	return meta, nil
}

// findNearestCosLat finds the closest unused node to (targetLat, targetLon)
// using squared distance with cosLat correction on longitude.
func findNearestCosLat(tiles []TileScanResult, targetLat, targetLon int32, cosLat float64, used map[uint64]bool) LandmarkCandidate {
	var best LandmarkCandidate
	bestDist := math.MaxFloat64
	cosLat2 := cosLat * cosLat

	for _, t := range tiles {
		for i := range t.NodeCount {
			gid := MakeGlobalNodeID(t.TileID, i)
			if used[gid] {
				continue
			}
			dlat := float64(t.NodeLats[i] - targetLat)
			dlon := float64(t.NodeLons[i] - targetLon)
			d := dlat*dlat + dlon*dlon*cosLat2
			if d < bestDist {
				bestDist = d
				best = LandmarkCandidate{
					GlobalNodeID: gid,
					Lat:          t.NodeLats[i],
					Lon:          t.NodeLons[i],
					Ele:          t.NodeEles[i],
				}
			}
		}
	}
	return best
}

// fillLandmarksFromElevSpread fills remaining landmark slots by sampling nodes
// at every 1000th position and picking evenly spaced elevations.
func fillLandmarksFromElevSpread(tiles []TileScanResult, landmarks *[16]LandmarkCandidate, pickIdx *int, used map[uint64]bool) {
	var sample []LandmarkCandidate
	nth := 0
	for _, t := range tiles {
		for i := range t.NodeCount {
			nth++
			if nth%1000 != 0 {
				continue
			}
			gid := MakeGlobalNodeID(t.TileID, i)
			if used[gid] {
				continue
			}
			sample = append(sample, LandmarkCandidate{
				GlobalNodeID: gid,
				Lat:          t.NodeLats[i],
				Lon:          t.NodeLons[i],
				Ele:          t.NodeEles[i],
			})
		}
	}
	if len(sample) == 0 {
		return
	}
	slices.SortFunc(sample, func(a, b LandmarkCandidate) int { return cmp.Compare(a.Ele, b.Ele) })
	step := max(1, len(sample)/(16-*pickIdx+1))
	for i := step; *pickIdx < 16 && i < len(sample); i += step {
		if !used[sample[i].GlobalNodeID] {
			landmarks[*pickIdx] = sample[i]
			used[sample[i].GlobalNodeID] = true
			*pickIdx++
		}
	}
}

// FindNearestInTiles finds the nearest node to (latE7, lonE7) across all tiles.
// Uses cos(lat) correction on longitude for correct distance at high latitudes.
// Uses float64 arithmetic (consistent with findNearestCosLat) to avoid int64
// overflow for large lon differences (>0.45° triggers overflow with int64 scaling).
func FindNearestInTiles(tiles []TileScanResult, latE7, lonE7 int32) (LandmarkCandidate, bool) {
	var best LandmarkCandidate
	bestDist := math.MaxFloat64
	found := false
	midLatRad := float64(latE7) * 1.745329252e-9 // E7 → radians
	cosLat2 := math.Cos(midLatRad) * math.Cos(midLatRad)
	for _, t := range tiles {
		for i := range t.NodeCount {
			dlat := float64(t.NodeLats[i] - latE7)
			dlon := float64(t.NodeLons[i] - lonE7)
			d := dlat*dlat + dlon*dlon*cosLat2
			if d < bestDist {
				bestDist = d
				found = true
				best = LandmarkCandidate{
					GlobalNodeID: MakeGlobalNodeID(t.TileID, i),
					Lat:          t.NodeLats[i],
					Lon:          t.NodeLons[i],
					Ele:          t.NodeEles[i],
				}
			}
		}
	}
	return best, found
}
