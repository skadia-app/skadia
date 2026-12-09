package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// Route failure statuses shared by POST /routing/route (BRouter) and
// POST /routing/route-internal (tiled router). Both answer HTTP 200 with a
// top-level status instead of a FeatureCollection when no route comes back.
const (
	routeStatusNoRoute = "no_route"
	// routeStatusNoData: at least one waypoint lies in a grid cell for which
	// this server holds no routing data; Waypoints names them.
	routeStatusNoData = "no_data"
)

// routeFailure is the body of a failed route request.
type routeFailure struct {
	Status string `json:"status"`
	// Error is the router's own failure text, for diagnosis only.
	Error string `json:"error"`
	// Waypoints are the indices, in request order, of the waypoints whose
	// cell has no routing data (only with status no_data). Request order is
	// waypoints[] for BRouter and from, via…, to for the tiled router.
	Waypoints []int `json:"waypoints,omitempty"`
}

// routePoint is a waypoint of a route request.
type routePoint struct{ Lat, Lon float64 }

// routingDataLookupTimeout bounds the artifact lookup on the failure path.
const routingDataLookupTimeout = 3 * time.Second

// waypointsWithoutRoutingData returns the indices of points whose cell of
// kind (routing_tile for the tiled router, brouter_segment for BRouter) has
// no present geo_artifacts row; empty and failed cells count as without
// data. It is called only after the router failed, so a successful route
// never waits for it, and it reads only the database, so every API process
// answers alike, also one that does not mount the data volumes.
//
// It returns nil when it cannot tell: no geodata subsystem, the existing
// installation not adopted yet (geo_artifacts may not list the files on disk
// before that), or a failed lookup. The caller then keeps its own status.
func (h *Handler) waypointsWithoutRoutingData(ctx context.Context, kind geodata.CellKind, points []routePoint) []int {
	g := h.Geodata
	if g == nil || g.DB == nil || len(points) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, routingDataLookupTimeout)
	defer cancel()
	if g.Adopted != nil {
		adopted, err := g.Adopted(ctx)
		if err != nil {
			slog.Warn("route failure: read geodata adoption", "error", err)
			return nil
		}
		if !adopted {
			return nil
		}
	}
	cells, ids := routePointCells(kind, points)
	if len(ids) == 0 {
		return nil
	}
	rows, err := geodata.ListArtifacts(ctx, g.DB, kind, ids)
	if err != nil {
		slog.Warn("route failure: look up routing data cells", "kind", kind, "error", err)
		return nil
	}
	return pointsWithoutData(cells, rows)
}

// routePointCells returns the cell id of every point ("" for a point
// without a cell) and the distinct ids.
func routePointCells(kind geodata.CellKind, points []routePoint) ([]string, []string) {
	cells := make([]string, len(points))
	seen := make(map[string]bool, len(points))
	ids := make([]string, 0, len(points))
	for i, p := range points {
		c, ok := geodata.CellAt(kind, p.Lon, p.Lat)
		if !ok {
			continue
		}
		cells[i] = c.ID()
		if !seen[cells[i]] {
			seen[cells[i]] = true
			ids = append(ids, cells[i])
		}
	}
	return cells, ids
}

// pointsWithoutData returns the indices of cells (one per point) without a
// present row in rows. A point without a cell is skipped.
func pointsWithoutData(cells []string, rows map[string]geodata.Artifact) []int {
	var missing []int
	for i, id := range cells {
		if id == "" {
			continue
		}
		if r, ok := rows[id]; ok && r.State == geodata.ArtifactPresent {
			continue
		}
		missing = append(missing, i)
	}
	return missing
}

// routeFailureWithData turns a router failure into no_data when a waypoint
// lies in a cell without routing data, and leaves it unchanged otherwise.
func (h *Handler) routeFailureWithData(ctx context.Context, f routeFailure, kind geodata.CellKind, points []routePoint) routeFailure {
	missing := h.waypointsWithoutRoutingData(ctx, kind, points)
	if len(missing) == 0 {
		return f
	}
	slog.Info("route failed: no routing data for waypoints",
		"kind", kind, "router_status", f.Status, "waypoints", missing)
	return routeFailure{Status: routeStatusNoData, Error: f.Error, Waypoints: missing}
}
