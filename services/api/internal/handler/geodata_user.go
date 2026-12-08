package handler

import (
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// AvailableGeodataArea is an area as every signed-in user sees it: no id, no
// exact bounds, no sizes, paths or errors.
type AvailableGeodataArea struct {
	Label           string       `json:"label"`
	Kind            string       `json:"kind"`
	Features        []string     `json:"features"`
	SourceTimestamp *time.Time   `json:"source_timestamp"`
	Cells           geodata.BBox `json:"cells"`
}

// ListAvailableAreas returns the areas this server provides with the
// features that are in state ok; cells is the bbox rounded outward to whole
// degrees. Areas being deleted and areas without any usable feature are
// left out. Reachable with a session only (not registered for API keys).
// GET /api/v1/geodata/areas
func (g *GeodataHandler) ListAvailableAreas(w http.ResponseWriter, r *http.Request) {
	if _, ok := httputil.RequireUserID(w, r); !ok {
		return
	}
	if !g.ready(w) {
		return
	}
	views, err := g.areaViews(r.Context(), nil, false)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	out := make([]AvailableGeodataArea, 0, len(views))
	for _, v := range views {
		if v.State == areaStateDeleting {
			continue
		}
		var fs []string
		for _, f := range geodata.AllFeatures {
			if st, ok := v.featureStates[f]; ok && st.State == featureStateOK {
				fs = append(fs, string(f))
			}
		}
		if len(fs) == 0 {
			continue
		}
		out = append(out, AvailableGeodataArea{
			Label: v.Label, Kind: v.Kind, Features: fs, SourceTimestamp: v.sourceStamp, Cells: v.BBox.Outward(),
		})
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}
