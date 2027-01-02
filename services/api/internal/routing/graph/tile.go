package graph

import (
	"fmt"
	"math"
	"path/filepath"
)

const BorderBuffer = 0.02

// MakeGlobalNodeID encodes a tile-scoped node into a globally unique 64-bit ID.
func MakeGlobalNodeID(tileID uint32, localNodeID uint32) uint64 {
	return uint64(tileID)<<32 | uint64(localNodeID)
}

// SplitGlobalNodeID decodes a global node ID back into tile ID and local node ID.
func SplitGlobalNodeID(globalID uint64) (tileID uint32, localNodeID uint32) {
	return uint32(globalID >> 32), uint32(globalID)
}

func TileIDFromCoord(lat, lon float64) uint32 {
	latFloor := int(math.Floor(lat))
	lonFloor := int(math.Floor(lon))
	return uint32((latFloor+90)*360 + (lonFloor + 180))
}

func TileBBox(tileID uint32) [4]float64 {
	latFloor := int(tileID/360) - 90
	lonFloor := int(tileID%360) - 180
	return [4]float64{
		float64(latFloor),
		float64(lonFloor),
		float64(latFloor + 1),
		float64(lonFloor + 1),
	}
}

func TileBBoxExpanded(tileID uint32, buffer float64) [4]float64 {
	bbox := TileBBox(tileID)
	return [4]float64{
		bbox[0] - buffer,
		bbox[1] - buffer,
		bbox[2] + buffer,
		bbox[3] + buffer,
	}
}

func TileLatLon(tileID uint32) (latFloor, lonFloor int) {
	latFloor = int(tileID/360) - 90
	lonFloor = int(tileID%360) - 180
	return
}

// NeighborTileIDs returns up to 8 neighbor tile IDs for the given tile.
// Returns a fixed-size array and the actual count (no heap allocation).
func NeighborTileIDs(tileID uint32) (ids [8]uint32, count int) {
	latFloor, lonFloor := TileLatLon(tileID)
	for _, dlat := range [...]int{-1, 0, 1} {
		for _, dlon := range [...]int{-1, 0, 1} {
			if dlat == 0 && dlon == 0 {
				continue
			}
			nlat := latFloor + dlat
			nlon := lonFloor + dlon
			if nlat < -90 || nlat > 89 {
				continue
			}
			if nlon > 179 {
				nlon = -180
			} else if nlon < -180 {
				nlon = 179
			}
			ids[count] = uint32((nlat+90)*360 + (nlon + 180))
			count++
		}
	}
	return
}

// TileCovers reports whether a place lies in the area whose ways a tile is
// built from, which includes the BorderBuffer. All ways at such a place are in
// the tile. Of a place farther out it may only know a way that leads there.
func TileCovers(tileID uint32, lat, lon float64) bool {
	bbox := TileBBoxExpanded(tileID, BorderBuffer)
	return lat >= bbox[0] && lon >= bbox[1] && lat <= bbox[2] && lon <= bbox[3]
}

func IsBorderCoord(tileID uint32, lat, lon float64, borderDist float64) bool {
	bbox := TileBBox(tileID)
	return lat-bbox[0] < borderDist || bbox[2]-lat < borderDist ||
		lon-bbox[1] < borderDist || bbox[3]-lon < borderDist
}

func TileFileName(tileID uint32) string {
	lat := int(tileID/360) - 90
	lon := int(tileID%360) - 180
	return fmt.Sprintf("tile_%d_%d.bin", lat, lon)
}

func TileFilePath(outputDir string, tileID uint32) string {
	lat := int(tileID/360) - 90
	lon := int(tileID%360) - 180
	return filepath.Join(outputDir, fmt.Sprintf("tile_%d_%d.bin", lat, lon))
}
