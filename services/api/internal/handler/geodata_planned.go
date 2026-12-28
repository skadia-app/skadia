package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// GeodataPlannedChange is a change of an area planned for a day, as the
// area view lists it and POST /planned-changes answers it. The features are
// a change of the area's set when the change runs.
type GeodataPlannedChange struct {
	// ID is the id of the schedule that applies the change; discarding the
	// change deletes it.
	ID string `json:"id"`
	// RunAt is the start of the planned day in Timezone.
	RunAt time.Time `json:"run_at"`
	// Date is the planned day as planned, YYYY-MM-DD in Timezone.
	Date string `json:"date"`
	// Timezone is the zone of the tasks the change was planned in; a later
	// change of tasks.timezone does not move the planned day.
	Timezone       string   `json:"timezone"`
	AddFeatures    []string `json:"add_features"`
	RemoveFeatures []string `json:"remove_features"`
	// AutoUpdate is the new value of automatic updates; null leaves them.
	AutoUpdate *bool `json:"auto_update"`
	// OfflineDetail is the new detail level of offline_map; null leaves it.
	OfflineDetail *int `json:"offline_detail"`
	// Delete reports a planned removal of the area.
	Delete bool `json:"delete"`
}

func plannedChangeView(c geodata.PlannedChange) GeodataPlannedChange {
	return GeodataPlannedChange{
		ID: c.ID, RunAt: c.RunAt, Date: c.Date, Timezone: c.Timezone,
		AddFeatures:    geodata.FeatureStrings(c.Params.AddFeatures),
		RemoveFeatures: geodata.FeatureStrings(c.Params.RemoveFeatures),
		AutoUpdate:     c.Params.AutoUpdate,
		OfflineDetail:  c.Params.OfflineDetail,
		Delete:         c.Params.Delete,
	}
}

// plannedChangeRequest is the body of POST /areas/{id}/planned-changes.
type plannedChangeRequest struct {
	// Date is the planned day, YYYY-MM-DD in the zone of the tasks.
	Date           string   `json:"date"`
	AddFeatures    []string `json:"add_features"`
	RemoveFeatures []string `json:"remove_features"`
	AutoUpdate     *bool    `json:"auto_update"`
	// OfflineDetail plans a new detail level of offline_map (7-15), for an
	// area that has or gains the feature.
	OfflineDetail *int `json:"offline_detail"`
	Delete        bool `json:"delete"`
}

// PlanAreaChange plans a change of an area for a day: a feature change,
// automatic updates and/or the detail level of offline_map, or the removal
// of the area. The change runs at
// 00:00 of the day in the zone of the tasks (tasks.timezone) as a once
// schedule of geodata.change_area, as an automatic action; the answer names
// the day and the zone it was planned in. It is checked now
// as the edit would be (features offered, requirements, at least one
// feature left) and again when it runs. A removal of the area or of its map
// data needs ?confirm=true.
// POST /api/v1/admin/geodata/areas/{id}/planned-changes → 201 planned
// change; 400 malformed body or date; 404 unknown area; 409 area_deleting,
// planned_change_exists (same area and day), adoption_pending; 422
// confirm_required, run_at_in_past, nothing_planned, offline_detail_invalid,
// offline_detail_without_feature, offline_no_cells and the feature codes. Whether a worker can
// build the offline map and the legacy archive are checked when it runs.
func (g *GeodataHandler) PlanAreaChange(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	id, ok := areaPathID(w, r)
	if !ok {
		return
	}
	var req plannedChangeRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	c, err := geodata.CreatePlannedChange(r.Context(), g.DB, id, geodata.PlannedChangeInput{
		Date:           req.Date,
		AddFeatures:    req.AddFeatures,
		RemoveFeatures: req.RemoveFeatures,
		AutoUpdate:     req.AutoUpdate,
		OfflineDetail:  req.OfflineDetail,
		Delete:         req.Delete,
		Confirmed:      r.URL.Query().Get("confirm") == "true",
	}, g.now(), g.Configured)
	if err != nil {
		writePlannedChangeError(w, r, err)
		return
	}
	slog.Info("geodata: change of an area planned", "area", id, "schedule", c.ID, "run_at", c.RunAt,
		"delete", c.Params.Delete)
	tasks.Poke()
	httputil.WriteJSON(w, http.StatusCreated, plannedChangeView(c))
}

// DiscardPlannedChange deletes a pending planned change before it runs.
// Only enabled schedules of geodata.change_area are deleted here; any other
// id, and a change that is disabled or has run, answers 404.
// DELETE /api/v1/admin/geodata/planned-changes/{id} → 204; 404
// planned_change_not_found; 409 planned_change_running while its run
// applies it.
func (g *GeodataHandler) DiscardPlannedChange(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	id := chi.URLParam(r, "id")
	if err := geodata.DiscardPlannedChange(r.Context(), g.DB, id); err != nil {
		writePlannedChangeError(w, r, err)
		return
	}
	slog.Info("geodata: planned change discarded", "schedule", id)
	w.WriteHeader(http.StatusNoContent)
}

// writePlannedChangeError maps the errors of planned changes; the others
// as writeGeodataError does.
func writePlannedChangeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, geodata.ErrInvalidDate):
		writeGeodataInvalid(w, "date must be a day as YYYY-MM-DD")
	case errors.Is(err, geodata.ErrPlannedChangeExists):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodePlannedChangeExists, publicerr.Text(err), nil)
	case errors.Is(err, geodata.ErrPlannedChangeNotFound):
		httputil.WriteMachineError(w, http.StatusNotFound, geodata.CodePlannedChangeNotFound, publicerr.Text(err), nil)
	case errors.Is(err, geodata.ErrPlannedChangeRunning):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodePlannedChangeRunning, publicerr.Text(err), nil)
	case errors.Is(err, geodata.ErrRunAtInPast):
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CodeRunAtInPast, publicerr.Text(err), nil)
	default:
		writeGeodataError(w, r, err)
	}
}
