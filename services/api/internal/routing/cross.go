package routing

import "github.com/skadia-app/skadia/services/api/internal/routing/graph"

// MakeGlobalNodeID encodes a tile ID and local node ID into a single uint64.
func MakeGlobalNodeID(tileID uint32, localNodeID uint32) uint64 {
	return graph.MakeGlobalNodeID(tileID, localNodeID)
}

// SplitGlobalNodeID decodes a global node ID into tile ID and local node ID.
func SplitGlobalNodeID(gid uint64) (tileID uint32, localNodeID uint32) {
	return graph.SplitGlobalNodeID(gid)
}

// nodeKey identifies a node by its coordinate, as the tiles do among each other.
// Near a tile border a node has one ID in every tile that contains it.
func nodeKey(reader GraphReader, node uint64) int64 {
	lat, lon, _ := reader.NodeCoord(node)
	return graph.CoordKeyToInt64(graph.CoordKey{Lat: lat, Lon: lon})
}
