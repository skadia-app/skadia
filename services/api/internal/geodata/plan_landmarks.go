package geodata

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Landmark preprocessing after a tile build (one run phase over all tiles)
// keeps one checkpoint per Dijkstra in the tile directory until it ends:
// 4 bytes per node of the whole tile set, 64 of them (4 sets of 16
// landmarks). Removed at the end, so transient on the routing volume.
const (
	landmarkCheckpoints       = 64
	landmarkBytesPerNode      = 4
	startLandmarkNodesPerTile = 65_000 // reference instance: 50.8 M nodes in 787 tiles
)

// tileNodes is what the routing tile files on disk hold.
type tileNodes struct {
	tiles int   // files whose header was read
	nodes int64 // nodes over these files
}

// readTileNodes sums the node counts of the routing tile headers in dir.
// Unreadable files and files of another format are skipped.
func readTileNodes(dir string) tileNodes {
	var tn tileNodes
	entries, err := os.ReadDir(dir)
	if err != nil {
		return tn
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if _, ok := cellIDFromFileName(KindRoutingTile, e.Name()); !ok {
			continue
		}
		if n, ok := tileHeaderNodes(filepath.Join(dir, e.Name())); ok {
			tn.tiles++
			tn.nodes += int64(n)
		}
	}
	return tn
}

// tileHeaderNodes reads the node count from a routing tile header.
func tileHeaderNodes(path string) (uint32, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var h [12]byte
	if _, err := io.ReadFull(f, h[:]); err != nil || string(h[0:4]) != graph.Magic {
		return 0, false
	}
	return binary.LittleEndian.Uint32(h[8:12]), true
}

// landmarkNeed adds to the routing tile step the transient space of the
// landmark preprocessing that follows it: the checkpoints over the tiles on
// disk plus the added tiles at the installation's mean node count per tile
// (the start value below minCellsForMedian tiles).
func (b *stepBuilder) landmarkNeed(tn tileNodes, added int) {
	if len(b.plan.Steps) == 0 || b.plan.Steps[len(b.plan.Steps)-1].Step != StepRoutingTiles {
		return
	}
	perTile := float64(startLandmarkNodesPerTile)
	if tn.tiles >= minCellsForMedian {
		perTile = float64(tn.nodes) / float64(tn.tiles)
	}
	nodes := float64(tn.nodes) + perTile*float64(added)
	if nodes <= 0 {
		return
	}
	s := &b.plan.Steps[len(b.plan.Steps)-1]
	s.Volumes = append(s.Volumes, PlanVolume{Name: kindVolume(KindRoutingTile),
		Transient: int64(nodes * landmarkBytesPerNode * landmarkCheckpoints)})
}
