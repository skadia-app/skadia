package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// GeodataPlannedChange is a change of an area planned for a day, as the
// area view lists it and POST /planned-changes answers it. The features are
// a change of the area's set when the change runs.
type GeodataPlannedChange struct {
	// ID is the id of the schedule that applies the change; discarding the
	// change deletes it.
	ID string `json:"id"`
	// RunAt is the start of the planned day in the zone of the tasks.
	RunAt          time.Time `json:"run_at"`
	AddFeatures    []string  `json:"add_features"`
	RemoveFeatures []string  `json:"remove_features"`
	// AutoUpdate is the new value of automatic updates; null leaves them.
	AutoUpdate *bool `json:"auto_update"`
	// Delete reports a planned removal of the area.
	Delete bool `json:"delete"`
}

func plannedChangeView(c geodata.PlannedChange) GeodataPlannedChange {
	return GeodataPlannedChange{
		ID: c.ID, RunAt: c.RunAt,
		AddFeatures:    geodata.FeatureStrings(c.Params.AddFeatures),
		RemoveFeatures: geodata.FeatureStrings(c.Params.RemoveFeatures),
		AutoUpdate:     c.Params.AutoUpdate,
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
	Delete         bool     `json:"delete"`
}

// PlanAreaChange plans a change of an area for a day: a feature change
// and/or automatic updates, or the removal of the area. The change runs at
// 00:00 of the day in the zone of the tasks (tasks.timezone) as a once
// schedule of geodata.change_area, as an automatic action. It is checked now
// as the edit would be (features offered, requirements, at least one
// feature left) and again when it runs. A removal of the area or of its map
// data needs ?confirm=true.
// POST /api/v1/admin/geodata/areas/{id}/planned-changes → 201 planned
// change; 400 malformed body or date; 404 unknown area; 409 area_deleting,
// planned_change_exists (same area and day), adoption_pending; 422
// confirm_required, run_at_in_past, nothing_planned and the feature codes.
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
	loc := g.taskZone()
	day, err := time.ParseInLocation(time.DateOnly, req.Date, loc)
	if err != nil {
		writeGeodataInvalid(w, "date must be a day as YYYY-MM-DD")
		return
	}
	c, err := geodata.CreatePlannedChange(r.Context(), g.DB, id, geodata.PlannedChangeInput{
		Day:            day,
		AddFeatures:    req.AddFeatures,
		RemoveFeatures: req.RemoveFeatures,
		AutoUpdate:     req.AutoUpdate,
		Delete:         req.Delete,
		Confirmed:      r.URL.Query().Get("confirm") == "true",
	}, loc, g.now(), g.Configured)
	if err != nil {
		writePlannedChangeError(w, r, err)
		return
	}
	slog.Info("geodata: change of an area planned", "area", id, "schedule", c.ID, "run_at", c.RunAt,
		"delete", c.Params.Delete)
	tasks.Poke()
	httputil.WriteJSON(w, http.StatusCreated, plannedChangeView(c))
}

// DiscardPlannedChange deletes a planned change before it runs. Only
// schedules of geodata.change_area are deleted here; any other id answers
// 404.
// DELETE /api/v1/admin/geodata/planned-changes/{id} → 204; 404.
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
	case errors.Is(err, geodata.ErrPlannedChangeExists):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodePlannedChangeExists, err.Error(), nil)
	case errors.Is(err, geodata.ErrRunAtInPast):
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CodeRunAtInPast, err.Error(), nil)
	default:
		writeGeodataError(w, r, err)
	}
}

// taskZone returns the zone of the tasks (tasks.timezone), in which a
// planned day starts: the stored setting, else its registered default; an
// invalid value falls back to UTC as the engine does.
func (g *GeodataHandler) taskZone() *time.Location {
	name := ""
	if g.Settings != nil {
		name = g.Settings.Get(tasks.SettingTimezone).Value
	}
	if name == "" {
		name = settings.KeysByKey[tasks.SettingTimezone].Default
	}
	loc, err := settings.LoadZone(name)
	if err != nil {
		slog.Warn("geodata: invalid timezone setting of the tasks, using UTC", "value", name)
		return time.UTC
	}
	return loc
}
