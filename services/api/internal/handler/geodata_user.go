package handler

import (
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// AvailableGeodataArea is an area as every signed-in user sees it: no exact
// bounds, no sizes, paths or errors. The area id itself is not shown; a
// catalogue area carries its catalogue region (region_id, which equals the
// area id, and iso) for naming, a rectangle neither.
type AvailableGeodataArea struct {
	Label string `json:"label"`
	Kind  string `json:"kind"`
	GeodataAreaNaming
	Features        []string     `json:"features"`
	SourceTimestamp *time.Time   `json:"source_timestamp"`
	Cells           geodata.BBox `json:"cells"`
}

// ListAvailableAreas returns the areas this server provides with the
// features whose data is in place (geodata.AvailableFeatures; offline_map
// once the area's tiles are served, geodata.OfflineAreaStates): a refresh, a
// reimport or a failed step does not hide data that is still served. cells
// is the bbox rounded outward to whole degrees. Areas being deleted and
// areas without any available feature are left out. Reachable with a
// session only (not registered for API keys).
// GET /api/v1/geodata/areas
func (g *GeodataHandler) ListAvailableAreas(w http.ResponseWriter, r *http.Request) {
	if _, ok := httputil.RequireUserID(w, r); !ok {
		return
	}
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	areas, err := geodata.ListAreas(ctx, g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	areas = slices.DeleteFunc(areas, func(a geodata.Area) bool { return a.HasOp(geodata.OpDelete) })
	arts, err := loadAreaArtifacts(ctx, g.DB, geodata.AvailableCellKinds(areas), nil)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	offline, err := geodata.OfflineAreaStates(ctx, g.DB, areas)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	ready := geodata.OfflineReady(offline)
	out := make([]AvailableGeodataArea, 0, len(areas))
	for _, a := range areas {
		fs := geodata.AvailableFeatures(a, arts, ready)
		if len(fs) == 0 {
			continue
		}
		out = append(out, AvailableGeodataArea{
			Label: a.Label, Kind: a.Kind, GeodataAreaNaming: areaNaming(a), Features: geodata.FeatureStrings(fs),
			SourceTimestamp: a.OSMSourceTimestamp, Cells: a.BBox.Outward(),
		})
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}
