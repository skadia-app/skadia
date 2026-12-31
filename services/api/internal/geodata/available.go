package geodata

import "slices"

// DerivedFeatures are the features built from the map data of the area
// (Area.DerivedGeneration records the map data they were built from).
var DerivedFeatures = []Feature{FeatureCoverage, FeatureRoutingBadRouter}

// IsDerived reports whether f is built from the map data of the area.
func (f Feature) IsDerived() bool { return slices.Contains(DerivedFeatures, f) }

// MapDataAvailable reports whether the map data of the area is in place for
// users: it was imported (osm_generation > 0) and no removal of it
// (remove_osm, delete) is pending.
func (a Area) MapDataAvailable() bool {
	return a.HasFeature(FeatureOSMData) && a.OSMGeneration > 0 && !a.removing()
}

// AvailableFeatures returns the features of a whose data is in place, in
// canonical order: what users can use while admins work on the area. A
// refresh, a reimport, a failed step or derived data older than the map
// data do not take a feature away, as long as its data is still served.
//
//   - osm_data: MapDataAvailable.
//   - a derived feature (coverage, routing_badrouter): it was built at least
//     once (derived_generation > 0).
//   - any other feature with cells: every cell of the bbox is present or
//     empty in artifacts (rows per kind, by cell).
//   - offline_map: offlineReady[a.ID], the area's tiles are served
//     (OfflineAreaStates, OfflineReady); a nil map has none.
//
// An area whose deletion is pending has no available feature.
func AvailableFeatures(a Area, artifacts map[CellKind]map[string]Artifact, offlineReady map[string]bool) []Feature {
	if a.HasOp(OpDelete) {
		return nil
	}
	var out []Feature
	for _, f := range AllFeatures {
		if !a.HasFeature(f) {
			continue
		}
		ok := false
		switch k, hasCells := f.CellKind(); {
		case f == FeatureOSMData:
			ok = a.MapDataAvailable()
		case f == FeatureOfflineMap:
			ok = offlineReady[a.ID]
		case f.IsDerived():
			ok = a.DerivedGeneration[f] > 0
		case hasCells:
			ok = cellsInPlace(artifacts[k], CellIDsFor(k, a.BBox))
		}
		if ok {
			out = append(out, f)
		}
	}
	return out
}

// AvailableCellKinds returns the kinds whose artifact rows AvailableFeatures
// needs for the areas.
func AvailableCellKinds(areas []Area) []CellKind {
	var out []CellKind
	for _, a := range areas {
		for _, f := range a.Features {
			k, ok := f.CellKind()
			if !ok || f.IsDerived() {
				continue
			}
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

// cellsInPlace reports whether every cell is present or empty.
func cellsInPlace(rows map[string]Artifact, cells []string) bool {
	for _, c := range cells {
		switch rows[c].State {
		case ArtifactPresent, ArtifactEmpty:
		default:
			return false
		}
	}
	return true
}
