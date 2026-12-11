package geodata

import (
	"slices"
)

// DesiredCells returns the cells of kind that some area needs: the union of
// CellsFor(kind, bbox) over the areas having a feature that maintains kind
// (Feature.CellKinds), skipping areas whose deletion is pending. Each cell id
// maps to the ids of the areas that need it, sorted.
func DesiredCells(areas []Area, kind CellKind) map[string][]string {
	out := map[string][]string{}
	for _, a := range areas {
		if a.HasOp(OpDelete) || !areaMaintains(a, kind) {
			continue
		}
		for _, id := range CellIDsFor(kind, a.BBox) {
			if !slices.Contains(out[id], a.ID) {
				out[id] = append(out[id], a.ID)
			}
		}
	}
	for id := range out {
		slices.Sort(out[id])
	}
	return out
}

// areaMaintains reports whether one of a's features maintains kind.
func areaMaintains(a Area, kind CellKind) bool {
	for _, f := range a.Features {
		if slices.Contains(f.CellKinds(), kind) {
			return true
		}
	}
	return false
}

// SortedCellIDs returns the keys of a DesiredCells result in id order.
func SortedCellIDs(desired map[string][]string) []string {
	ids := make([]string, 0, len(desired))
	for id := range desired {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
