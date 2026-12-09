package routing

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// landmarkDijkstraUnified runs a single-source Dijkstra on the unified flat CSR.
// For Set D (UphillCost=0): no hysteresis (pure flat distance).
// For Sets A/B/C: includes propagateHysteresis using DeltaEle from edges.
func landmarkDijkstraUnified(ctx context.Context, csr *graph.UnifiedCSR, src uint32, cfg *CostConfig) []float32 {
	costs := make([]float32, csr.NodeCount)
	for i := range costs {
		costs[i] = math.MaxFloat32
	}
	costs[src] = 0

	useHysteresis := cfg.UphillCost > 0 || cfg.DownhillCost > 0
	var pathStates []PathState
	if useHysteresis {
		pathStates = make([]PathState, csr.NodeCount)
	}

	frontier := &Frontier{}
	frontier.Push(FrontierEntry{NodeID: uint64(src), Cost: 0})

	expansions := 0
	for frontier.Len() > 0 {
		entry := frontier.Pop()
		nd := uint32(entry.NodeID)
		if entry.Cost > costs[nd]+0.001 {
			continue
		}

		expansions++
		if expansions%5_000_000 == 0 {
			if ctx.Err() != nil {
				break
			}
			slog.Info("landmark dijkstra progress", "expansions", expansions, "frontier", frontier.Len())
		}

		for ei := csr.Offsets[nd]; ei < csr.Offsets[nd+1]; ei++ {
			edge := csr.Edges[ei]
			if edge.CostFactor >= costBlocked {
				continue
			}

			distCost := float32(edge.Dist) / 100.0 * edge.CostFactor
			var elevCost float32

			if useHysteresis {
				deltaEleMilli := int32(edge.DeltaEle) * 100 // dm → mm
				distMilli := int32(edge.Dist) * 10          // cm → mm
				hr := propagateHysteresis(pathStates[nd], deltaEleMilli, distMilli, cfg)
				elevCost = hr.ElevCost

				newCost := costs[nd] + distCost + elevCost
				if newCost < costs[edge.Target] {
					costs[edge.Target] = newCost
					pathStates[edge.Target] = hr.State
					frontier.Push(FrontierEntry{NodeID: uint64(edge.Target), Cost: newCost})
				}
			} else {
				newCost := costs[nd] + distCost
				if newCost < costs[edge.Target] {
					costs[edge.Target] = newCost
					frontier.Push(FrontierEntry{NodeID: uint64(edge.Target), Cost: newCost})
				}
			}
		}
	}

	slog.Info("landmark dijkstra complete", "expansions", expansions)
	return costs
}

// landmarkBudgetDijkstraUnified runs a budget-limited Dijkstra on the unified CSR.
// Stops when all remaining frontier entries exceed maxCost.
// Used for crossing-flank detection (50km budget).
func landmarkBudgetDijkstraUnified(ctx context.Context, csr *graph.UnifiedCSR, src uint32, cfg *CostConfig, maxCost float32) []float32 {
	costs := make([]float32, csr.NodeCount)
	for i := range costs {
		costs[i] = math.MaxFloat32
	}
	costs[src] = 0

	frontier := &Frontier{}
	frontier.Push(FrontierEntry{NodeID: uint64(src), Cost: 0})

	expansions := 0
	for frontier.Len() > 0 {
		entry := frontier.Pop()
		if entry.Cost > maxCost {
			break // min-heap: all remaining entries exceed budget
		}
		nd := uint32(entry.NodeID)
		if entry.Cost > costs[nd]+0.001 {
			continue
		}

		expansions++
		if expansions%1_000_000 == 0 && ctx.Err() != nil {
			break
		}

		for ei := csr.Offsets[nd]; ei < csr.Offsets[nd+1]; ei++ {
			edge := csr.Edges[ei]
			if edge.CostFactor >= costBlocked {
				continue
			}
			distCost := float32(edge.Dist) / 100.0 * edge.CostFactor
			newCost := costs[nd] + distCost
			if newCost < costs[edge.Target] && newCost <= maxCost {
				costs[edge.Target] = newCost
				frontier.Push(FrontierEntry{NodeID: uint64(edge.Target), Cost: newCost})
			}
		}
	}

	slog.Info("budget dijkstra complete", "expansions", expansions, "budget", maxCost)
	return costs
}

// BuildLandmarkEdgeCostClosureCSR adapts the routing package's EdgeCost closure
// to the graph package's EdgeCostFunc type.
func BuildLandmarkEdgeCostClosureCSR() graph.EdgeCostFunc {
	inner := BuildLandmarkEdgeCostClosure()
	return func(tags1, tags2 uint64) graph.EdgeCostFactors {
		ecf := inner(tags1, tags2)
		return graph.EdgeCostFactors{
			Flat: ecf.Flat,
			Up:   ecf.Up,
			Down: ecf.Down,
		}
	}
}

// checkpointPath returns the file path for a landmark Dijkstra checkpoint.
// Format: landmark_checkpoint_S{set}_L{landmark}.bin
func checkpointPath(tileDir string, setIdx, lk int) string {
	return filepath.Join(tileDir, fmt.Sprintf("landmark_checkpoint_S%d_L%02d.bin", setIdx, lk))
}

// A checkpoint file starts with checkpointMagic and the checkpointKey of the
// Dijkstra it holds, followed by one little-endian float32 per dense node.
const checkpointMagic = "LMCKPT02"

const checkpointHeaderSize = len(checkpointMagic) + sha256.Size

// checkpointKey identifies the input of one landmark Dijkstra: the unified
// graph (graphFingerprint), the cost set and the source node. A checkpoint
// is reused only under the same key, so a retry after the tiles were rebuilt
// with the same node count but other edges or costs runs the Dijkstra again
// instead of writing distances of the old graph.
type checkpointKey [sha256.Size]byte

// errCheckpointStale reports a checkpoint written for another input (or in
// an older file format).
var errCheckpointStale = errors.New("checkpoint belongs to another graph, cost set or landmark")

// graphFingerprint hashes everything the landmark Dijkstras read from the
// unified graph: the node and edge counts, the offsets and every edge's
// target, distance, cost factor and elevation step. The tile files cannot
// serve: the landmark write rewrites them, so their sizes and times change
// between a failed write and its retry although the graph did not.
func graphFingerprint(csr *graph.UnifiedCSR) [sha256.Size]byte {
	h := sha256.New()
	buf := make([]byte, 0, 1<<16)
	flush := func() {
		h.Write(buf)
		buf = buf[:0]
	}
	buf = binary.LittleEndian.AppendUint32(buf, csr.NodeCount)
	buf = binary.LittleEndian.AppendUint32(buf, csr.EdgeCount)
	for _, o := range csr.Offsets {
		if len(buf)+4 > cap(buf) {
			flush()
		}
		buf = binary.LittleEndian.AppendUint32(buf, o)
	}
	for i := range csr.Edges {
		if len(buf)+14 > cap(buf) {
			flush()
		}
		e := &csr.Edges[i]
		buf = binary.LittleEndian.AppendUint32(buf, e.Target)
		buf = binary.LittleEndian.AppendUint32(buf, e.Dist)
		buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(e.CostFactor))
		buf = binary.LittleEndian.AppendUint16(buf, uint16(e.DeltaEle))
	}
	flush()
	var fp [sha256.Size]byte
	h.Sum(fp[:0])
	return fp
}

// landmarkCheckpointKey returns the key of the Dijkstra of cost set cfg from
// the dense node src on the graph with fingerprint graphFP.
func landmarkCheckpointKey(graphFP [sha256.Size]byte, cfg LandmarkCostConfig, src uint32) checkpointKey {
	h := sha256.New()
	h.Write(graphFP[:])
	fmt.Fprintf(h, "%+v", cfg)
	h.Write(binary.LittleEndian.AppendUint32(nil, src))
	var k checkpointKey
	h.Sum(k[:0])
	return k
}

func saveDijkstraCheckpoint(path string, key checkpointKey, costs []float32) error {
	f, err := os.CreateTemp(filepath.Dir(path), "lm_ckpt_*.tmp")
	if err != nil {
		return err
	}
	buf := make([]byte, checkpointHeaderSize+len(costs)*4)
	copy(buf, checkpointMagic)
	copy(buf[len(checkpointMagic):], key[:])
	for i, c := range costs {
		binary.LittleEndian.PutUint32(buf[checkpointHeaderSize+i*4:], math.Float32bits(c))
	}
	if _, err := f.Write(buf); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), path)
}

// loadDijkstraCheckpoint reads the checkpoint at path. It returns
// errCheckpointStale when the file was written for another key or in
// another format, and an error when its size does not fit nodeCount.
func loadDijkstraCheckpoint(path string, key checkpointKey, nodeCount uint32) ([]float32, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < checkpointHeaderSize || string(data[:len(checkpointMagic)]) != checkpointMagic ||
		checkpointKey(data[len(checkpointMagic):checkpointHeaderSize]) != key {
		return nil, errCheckpointStale
	}
	data = data[checkpointHeaderSize:]
	expected := int(nodeCount) * 4
	if len(data) != expected {
		return nil, fmt.Errorf("checkpoint size mismatch: got %d, want %d", len(data), expected)
	}
	costs := make([]float32, nodeCount)
	for i := range costs {
		costs[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return costs, nil
}

func cleanupCheckpoints(tileDir string) {
	matches, _ := filepath.Glob(filepath.Join(tileDir, "landmark_checkpoint_*.bin"))
	for _, m := range matches {
		os.Remove(m)
	}
}

// RunUnifiedLandmarkPreprocessing computes landmarks for ALL 4 cost-config sets
// (A=7/7, B=7/0, C=0/7, D=0/0). Each set has 16 landmarks = 64 Dijkstras total.
// Sets are processed SEQUENTIALLY to limit memory. Within each set, 2 Dijkstras
// run in parallel. Each result is checkpointed to disk for crash-recovery.
// CSR is freed BEFORE write-back to reduce peak memory.
//
// With crossing-flanks strategy (default): queries OSM crossings via pool,
// runs budget Dijkstras, places flank landmarks.
// pool is required for OSM crossing queries. Pass nil to skip crossing detection
// (falls back to legacy BBox+Farthest strategy).
//
// Tiles a set cannot be written to do not stop the other tiles or sets; the
// function then returns an error after the last set and keeps the
// checkpoints, so that a retry on the same graph only writes again (a
// checkpoint of another graph, cost set or landmark is computed anew).
func RunUnifiedLandmarkPreprocessing(
	ctx context.Context,
	tileDir string,
	pool *pgxpool.Pool, // for OSM crossing queries (nil = legacy mode)
	progressFn func(step string, current, total int),
) (*graph.LandmarkMetaData, error) {
	if progressFn == nil {
		progressFn = func(string, int, int) {}
	}
	t0 := time.Now()

	// 1. Build unified CSR
	progressFn("building unified CSR", 0, 0)
	csr, nodeMapping, tiles, err := graph.BuildUnifiedCSR(ctx, tileDir, BuildLandmarkEdgeCostClosureCSR(), progressFn)
	if err != nil {
		return nil, fmt.Errorf("build unified CSR: %w", err)
	}

	slog.Info("unified landmark preprocessing: CSR built",
		"nodes", csr.NodeCount, "edges", csr.EdgeCount,
		"elapsed", time.Since(t0).Round(time.Millisecond),
	)

	// 2. Select landmarks
	progressFn("selecting landmarks", 0, 16)

	// 2a. Detect crossing flanks (if DB pool available and not legacy mode)
	var flankLandmarks []graph.LandmarkCandidate

	if pool != nil && os.Getenv("LANDMARK_STRATEGY") != "legacy" {
		// Cluster-based seed selection: detect connected tile groups so that
		// each geographic region (Europe, Peru, Nepal, ...) gets its own seeds.
		// Without clustering, global median-split places all seeds in the
		// largest region (Europe), leaving other regions without local flanks.
		clusters := detectTileClusters(tiles)
		seedSlots := allocateSeedSlots(clusters, 6)

		slog.Info("tile clusters detected", "clusters", len(clusters),
			"slot_distribution", seedSlots)

		var allSeeds []OSMLandmark
		var allSnapped []SnappedLandmark

		for ci, cluster := range clusters {
			if seedSlots[ci] == 0 {
				continue
			}
			south, west, north, east := BBoxFromTiles(cluster)

			seeds, seedErr := SelectCrossingSeedsSQL(ctx, pool, west, south, east, north)
			if seedErr != nil {
				slog.Warn("crossing seed query failed for cluster", "cluster", ci, "error", seedErr)
				continue
			}
			if len(seeds) == 0 {
				continue
			}

			// Limit seeds to allocated slots for this cluster
			if len(seeds) > seedSlots[ci] {
				seeds = seeds[:seedSlots[ci]]
			}

			snapped := SnapOSMLandmarksToGraph(seeds, tileDir)
			slog.Info("cluster seeds",
				"cluster", ci, "tiles", len(cluster),
				"seeds_from_db", len(seeds), "snapped", len(snapped))

			allSeeds = append(allSeeds, seeds...)
			allSnapped = append(allSnapped, snapped...)
		}

		if len(allSnapped) > 0 {
			// Budget-Dijkstra + flank detection for each seed
			setCfg := BuildLandmarkCostConfig(LandmarkCostConfigs[LandmarkSetD], BuildLandmarkEdgeCostClosure())

			for si, snap := range allSnapped {
				if si >= len(allSeeds) {
					break
				}

				seedTileID, seedLocalID := graph.SplitGlobalNodeID(snap.GlobalNodeID)
				mapping := nodeMapping[seedTileID]
				if mapping == nil || uint32(len(mapping)) <= seedLocalID {
					slog.Warn("crossing seed not in mapping",
						"name", allSeeds[si].Name, "ele", allSeeds[si].Ele)
					continue
				}
				denseID := mapping[seedLocalID]

				progressFn(fmt.Sprintf("flank dijkstra %d/%d", si+1, len(allSnapped)), si, len(allSnapped))
				costs := landmarkBudgetDijkstraUnified(ctx, csr, denseID, setCfg, 50000)

				slog.Info("crossing seed accepted",
					"name", allSeeds[si].Name,
					"ele", allSeeds[si].Ele,
					"snap_m", snap.SnapDistM,
					"lat", allSeeds[si].Lat, "lon", allSeeds[si].Lon)

				flankA, flankB := FindFlankLandmarks(snap.LandmarkCandidate, costs, tiles, nodeMapping)
				if flankA.GlobalNodeID != 0 {
					flankLandmarks = append(flankLandmarks, flankA)
					slog.Info("flank landmark found",
						"seed_name", allSeeds[si].Name, "side", "A",
						"lat", float64(flankA.Lat)/1e7, "lon", float64(flankA.Lon)/1e7,
						"ele_m", float64(flankA.Ele)/10.0)
				}
				if flankB.GlobalNodeID != 0 {
					flankLandmarks = append(flankLandmarks, flankB)
					slog.Info("flank landmark found",
						"seed_name", allSeeds[si].Name, "side", "B",
						"lat", float64(flankB.Lat)/1e7, "lon", float64(flankB.Lon)/1e7,
						"ele_m", float64(flankB.Ele)/10.0)
				}
			}
			slog.Info("crossing seeds processed", "seeds", len(allSnapped), "flanks", len(flankLandmarks))
		}
	}

	// 2b. Farthest Dijkstra callback (uses Set D flat distance)
	farthestDijkstra := func(src uint64) (graph.LandmarkCandidate, error) {
		srcTileID, srcLocalID := graph.SplitGlobalNodeID(src)
		mapping := nodeMapping[srcTileID]
		if mapping == nil || uint32(len(mapping)) <= srcLocalID {
			return graph.LandmarkCandidate{}, fmt.Errorf("node %d not in mapping", src)
		}
		setCfg := BuildLandmarkCostConfig(LandmarkCostConfigs[LandmarkSetD], BuildLandmarkEdgeCostClosure())
		costs := landmarkDijkstraUnified(ctx, csr, mapping[srcLocalID], setCfg)
		var best graph.LandmarkCandidate
		var bestCost float32
		for _, tile := range tiles {
			tm := nodeMapping[tile.TileID]
			if tm == nil {
				continue
			}
			for localID := range tile.NodeCount {
				if localID >= uint32(len(tm)) {
					continue
				}
				cost := costs[tm[localID]]
				if cost > bestCost && cost < math.MaxFloat32 {
					bestCost = cost
					best = graph.LandmarkCandidate{
						GlobalNodeID: graph.MakeGlobalNodeID(tile.TileID, localID),
						Lat:          tile.NodeLats[localID], Lon: tile.NodeLons[localID], Ele: tile.NodeEles[localID],
					}
				}
			}
		}
		return best, nil
	}

	// 2c. Select landmarks with new or legacy strategy
	var meta *graph.LandmarkMetaData
	if os.Getenv("LANDMARK_STRATEGY") == "legacy" || pool == nil {
		var osmPassC []graph.LandmarkCandidate
		if pool != nil {
			south, west, north, east := BBoxFromTiles(tiles)
			osmPass, _ := QueryOSMPassLandmarks(ctx, pool, west, south, east, north, 4)
			snapped := SnapOSMLandmarksToGraph(osmPass, tileDir)
			for _, s := range snapped {
				osmPassC = append(osmPassC, s.LandmarkCandidate)
			}
		}
		meta, err = graph.SelectLandmarksLegacy(tiles, farthestDijkstra, osmPassC, nil)
	} else {
		meta, err = graph.SelectLandmarks(tiles, flankLandmarks, farthestDijkstra)
	}
	if err != nil {
		return nil, fmt.Errorf("select landmarks: %w", err)
	}

	slog.Info("unified landmark preprocessing: landmarks selected",
		"count", meta.LandmarkCount,
		"elapsed", time.Since(t0).Round(time.Millisecond),
	)

	totalDijkstras := NumLandmarkSets * meta.LandmarkCount
	// The checkpoints of an earlier run are reused only on the same graph.
	progressFn("fingerprinting graph", 0, 0)
	graphFP := graphFingerprint(csr)
	var globalDone atomic.Int64

	// 3. Process each set SEQUENTIALLY. A set whose write leaves tiles
	// without it does not stop the later sets: the tiles written so far
	// keep all sets that could be written (a rewrite replaces the whole
	// file), and the failures are returned after the last set.
	var writeErrs []error
	for setIdx := range NumLandmarkSets {
		lcfg := LandmarkCostConfigs[setIdx]
		setCfg := BuildLandmarkCostConfig(lcfg, BuildLandmarkEdgeCostClosure())
		sectionID := graph.SectionLandmarkDistA + uint16(setIdx)

		slog.Info("landmark set starting",
			"set", setIdx, "uphill", lcfg.UphillCost, "downhill", lcfg.DownhillCost)

		// 3a. Run 16 Dijkstras (2 parallel) with checkpoints
		eg, egCtx := errgroup.WithContext(ctx)
		eg.SetLimit(2)

		keys := make([]checkpointKey, meta.LandmarkCount)
		for lk := range meta.LandmarkCount {
			eg.Go(func() error {
				srcTileID, srcLocalID := graph.SplitGlobalNodeID(meta.NodeIDs[lk])
				mapping := nodeMapping[srcTileID]
				if mapping == nil || uint32(len(mapping)) <= srcLocalID {
					return fmt.Errorf("set %d landmark %d: node not in mapping", setIdx, lk)
				}
				src := mapping[srcLocalID]
				keys[lk] = landmarkCheckpointKey(graphFP, lcfg, src)

				ckptPath := checkpointPath(tileDir, setIdx, lk)
				_, loadErr := loadDijkstraCheckpoint(ckptPath, keys[lk], csr.NodeCount)
				if loadErr == nil {
					done := globalDone.Add(1)
					slog.Info("landmark dijkstra resumed from checkpoint",
						"set", setIdx, "landmark", lk, "run", done, "total", totalDijkstras)
					progressFn("dijkstra runs", int(done), totalDijkstras)
					return nil
				}
				if !errors.Is(loadErr, os.ErrNotExist) {
					// Written for another graph (or broken): dropped, so that
					// it cannot be read back should the new one not be saved.
					slog.Info("landmark checkpoint dropped", "set", setIdx, "landmark", lk, "reason", loadErr)
					os.Remove(ckptPath)
				}

				costs := landmarkDijkstraUnified(egCtx, csr, src, setCfg)

				if saveErr := saveDijkstraCheckpoint(ckptPath, keys[lk], costs); saveErr != nil {
					slog.Warn("checkpoint save failed", "set", setIdx, "landmark", lk, "error", saveErr)
				}

				done := globalDone.Add(1)
				slog.Info("landmark dijkstra complete",
					"set", setIdx, "landmark", lk, "run", done, "total", totalDijkstras)
				progressFn("dijkstra runs", int(done), totalDijkstras)
				return nil
			})
		}
		if err := eg.Wait(); err != nil {
			return nil, fmt.Errorf("dijkstras set %d: %w", setIdx, err)
		}

		slog.Info("landmark set dijkstras complete", "set", setIdx,
			"elapsed", time.Since(t0).Round(time.Second))

		// 3b. Load checkpoints + write to tiles for THIS set
		// (CSR still needed for nodeMapping, freed after ALL sets)
		allCosts := make([][]float32, meta.LandmarkCount)
		for lk := range meta.LandmarkCount {
			ckptPath := checkpointPath(tileDir, setIdx, lk)
			costs, loadErr := loadDijkstraCheckpoint(ckptPath, keys[lk], csr.NodeCount)
			if loadErr != nil {
				return nil, fmt.Errorf("load checkpoint set %d lm %d: %w", setIdx, lk, loadErr)
			}
			allCosts[lk] = costs
		}

		tileDistArrays := make(map[uint32][]float32, len(tiles))
		for _, tile := range tiles {
			dists := make([]float32, int(tile.NodeCount)*graph.LandmarksPerSet)
			for i := range dists {
				dists[i] = math.MaxFloat32
			}
			mapping := nodeMapping[tile.TileID]
			if mapping == nil {
				continue
			}
			for localID := range tile.NodeCount {
				if localID >= uint32(len(mapping)) {
					continue
				}
				denseID := mapping[localID]
				for lk := range meta.LandmarkCount {
					dists[int(localID)*graph.LandmarksPerSet+lk] = allCosts[lk][denseID]
				}
			}
			tileDistArrays[tile.TileID] = dists
		}

		// Free allCosts before tile write
		allCosts = nil

		progressFn(fmt.Sprintf("writing set %d", setIdx), setIdx, NumLandmarkSets)
		if err := graph.WriteLandmarkSectionsForSet(tileDir, tiles, meta, sectionID, tileDistArrays); err != nil {
			slog.Warn("landmark set not written to every tile", "set", setIdx, "error", err)
			writeErrs = append(writeErrs, fmt.Errorf("write sections set %d: %w", setIdx, err))
		}
		tileDistArrays = nil
		debug.FreeOSMemory()

		slog.Info("landmark set written", "set", setIdx,
			"elapsed", time.Since(t0).Round(time.Second))
	}

	// 4. Cleanup
	csr.Close()
	if len(writeErrs) > 0 {
		// The checkpoints stay: a retry on the same graph only writes them
		// again instead of repeating the Dijkstras.
		slog.Warn("unified landmark preprocessing incomplete: checkpoints kept for the retry",
			"failed_sets", len(writeErrs), "elapsed", time.Since(t0).Round(time.Second))
		return nil, errors.Join(writeErrs...)
	}
	cleanupCheckpoints(tileDir)

	slog.Info("unified landmark preprocessing complete",
		"landmarks", meta.LandmarkCount, "sets", NumLandmarkSets,
		"tiles", len(tiles),
		"totalElapsed", time.Since(t0).Round(time.Second),
	)
	return meta, nil
}

// detectTileClusters groups tiles into connected components using BFS on
// the 1°×1° tile grid. Two tiles are connected if they share a border
// (8-connectivity: horizontal, vertical, diagonal neighbors).
// Returns one slice per cluster, sorted by cluster size descending.
func detectTileClusters(tiles []graph.TileScanResult) [][]graph.TileScanResult {
	tileIdx := make(map[uint32]int, len(tiles))
	for i, t := range tiles {
		tileIdx[t.TileID] = i
	}

	visited := make([]bool, len(tiles))
	var clusters [][]graph.TileScanResult

	for i := range tiles {
		if visited[i] {
			continue
		}
		var cluster []graph.TileScanResult
		queue := []int{i}
		visited[i] = true
		for len(queue) > 0 {
			idx := queue[0]
			queue = queue[1:]
			cluster = append(cluster, tiles[idx])

			nids, ncount := graph.NeighborTileIDs(tiles[idx].TileID)
			for ni := range ncount {
				if nIdx, ok := tileIdx[nids[ni]]; ok && !visited[nIdx] {
					visited[nIdx] = true
					queue = append(queue, nIdx)
				}
			}
		}
		clusters = append(clusters, cluster)
	}

	// Sort clusters by size descending (largest region first)
	slices.SortFunc(clusters, func(a, b []graph.TileScanResult) int {
		return len(b) - len(a)
	})
	return clusters
}

// allocateSeedSlots distributes N seed slots across clusters.
// Clusters with fewer than minTiles tiles are skipped (tiny islands, fragments).
// Eligible clusters get at least 1 slot; remaining slots go to the largest.
// Clusters are already sorted by size descending.
func allocateSeedSlots(clusters [][]graph.TileScanResult, totalSlots int) []int {
	const minTiles = 10 // skip tiny clusters (Azores=4, small islands)

	slots := make([]int, len(clusters))

	// Count eligible clusters
	var eligible []int
	for i, c := range clusters {
		if len(c) >= minTiles {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		// All clusters are tiny — give 1 slot to the largest
		if len(clusters) > 0 {
			slots[0] = min(totalSlots, 4)
		}
		return slots
	}

	// Give each eligible cluster 1 slot (up to totalSlots)
	remaining := totalSlots
	for _, i := range eligible {
		if remaining <= 0 {
			break
		}
		slots[i] = 1
		remaining--
	}

	// Distribute remaining slots to the largest eligible cluster
	if remaining > 0 && len(eligible) > 0 {
		slots[eligible[0]] += remaining
	}
	return slots
}
