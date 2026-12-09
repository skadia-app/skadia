package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Planned changes are once schedules of geodata.change_area (scope system,
// no built-in key) whose params are ChangeAreaParams. The engine runs and
// ends them like every once schedule; this file plans, lists and discards
// them for the admin API.

var (
	// ErrPlannedChangeExists refuses a second planned change of an area on a
	// day that has one: the order of two once runs at one instant is not
	// defined.
	ErrPlannedChangeExists = errors.New("geodata: a change of the area is planned for that day already")
	// ErrRunAtInPast refuses a planned change whose day has begun.
	ErrRunAtInPast = errors.New("geodata: the planned day has begun already")
)

// Codes of ErrPlannedChangeExists and ErrRunAtInPast in the API.
const (
	CodePlannedChangeExists = "planned_change_exists"
	CodeRunAtInPast         = tasks.ErrCodeOncePast
)

// PlannedChange is a pending planned change of an area: an enabled,
// not retired once schedule of geodata.change_area.
type PlannedChange struct {
	// ID is the schedule id.
	ID string
	// RunAt is the planned instant (the schedule's run_at).
	RunAt  time.Time
	Params ChangeAreaParams
}

// PlannedChangeInput is a change of an area to plan for a day. The features
// are a change of the stored set, applied when the change runs.
type PlannedChangeInput struct {
	// Day is the start of the planned day in the zone of the tasks
	// (tasks.timezone); the change runs at this instant.
	Day            time.Time
	AddFeatures    []string
	RemoveFeatures []string
	AutoUpdate     *bool
	Delete         bool
	// Confirmed is the admin's confirmation of a removal of the area or of
	// its map data (?confirm=true).
	Confirmed bool
}

// CreatePlannedChange plans a change of area id for in.Day: it checks the
// change as the edit would be checked now and stores it as a once schedule
// of geodata.change_area, bound to the area's creation time and labelled
// with its label. now is the current time; a day whose start is not after it is
// refused (ErrRunAtInPast). Another pending planned change of the same area
// whose run time falls on the same day in loc is refused
// (ErrPlannedChangeExists). The area row is locked for the check, so two
// requests for the same area cannot both pass it.
//
// Errors: ErrNotFound, ErrAreaDeleting, ErrPlannedChangeExists,
// ErrRunAtInPast, ErrConfirmRequired, *FeatureError (unknown, repeated, not
// offered, no feature left, requirement missing), *AreaError
// CodeNothingPlanned, ErrInvalidArea.
func CreatePlannedChange(ctx context.Context, db DB, id string, in PlannedChangeInput, loc *time.Location, now time.Time,
	configured func(capability string) bool) (PlannedChange, error) {
	add, err := ParseFeatures(in.AddFeatures)
	if err != nil {
		return PlannedChange{}, err
	}
	remove, err := ParseFeatures(in.RemoveFeatures)
	if err != nil {
		return PlannedChange{}, err
	}
	var out PlannedChange
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		a, err := GetAreaForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if a.HasOp(OpDelete) {
			return ErrAreaDeleting
		}
		p, err := plannedParams(a, add, remove, in)
		if err != nil {
			return err
		}
		if err := CheckPlannedChange(a, p, configured); err != nil {
			return err
		}
		if !in.Day.After(now) {
			return ErrRunAtInPast
		}
		existing, err := listPlannedChanges(ctx, tx, id)
		if err != nil {
			return err
		}
		day := civilDay(in.Day, loc)
		for _, c := range existing {
			if c.Params.AreaCreatedAt.Equal(a.CreatedAt) && civilDay(c.RunAt, loc) == day {
				return ErrPlannedChangeExists
			}
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		var sid string
		if err := tx.QueryRow(ctx, `
			INSERT INTO task_schedules (task_key, scope, label, params, kind, timezone, run_at, next_run_at)
			VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $7)
			RETURNING id::text`,
			ChangeAreaKey, tasks.ScopeSystem, a.Label, raw, tasks.KindOnce, loc.String(), in.Day).Scan(&sid); err != nil {
			return fmt.Errorf("store planned change of area %s: %w", id, err)
		}
		out = PlannedChange{ID: sid, RunAt: in.Day, Params: p}
		return nil
	})
	if err != nil {
		return PlannedChange{}, err
	}
	return out, nil
}

// plannedParams builds the params of a planned change of a and checks them
// as the task does (ParseChangeAreaParams). The confirmation is stored only
// where it is needed.
func plannedParams(a Area, add, remove []Feature, in PlannedChangeInput) (ChangeAreaParams, error) {
	p := ChangeAreaParams{
		AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Label: a.Label,
		AddFeatures: add, RemoveFeatures: remove, AutoUpdate: in.AutoUpdate, Delete: in.Delete,
		Confirmed: in.Confirmed && (in.Delete || slices.Contains(remove, FeatureOSMData)),
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return ChangeAreaParams{}, err
	}
	return ParseChangeAreaParams(raw)
}

// CheckPlannedChange checks planned change p against area a as it is now,
// with the rules EditArea applies when the change runs: the area is not
// being deleted, at least one feature stays, the requirements of the
// resulting set are complete and every feature the area gains is offered
// (configured is capabilities' Configured lookup; nil skips the check). It
// gives the admin the answer when planning; the run checks again against
// the area as it is then.
func CheckPlannedChange(a Area, p ChangeAreaParams, configured func(capability string) bool) error {
	if a.HasOp(OpDelete) {
		return ErrAreaDeleting
	}
	if p.Delete || (len(p.AddFeatures) == 0 && len(p.RemoveFeatures) == 0) {
		return nil
	}
	next := SortFeatures(slices.DeleteFunc(append(slices.Clone(a.Features), p.AddFeatures...),
		func(f Feature) bool { return slices.Contains(p.RemoveFeatures, f) }))
	if len(next) == 0 {
		return &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(next); err != nil {
		return err
	}
	if configured == nil {
		return nil
	}
	var gained []Feature
	for _, f := range next {
		if !a.HasFeature(f) {
			gained = append(gained, f)
		}
	}
	return CheckOffered(gained, configured)
}

// ListPlannedChanges returns the pending planned changes of areas, by area
// id, earliest first. A change planned for an earlier area under the same id
// (another creation time) is left out: it skips when it runs.
func ListPlannedChanges(ctx context.Context, q Querier, areas []Area) (map[string][]PlannedChange, error) {
	out := make(map[string][]PlannedChange, len(areas))
	if len(areas) == 0 {
		return out, nil
	}
	created := make(map[string]time.Time, len(areas))
	for _, a := range areas {
		created[a.ID] = a.CreatedAt
	}
	all, err := listPlannedChanges(ctx, q, "")
	if err != nil {
		return nil, err
	}
	for _, c := range all {
		at, ok := created[c.Params.AreaID]
		if !ok || !c.Params.AreaCreatedAt.Equal(at) {
			continue
		}
		out[c.Params.AreaID] = append(out[c.Params.AreaID], c)
	}
	return out, nil
}

// listPlannedChanges reads the pending planned changes, of area id or of
// every area for "", earliest first. Params are read as stored, without
// the checks of ParseChangeAreaParams, so that a change edited by hand is
// still listed (and can be discarded); params that are not an object of
// that shape are logged and left out.
func listPlannedChanges(ctx context.Context, q Querier, id string) ([]PlannedChange, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, run_at, params
		  FROM task_schedules
		 WHERE task_key = $1 AND scope = $2 AND builtin_key IS NULL AND kind = $3
		   AND enabled AND NOT retired AND run_at IS NOT NULL
		   AND ($4 = '' OR params->>'area_id' = $4)
		 ORDER BY run_at, id`, ChangeAreaKey, tasks.ScopeSystem, tasks.KindOnce, id)
	if err != nil {
		return nil, fmt.Errorf("read planned changes: %w", err)
	}
	defer rows.Close()
	var out []PlannedChange
	for rows.Next() {
		var (
			c   PlannedChange
			raw []byte
		)
		if err := rows.Scan(&c.ID, &c.RunAt, &raw); err != nil {
			return nil, fmt.Errorf("read planned changes: %w", err)
		}
		if err := json.Unmarshal(raw, &c.Params); err != nil {
			slog.Warn("geodata: a planned change has params of another shape", "schedule", c.ID, "error", err)
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DiscardPlannedChange deletes the planned change with schedule id id.
// ErrNotFound for an id that is not a schedule of geodata.change_area
// created by an admin (a schedule of another task is never touched).
func DiscardPlannedChange(ctx context.Context, q Querier, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return ErrNotFound
	}
	tag, err := q.Exec(ctx, `
		DELETE FROM task_schedules
		 WHERE id = $1::uuid AND task_key = $2 AND scope = $3 AND builtin_key IS NULL`,
		id, ChangeAreaKey, tasks.ScopeSystem)
	if err != nil {
		return fmt.Errorf("discard planned change %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// civilDay is the calendar day of t in loc.
func civilDay(t time.Time, loc *time.Location) string {
	return t.In(loc).Format(time.DateOnly)
}
