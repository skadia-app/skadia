package geodata

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// States of the feature offline_map of an area (OfflineAreaState.State).
const (
	// OfflineStateOK: every cell of the area holds a published archive with
	// the area's tiles, built after the area's last "Aktualisieren".
	OfflineStateOK = "ok"
	// OfflineStateOutdated: as ok, but a move is in progress and a cell of
	// the area is not on its target yet.
	OfflineStateOutdated = "outdated"
	// OfflineStateWorking: a run builds a cell of the area right now.
	OfflineStateWorking = "working"
	// OfflineStateFailed: a cell of the area failed (its old archive, if
	// any, stays served).
	OfflineStateFailed = "failed"
	// OfflineStatePending: a cell of the area waits for its first archive
	// with the area's tiles or for its refresh.
	OfflineStatePending = "pending"
)

// OfflineAreaState is the state of the offline map of one area, derived from
// the published cells (no fingerprint is computed).
type OfflineAreaState struct {
	State string
	// Ready reports that the area's tiles are served: the overview is
	// published and every cell of the area holds an archive with the area
	// among its inputs. A refresh, a failed rebuild or a move in progress
	// do not take this away. An area without cells is never ready.
	Ready bool
	// Cells counts the cells the area's tiles touch; Present those holding
	// the area's tiles, Failed those with an error, Working those a run
	// builds now. Bytes is the size of the published archives of the
	// area's cells (a cell shared with other areas counts in full).
	Cells, Present, Failed, Working int
	Bytes                           int64
}

// offlineCellsCacheMax bounds the entries of offlineCellsCache; when it is
// full it starts again empty.
const offlineCellsCacheMax = 1024

// offlineCellsKey is everything the cells of an offline area depend on: the
// catalogue polygons are part of the binary, so the result is the same in
// every process of one release.
type offlineCellsKey struct {
	id, kind string
	bbox     BBox
	maxZoom  int
}

// offlineAreaCells is an area's cell input and its cells; ok is false when
// the area's geometry has no cells.
type offlineAreaCells struct {
	ref   offlinemap.InputRef
	cells []offlinemap.CellID
	ok    bool
}

var offlineCellsCache = struct {
	mu sync.Mutex
	m  map[offlineCellsKey]offlineAreaCells
}{m: map[offlineCellsKey]offlineAreaCells{}}

// offlineCellsOf returns the cell input of an area with offline_map and the
// cells its tiles touch (CellsOf), cached per process: the views read them
// on every request, and the canonical geometry hash of a large catalogue
// polygon is not free. ok is false for an area without offline_map or
// without cells (its geometry lies beyond the projection's limit).
func offlineCellsOf(a Area) (offlinemap.InputRef, []offlinemap.CellID, bool) {
	if !a.HasFeature(FeatureOfflineMap) || a.OfflineMaxZoom == nil {
		return offlinemap.InputRef{}, nil, false
	}
	key := offlineCellsKey{id: a.ID, kind: a.Kind, bbox: a.BBox, maxZoom: *a.OfflineMaxZoom}
	offlineCellsCache.mu.Lock()
	e, hit := offlineCellsCache.m[key]
	offlineCellsCache.mu.Unlock()
	if !hit {
		spec, err := OfflineAreaSpec(a.ID, a.Kind, a.BBox, *a.OfflineMaxZoom)
		if err != nil {
			slog.Warn("geodata: offline area has no cells", "area", a.ID, "error", err)
		} else {
			e = offlineAreaCells{ref: spec.Ref(), cells: offlinemap.CellsOf(spec), ok: true}
		}
		offlineCellsCache.mu.Lock()
		if len(offlineCellsCache.m) >= offlineCellsCacheMax {
			offlineCellsCache.m = map[offlineCellsKey]offlineAreaCells{}
		}
		offlineCellsCache.m[key] = e
		offlineCellsCache.mu.Unlock()
	}
	return e.ref, e.cells, e.ok && len(e.cells) > 0
}

// offlineViewData is what the views of the offline map read once per
// request: the state row, the cells and their sizes.
type offlineViewData struct {
	state offlineState
	rows  map[string]*offlineCellRow
	sizes map[string]int64
}

func loadOfflineViewData(ctx context.Context, q Querier) (offlineViewData, error) {
	var d offlineViewData
	var err error
	if d.state, err = loadOfflineState(ctx, q); err != nil {
		return d, err
	}
	if d.rows, err = loadOfflineCells(ctx, q); err != nil {
		return d, err
	}
	rows, err := q.Query(ctx, `SELECT cell, size_bytes FROM geo_offline_cells WHERE size_bytes IS NOT NULL`)
	if err != nil {
		return d, fmt.Errorf("read offline map cell sizes: %w", err)
	}
	defer rows.Close()
	d.sizes = map[string]int64{}
	for rows.Next() {
		var (
			cell string
			n    int64
		)
		if err := rows.Scan(&cell, &n); err != nil {
			return d, fmt.Errorf("scan offline map cell size: %w", err)
		}
		d.sizes[cell] = n
	}
	return d, rows.Err()
}

// overviewPublished reports whether the router serves the managed map.
func (d offlineViewData) overviewPublished() bool {
	r := d.rows[offlinemap.OverviewID]
	return r != nil && r.Key != nil
}

// offTarget reports whether a published cell waits for the move in
// progress: built before the move started and not on its target build and
// the supported schema major.
func (d offlineViewData) offTarget(r *offlineCellRow) bool {
	st := d.state
	if st.MoveSince == nil || r == nil || r.Key == nil {
		return false
	}
	if r.BuiltAt != nil && !r.BuiltAt.Before(*st.MoveSince) {
		return false
	}
	return st.TargetBuild == nil || r.Build == nil || *r.Build != *st.TargetBuild || !onSchemaMajor(r.Schema)
}

// areaState derives the offline map state of one area with offline_map.
func (d offlineViewData) areaState(a Area) OfflineAreaState {
	ref, cells, ok := offlineCellsOf(a)
	if !ok {
		return OfflineAreaState{State: OfflineStateOK}
	}
	s := OfflineAreaState{Cells: len(cells)}
	current, outdated := 0, false
	for _, c := range cells {
		name := c.String()
		r := d.rows[name]
		if r == nil {
			continue
		}
		if r.WorkingJobID != nil {
			s.Working++
		}
		if r.Err != nil {
			s.Failed++
		}
		if r.Key == nil {
			continue
		}
		s.Bytes += d.sizes[name]
		if !slices.Contains(r.Inputs, ref) {
			continue
		}
		s.Present++
		if at := a.OfflineRefreshRequestedAt; at == nil || (r.BuiltAt != nil && !r.BuiltAt.Before(*at)) {
			current++
		}
		if d.offTarget(r) {
			outdated = true
		}
	}
	s.Ready = d.overviewPublished() && s.Present == s.Cells
	switch {
	case s.Working > 0:
		s.State = OfflineStateWorking
	case s.Failed > 0:
		s.State = OfflineStateFailed
	case current < s.Cells || !d.overviewPublished():
		s.State = OfflineStatePending
	case outdated:
		s.State = OfflineStateOutdated
	default:
		s.State = OfflineStateOK
	}
	return s
}

// OfflineAreaStates returns the offline map state of each of areas that has
// offline_map, by area id, read from the published cells in one pass (no
// fingerprint is computed; the cells of an area are cached per process).
// Areas without the feature are not in the result.
func OfflineAreaStates(ctx context.Context, q Querier, areas []Area) (map[string]OfflineAreaState, error) {
	out := map[string]OfflineAreaState{}
	if !slices.ContainsFunc(areas, func(a Area) bool { return a.HasFeature(FeatureOfflineMap) }) {
		return out, nil
	}
	d, err := loadOfflineViewData(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, a := range areas {
		if a.HasFeature(FeatureOfflineMap) {
			out[a.ID] = d.areaState(a)
		}
	}
	return out, nil
}

// OfflineReady returns the areas whose offline map is served
// (OfflineAreaState.Ready), for AvailableFeatures.
func OfflineReady(states map[string]OfflineAreaState) map[string]bool {
	out := make(map[string]bool, len(states))
	for id, s := range states {
		if s.Ready {
			out[id] = true
		}
	}
	return out
}
