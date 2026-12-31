package geodata

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// OfflineArea is one area of the offline map's desired set: an area with
// the feature offline_map that is not being removed.
type OfflineArea struct {
	ID    string
	Label string
	// Spec is the area as the builder sees it: its geometry (catalogue
	// polygon or bbox, clamped to the projection's limit), the canonical
	// geom_hash and the detail level (max zoom). Spec.Geometry is empty when
	// the geometry has no area after clamping; the area then has no cells.
	Spec offlinemap.AreaSpec
	// Cells are the cells the area's tiles touch (offlinemap.CellsOf), in
	// tile id order.
	Cells      []offlinemap.CellID
	AutoUpdate bool
	// RefreshRequestedAt is the area's last "Aktualisieren": a cell of the
	// area built before it waits for a rebuild from the newest served build.
	RefreshRequestedAt *time.Time
}

// OfflineDesired is the desired state of the offline map: the offline
// areas, every cell their tiles touch with the areas touching it, and
// whether the overview is wanted (at least one offline area exists).
type OfflineDesired struct {
	Areas    []OfflineArea
	Cells    map[offlinemap.CellID]offlinemap.CellSpec
	Overview bool
}

// Area returns the offline area id, if it is in the desired set.
func (d OfflineDesired) Area(id string) (OfflineArea, bool) {
	for _, a := range d.Areas {
		if a.ID == id {
			return a, true
		}
	}
	return OfflineArea{}, false
}

// DesiredOffline reads the offline areas (feature offline_map, no op
// delete) and derives the cells of the offline map from them, each area's
// spec and cells from the process cache (offlineSpecOf). An area whose
// geometry is empty after clamping keeps its place in Areas without cells.
func DesiredOffline(ctx context.Context, q Querier) (OfflineDesired, error) {
	rows, err := q.Query(ctx, `
		SELECT id, kind, label, min_lon, min_lat, max_lon, max_lat, offline_max_zoom, auto_update,
		       offline_refresh_requested_at
		  FROM geo_areas
		 WHERE $1 = ANY (features) AND NOT ($2 = ANY (requested_ops)) AND offline_max_zoom IS NOT NULL
		 ORDER BY id`, string(FeatureOfflineMap), string(OpDelete))
	if err != nil {
		return OfflineDesired{}, fmt.Errorf("read offline areas: %w", err)
	}
	type areaRow struct {
		id, kind, label string
		bbox            BBox
		maxZoom         int
		autoUpdate      bool
		refreshAt       *time.Time
	}
	var list []areaRow
	for rows.Next() {
		var r areaRow
		if err := rows.Scan(&r.id, &r.kind, &r.label, &r.bbox.MinLon, &r.bbox.MinLat, &r.bbox.MaxLon, &r.bbox.MaxLat,
			&r.maxZoom, &r.autoUpdate, &r.refreshAt); err != nil {
			rows.Close()
			return OfflineDesired{}, fmt.Errorf("scan offline area: %w", err)
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return OfflineDesired{}, fmt.Errorf("read offline areas: %w", err)
	}

	d := OfflineDesired{Cells: map[offlinemap.CellID]offlinemap.CellSpec{}, Overview: len(list) > 0}
	for _, r := range list {
		a := OfflineArea{ID: r.id, Label: r.label, AutoUpdate: r.autoUpdate, RefreshRequestedAt: r.refreshAt}
		spec, cells, ok := offlineSpecOf(Area{ID: r.id, Kind: r.kind, BBox: r.bbox,
			Features: []Feature{FeatureOfflineMap}, OfflineMaxZoom: &r.maxZoom})
		if !ok {
			// Nothing of the area lies within the projection's limit (or
			// its detail is out of range, which the table forbids; logged
			// by offlineSpecOf): it has no cells.
			spec, cells = offlinemap.AreaSpec{ID: r.id, MaxZoom: r.maxZoom}, nil
		}
		a.Spec, a.Cells = spec, cells
		d.Areas = append(d.Areas, a)
		for _, c := range a.Cells {
			cs := d.Cells[c]
			cs.Cell = c
			cs.Inputs = append(cs.Inputs, spec)
			d.Cells[c] = cs
		}
	}
	return d, nil
}

// OfflineAreaSpec returns the area as the offline map builder sees it: a
// catalogue area by its catalogue polygon, a region without polygon and a
// rectangle by its bbox; the geometry is normalised and hashed
// (offlinemap.NewAreaSpec) at detail maxZoom. A geometry with no area after
// clamping is offlinemap.ErrInvalidArea.
func OfflineAreaSpec(id, kind string, bbox BBox, maxZoom int) (offlinemap.AreaSpec, error) {
	var geom orb.MultiPolygon
	if kind == AreaKindCatalog {
		if raw, ok := osm.RegionPolygon(id); ok {
			mp, err := offlinemap.ParseAreaGeoJSON(raw)
			if err != nil {
				// The embedded catalogue is checked by its own tests; a
				// broken polygon falls back to the bbox rather than losing
				// the area's map.
				slog.Warn("geodata: catalogue polygon unreadable, using the bbox", "area", id, "error", err)
			} else {
				geom = mp
			}
		}
	}
	if geom == nil {
		mp, err := offlinemap.BboxGeometry(bbox.MinLon, bbox.MinLat, bbox.MaxLon, bbox.MaxLat)
		if err != nil {
			return offlinemap.AreaSpec{}, err
		}
		geom = mp
	}
	return offlinemap.NewAreaSpec(id, geom, maxZoom)
}

// OfflineWorkerState reports whether some task worker can build the offline
// map, for the check of an area gaining offline_map (OfflineGate): "" when a
// task worker lists the volume offline_map (rows dead for a day are removed
// by the reaper), else OfflineStoreUnwritable when a live task worker
// recorded a failed write probe of the store
// (geo_offline_state.store_probe_errors), else OfflineNoWorker. It reads
// the workers for the maps, whoever asks: the callers that work as an
// account get only this verdict.
func OfflineWorkerState(ctx context.Context, q Querier) (string, error) {
	var listed, unwritable bool
	err := dbaccount.OnSystem(ctx, q, dbaccount.Maps, func(ctx context.Context) error {
		return q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM task_workers WHERE runs_tasks AND $1 = ANY (volumes)),
		       EXISTS (SELECT 1
		                 FROM geo_offline_state s
		                 CROSS JOIN LATERAL jsonb_object_keys(s.store_probe_errors) AS e(worker_id)
		                 JOIN task_workers w ON w.worker_id = e.worker_id
		                WHERE w.runs_tasks AND w.heartbeat_at > now() - make_interval(secs => $2))`,
			tasks.VolumeOfflineMap, database.WorkerAliveLease.Seconds()).Scan(&listed, &unwritable)
	})
	if err != nil {
		return "", fmt.Errorf("read offline map workers: %w", err)
	}
	switch {
	case listed:
		return "", nil
	case unwritable:
		return OfflineStoreUnwritable, nil
	}
	return OfflineNoWorker, nil
}
