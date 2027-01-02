package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// The notices are the same for every signed-in account.

// GetGeoNoticeStatus answers how current the notices are, whom they come from
// and the state that belongs into the address of their tiles.
//
// GET /api/v1/geo-notices/status
func (h *Handler) GetGeoNoticeStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.GeoNotices.Status(r.Context(), time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

// GetAvalancheStatus answers the same for the avalanche reports, with the
// state of each warning service.
//
// GET /api/v1/geo-notices/avalanche/status
func (h *Handler) GetAvalancheStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.AvalancheReports.AvalancheStatus(r.Context(), time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

// GetAvalancheReport answers the report for a region. The region is no part
// of the path: the log would show which area somebody looks at.
//
// GET /api/v1/geo-notices/avalanche/report?region=…
func (h *Handler) GetAvalancheReport(w http.ResponseWriter, r *http.Request) {
	report, err := h.AvalancheReports.RegionReport(r.Context(), r.URL.Query().Get("region"), time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, report)
}

// GetGeoNotice answers everything about one notice.
//
// GET /api/v1/geo-notices/{id}
func (h *Handler) GetGeoNotice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeGeoNoticeError(w, r, geonotice.ErrNotFound)
		return
	}
	detail, err := h.GeoNotices.Detail(r.Context(), id, time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, detail)
}

// GetGeoNoticeTile answers a vector tile with closures and hints.
//
// GET /api/v1/geo-notices/tiles/{z}/{x}/{y}?state=…
func (h *Handler) GetGeoNoticeTile(w http.ResponseWriter, r *http.Request) {
	writeNoticeTile(w, r, h.GeoNotices.Tile)
}

// GetAvalancheTile answers a vector tile with the regions of the avalanche
// reports.
//
// GET /api/v1/geo-notices/avalanche/tiles/{z}/{x}/{y}?state=…
func (h *Handler) GetAvalancheTile(w http.ResponseWriter, r *http.Request) {
	writeNoticeTile(w, r, h.AvalancheReports.AvalancheTile)
}

// writeNoticeTile answers a tile. A browser may keep it for good only under
// the state it was made for; otherwise it asks again each time.
func writeNoticeTile(w http.ResponseWriter, r *http.Request, tile func(ctx context.Context, z, x, y uint32) ([]byte, string, error)) {
	z, x, y, ok := noticeTileCoordinates(r)
	if !ok {
		writeGeoNoticeError(w, r, geonotice.ErrNotFound)
		return
	}
	data, state, err := tile(r.Context(), z, x, y)
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	policy := httpcache.PrivateRevalidate
	if r.URL.Query().Get("state") == state {
		policy = httpcache.PrivateImmutable
	}
	hdr := w.Header()
	httpcache.Set(hdr, policy)
	etag := `"` + state + `"`
	hdr.Set("ETag", etag)
	if etagMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	sendNoticeTile(w, data)
}

func noticeTileCoordinates(r *http.Request) (uint32, uint32, uint32, bool) {
	z, errZ := strconv.ParseUint(chi.URLParam(r, "z"), 10, 32)
	x, errX := strconv.ParseUint(chi.URLParam(r, "x"), 10, 32)
	y, errY := strconv.ParseUint(chi.URLParam(r, "y"), 10, 32)
	if errors.Join(errZ, errX, errY) != nil || z > geonotice.MaxTileZoom || x >= 1<<z || y >= 1<<z {
		return 0, 0, 0, false
	}
	return uint32(z), uint32(x), uint32(y), true
}

func sendNoticeTile(w http.ResponseWriter, data []byte) {
	hdr := w.Header()
	if len(data) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hdr.Set("Content-Type", "application/x-protobuf")
	hdr.Set("Content-Length", strconv.Itoa(len(data)))
	if _, err := w.Write(data); err != nil {
		slog.Debug("geo notices: writing a tile failed", "err", err)
	}
}

const (
	routeClosuresMaxBody = 8 << 20
	routeClosuresTimeout = 10 * time.Second
)

// routeClosuresTurns let an account compare two routes at a time in this
// process. Its other requests wait.
var routeClosuresTurns = accountTurns{limit: 2, accounts: map[string]*accountTurn{}}

type accountTurns struct {
	limit    int
	mu       sync.Mutex
	accounts map[string]*accountTurn
}

type accountTurn struct {
	taken chan struct{}
	users int // requests that hold a turn or wait for one
}

// wait returns once the account has a turn. The caller ends it with done.
func (a *accountTurns) wait(ctx context.Context, account string) (done func(), err error) {
	a.mu.Lock()
	turn := a.accounts[account]
	if turn == nil {
		turn = &accountTurn{taken: make(chan struct{}, a.limit)}
		a.accounts[account] = turn
	}
	turn.users++
	a.mu.Unlock()
	leave := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if turn.users--; turn.users == 0 {
			delete(a.accounts, account)
		}
	}
	select {
	case turn.taken <- struct{}{}:
		return func() { <-turn.taken; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

type routeClosuresRequest struct {
	Lines         [][][]*float64 `json:"lines"` // longitude and latitude of each point; pointers, because null is no zero
	RoutingEngine string         `json:"routing_engine"`
	Profile       string         `json:"profile"`    // empty: not known
	SportType     string         `json:"sport_type"` // of the route itself; empty: not known
}

// route returns the route to compare, or ErrRoute.
func (r routeClosuresRequest) route() (geonotice.Route, error) {
	route := geonotice.Route{Lines: make([]orb.LineString, len(r.Lines)), Cycling: r.cycling()}
	for i, line := range r.Lines {
		route.Lines[i] = make(orb.LineString, len(line))
		for j, p := range line {
			if len(p) != 2 || p[0] == nil || p[1] == nil {
				return geonotice.Route{}, fmt.Errorf("%w: a point needs a longitude and a latitude", geonotice.ErrRoute)
			}
			route.Lines[i][j] = orb.Point{*p[0], *p[1]}
		}
	}
	return route, route.Check()
}

// cycling reports whether the route is a bike ride or may be one.
func (r routeClosuresRequest) cycling() bool {
	predicates := routing.DefaultPredicates(r.Profile)
	if r.RoutingEngine == "brouter" {
		predicates = routing.BRouterProfilePredicates(r.Profile)
	}
	tuple, _, err := sport.NormalizeSportTupleForImport(r.SportType, "")
	unknownSport := r.SportType == "" || err != nil || tuple.SportType == "unknown"
	if len(predicates) == 0 && unknownSport {
		return true
	}
	return sport.IsCycling(r.SportType) ||
		slices.ContainsFunc(predicates, func(p sport.Predicate) bool { return sport.IsCycling(p.Sport) })
}

// FindRouteClosures answers which closures the lines of a route run on. The
// request holds the lines themselves, and nothing of it is stored or logged.
//
// POST /api/v1/geo-notices/route-closures
func (h *Handler) FindRouteClosures(w http.ResponseWriter, r *http.Request) {
	var body routeClosuresRequest
	if !decodeJSONObjectBody(w, r, &body, routeClosuresMaxBody, false) {
		return
	}
	route, err := body.route()
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), routeClosuresTimeout)
	defer cancel()
	done, err := routeClosuresTurns.wait(ctx, middleware.GetUserID(ctx))
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	defer done()
	found, err := h.GeoNotices.OnRoute(ctx, route, time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, found)
}

func writeGeoNoticeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil: // moving the map gives up many tiles
	case errors.Is(err, geonotice.ErrWeatherChanged):
		httputil.WriteError(w, http.StatusConflict, "Conflict", "refresh the weather status", middleware.LoggedPath(r))
	case errors.Is(err, geonotice.ErrNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no such notice or tile", r.URL.Path)
	case errors.Is(err, geonotice.ErrRoute):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
	case errors.Is(err, context.DeadlineExceeded):
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "reading map notices took too long", r.URL.Path)
	default:
		slog.Error("geo notices: request failed", "path", middleware.LoggedPath(r), "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "the notices could not be read", r.URL.Path)
	}
}
