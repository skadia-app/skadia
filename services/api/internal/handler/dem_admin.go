package handler

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetDEMRegionStatus returns the elevation coverage of every area with the
// elevation feature, the elevation sources in the database and the free disk
// space.
// GET /api/v1/admin/dem/status
func (h *Handler) GetDEMRegionStatus(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyDEMCorrection) {
		return
	}
	// Existing source info
	type demSource struct {
		Source      string  `json:"source"`
		ResolutionM float64 `json:"resolution_m"`
		TileCount   int     `json:"tile_count"`
	}
	rows, err := h.DB.Pool.Query(r.Context(), `
		SELECT COALESCE(source, 'unknown'), COALESCE(resolution_m, 0), COUNT(*)
		FROM dem.raster_tiles GROUP BY source, resolution_m ORDER BY resolution_m ASC`)

	var sources []demSource
	var totalTiles int
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var s demSource
			if rows.Scan(&s.Source, &s.ResolutionM, &s.TileCount) == nil {
				sources = append(sources, s)
				totalTiles += s.TileCount
			}
		}
	}
	if sources == nil {
		sources = []demSource{}
	}

	// Region coverage from HGT files on disk
	demDir := h.demDataDir()
	hgtDir := filepath.Join(demDir, "glo30")

	areas, err := geodata.ListAreas(r.Context(), h.DB.Pool)
	if err != nil {
		slog.Error("dem status: list areas", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not list areas", r.URL.Path)
		return
	}
	regionStatus, missingTiles := elevationAreaStatus(elevationAreas(areas), hgtDir)

	// Disk space
	var diskFreeBytes int64
	var stat syscall.Statfs_t
	if syscall.Statfs(demDir, &stat) == nil {
		diskFreeBytes = int64(stat.Bavail) * int64(stat.Bsize)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"sources":         sources,
		"total_tiles":     totalTiles,
		"regions":         regionStatus,
		"missing_tiles":   missingTiles,
		"disk_free_bytes": diskFreeBytes,
	})
}

// elevationAreas returns the areas that want elevation data. An area being
// deleted no longer wants anything.
func elevationAreas(areas []geodata.Area) []geodata.Area {
	return slices.DeleteFunc(slices.Clone(areas), func(a geodata.Area) bool {
		return !a.HasFeature(geodata.FeatureElevation) || a.HasOp(geodata.OpDelete)
	})
}

// elevationAreaStatus counts the elevation cells of each area in hgtDir.
// With the tile status manifest only known land cells count as needed and
// missingTiles is the number of distinct missing land cells; without it
// TilesNeeded and missingTiles are -1 (unknown).
func elevationAreaStatus(areas []geodata.Area, hgtDir string) (regionStatus []dem.RegionDEMStatus, missingTiles int) {
	// Use tile status manifest to distinguish land vs ocean tiles.
	// Without manifest: all BBox tiles count as "needed" (overcount).
	// With manifest: only known land tiles count as "needed" (accurate).
	manifest := dem.LoadTileStatus(hgtDir)
	hasManifest := manifest.HasManifest()

	missingTiles = -1 // -1 = unknown (no manifest); ≥0 = accurate count from manifest
	if hasManifest {
		missingTiles = 0
	}
	if len(areas) > 0 {
		allMissing := make(map[dem.HGTCell]bool) // deduplicated across areas

		for _, a := range areas {
			allCells := dem.HGTCellsForBBox(a.BBox.LatLon())
			label := a.Label
			if label == "" {
				label = a.ID
			}

			if hasManifest {
				// Manifest available: count only known land tiles as "needed"
				landCells := manifest.LandTilesForCells(allCells)
				present := 0
				for _, c := range landCells {
					if _, err := os.Stat(filepath.Join(hgtDir, c.FileName())); err == nil {
						present++
					} else {
						allMissing[c] = true
					}
				}
				regionStatus = append(regionStatus, dem.RegionDEMStatus{
					ID: a.ID, Label: label,
					TilesNeeded: len(landCells), TilesPresent: present,
					Complete: len(landCells) == 0 || present >= len(landCells),
				})
			} else {
				// No manifest yet: count HGT files on disk, show as "X Kacheln"
				// without claiming anything about completeness
				present := 0
				for _, c := range allCells {
					if _, err := os.Stat(filepath.Join(hgtDir, c.FileName())); err == nil {
						present++
					}
				}
				regionStatus = append(regionStatus, dem.RegionDEMStatus{
					ID: a.ID, Label: label,
					TilesNeeded:  -1, // -1 = unknown (no manifest)
					TilesPresent: present,
					Complete:     false, // can't determine without manifest
				})
			}
		}

		if hasManifest {
			missingTiles = len(allMissing)
		}
	}
	if regionStatus == nil {
		regionStatus = []dem.RegionDEMStatus{}
	}
	return regionStatus, missingTiles
}

func (h *Handler) demDataDir() string {
	return h.Config.DEMDataDir
}
