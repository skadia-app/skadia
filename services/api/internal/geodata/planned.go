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

	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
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
	// ErrInvalidDate refuses a planned day that is not a date YYYY-MM-DD.
	ErrInvalidDate = errors.New("geodata: the planned day must be a date YYYY-MM-DD")
	// ErrPlannedChangeNotFound: no pending planned change has the id (none
	// at all, one of another task, or one that is disabled or has run).
	ErrPlannedChangeNotFound = errors.New("geodata: no pending planned change with that id")
	// ErrPlannedChangeRunning refuses to discard a planned change while its
	// run applies it.
	ErrPlannedChangeRunning = errors.New("geodata: the planned change is being applied")
)

// Codes of the planned change errors in the API.
const (
	CodePlannedChangeExists   = "planned_change_exists"
	CodeRunAtInPast           = tasks.ErrCodeOncePast
	CodePlannedChangeNotFound = "planned_change_not_found"
	CodePlannedChangeRunning  = "planned_change_running"
)

// PlannedChange is a pending planned change of an area: an enabled,
// not retired once schedule of geodata.change_area.
type PlannedChange struct {
	// ID is the schedule id.
	ID string
	// RunAt is the planned instant (the schedule's run_at): the start of
	// Date in Timezone.
	RunAt time.Time
	// Date is the planned day, YYYY-MM-DD in Timezone.
	Date string
	// Timezone is the zone of the tasks the change was planned in (the
	// schedule's timezone).
	Timezone string
	Params   ChangeAreaParams
}

// PlannedChangeInput is a change of an area to plan for a day. The features
// are a change of the stored set, applied when the change runs.
type PlannedChangeInput struct {
	// Date is the planned day, YYYY-MM-DD in the zone of the tasks
	// (tasks.timezone) as stored when planning; the change runs at its
	// start.
	Date           string
	AddFeatures    []string
	RemoveFeatures []string
	AutoUpdate     *bool
	// OfflineDetail is the new detail of offline_map
	// (ChangeAreaParams.OfflineDetail); nil = unchanged.
	OfflineDetail *int
	Delete        bool
	// Confirmed is the admin's confirmation of a removal of the area or of
	// its map data (?confirm=true).
	Confirmed bool
}

// CreatePlannedChange plans a change of area id for in.Date: it checks the
// change as the edit would be checked now and stores it as a once schedule
// of geodata.change_area, bound to the area's creation time and labelled
// with its label. The day starts at 00:00 in the zone of the tasks as stored
// (tasks.timezone, read in the transaction, not from a process cache); now is
// the current time, and a day whose start is not after it is refused
// (ErrRunAtInPast). Another pending planned change of the same area on the
// same day, each day taken in the zone its change was planned in, is refused
// (ErrPlannedChangeExists). The area row is locked for the check, so two
// requests for the same area cannot both pass it.
//
// Errors: ErrInvalidDate, ErrNotFound, ErrAreaDeleting,
// ErrPlannedChangeExists, ErrRunAtInPast, ErrConfirmRequired, *FeatureError
// (unknown, repeated, not offered, no feature left, requirement missing),
// *AreaError (CodeNothingPlanned, CodeOfflineDetailInvalid,
// CodeOfflineDetailWithoutFeature), ErrInvalidArea.
func CreatePlannedChange(ctx context.Context, db DB, id string, in PlannedChangeInput, now time.Time,
	configured func(capability string) bool) (PlannedChange, error) {
	if _, err := time.Parse(time.DateOnly, in.Date); err != nil {
		return PlannedChange{}, ErrInvalidDate
	}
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
		// The segment mode as stored, under the shared settings lock: a
		// switch to build waits for this transaction and then sees the
		// planned change (checkBuildMapData), as for every area write.
		mode, err := lockedSegmentMode(ctx, tx)
		if err != nil {
			return err
		}
		if err := CheckPlannedChange(a, p, mode, configured); err != nil {
			return err
		}
		zone, loc, err := storedTaskZone(ctx, tx)
		if err != nil {
			return err
		}
		day, err := time.ParseInLocation(time.DateOnly, in.Date, loc)
		if err != nil {
			return ErrInvalidDate
		}
		if !day.After(now) {
			return ErrRunAtInPast
		}
		existing, err := listPlannedChanges(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, c := range existing {
			if c.Params.AreaCreatedAt.Equal(a.CreatedAt) && c.Date == in.Date {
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
			ChangeAreaKey, tasks.ScopeSystem, a.Label, raw, tasks.KindOnce, zone, day).Scan(&sid); err != nil {
			return fmt.Errorf("store planned change of area %s: %w", id, err)
		}
		out = PlannedChange{ID: sid, RunAt: day, Date: in.Date, Timezone: zone, Params: p}
		return nil
	})
	if err != nil {
		return PlannedChange{}, err
	}
	return out, nil
}

// storedSettings is a tasks.SettingsSource of values read from
// server_settings.
type storedSettings map[string]string

func (s storedSettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: s[key]}
}

// storedTaskZone returns the zone of the tasks (tasks.EffectiveTimezone) as
// stored in server_settings, read through q: a process's settings cache
// can be older than a change another process made.
func storedTaskZone(ctx context.Context, q Querier) (string, *time.Location, error) {
	var v string
	err := q.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, tasks.SettingTimezone).Scan(&v)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", nil, fmt.Errorf("read %s: %w", tasks.SettingTimezone, err)
	}
	zone, loc := tasks.EffectiveTimezone(storedSettings{tasks.SettingTimezone: v})
	return zone, loc, nil
}

// plannedParams builds the params of a planned change of a and checks them
// as the task does (ParseChangeAreaParams). The confirmation is stored only
// where it is needed.
func plannedParams(a Area, add, remove []Feature, in PlannedChangeInput) (ChangeAreaParams, error) {
	p := ChangeAreaParams{
		AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Label: a.Label, Kind: a.Kind,
		AddFeatures: add, RemoveFeatures: remove, AutoUpdate: in.AutoUpdate, OfflineDetail: in.OfflineDetail,
		Delete:    in.Delete,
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
// resulting set are complete, also those of the segment mode mode
// (CheckSegmentMode, as PATCH checks them), every feature the area gains is
// offered (configured is capabilities' Configured lookup; nil skips the
// check), an offline detail is given only when the area has or gains
// offline_map (CodeOfflineDetailWithoutFeature), and an area that gains
// offline_map or a new detail has cells (CodeOfflineNoCells). It gives the admin the
// answer when planning; the run checks again against the area as it is then,
// together with the worker state and the legacy archive for an area gaining
// offline_map, which can change until then.
func CheckPlannedChange(a Area, p ChangeAreaParams, mode string, configured func(capability string) bool) error {
	if a.HasOp(OpDelete) {
		return ErrAreaDeleting
	}
	if p.Delete {
		return nil
	}
	next := p.features(a.Features)
	if p.OfflineDetail != nil && !slices.Contains(next, FeatureOfflineMap) {
		return errOfflineDetailWithoutFeature()
	}
	if len(p.AddFeatures) == 0 && len(p.RemoveFeatures) == 0 {
		return checkPlannedCells(a, next, p.OfflineDetail)
	}
	if len(next) == 0 {
		return &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(next); err != nil {
		return err
	}
	if !SameFeatures(a.Features, next) {
		if err := CheckSegmentMode(next, mode); err != nil {
			return err
		}
	}
	if configured != nil {
		var gained []Feature
		for _, f := range next {
			if !a.HasFeature(f) {
				gained = append(gained, f)
			}
		}
		if err := CheckOffered(gained, configured); err != nil {
			return err
		}
	}
	return checkPlannedCells(a, next, p.OfflineDetail)
}

// checkPlannedCells refuses a planned change after which area a has
// features next and offline_map at a new detail, or gains it, while its
// geometry has no cells (CodeOfflineNoCells), as PatchArea does.
func checkPlannedCells(a Area, next []Feature, requested *int) error {
	detail, err := offlineDetail(next, requested, a.OfflineMaxZoom)
	if err != nil || !offlineCellsChange(a.HasFeature(FeatureOfflineMap), a.OfflineMaxZoom, next, detail) {
		return nil
	}
	h := a
	h.Features, h.OfflineMaxZoom = next, detail
	return checkOfflineCells(h)
}

// features returns the feature set fs after the change of p (not for a
// removal of the area), in canonical order.
func (p ChangeAreaParams) features(fs []Feature) []Feature {
	return SortFeatures(slices.DeleteFunc(append(slices.Clone(fs), p.AddFeatures...),
		func(f Feature) bool { return slices.Contains(p.RemoveFeatures, f) }))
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
		SELECT id::text, run_at, timezone, params
		  FROM task_schedules s
		 WHERE task_key = $1 AND scope = $2 AND builtin_key IS NULL AND kind = $3
		   AND NOT retired AND run_at IS NOT NULL
		   AND (enabled OR disabled_run_requested_at IS NOT NULL OR EXISTS (
		        SELECT 1 FROM background_jobs j WHERE j.schedule_id = s.id AND j.status = 'running'))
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
		var zone *string
		if err := rows.Scan(&c.ID, &c.RunAt, &zone, &raw); err != nil {
			return nil, fmt.Errorf("read planned changes: %w", err)
		}
		c.Timezone, c.Date = plannedDate(c.RunAt, zone)
		if err := json.Unmarshal(raw, &c.Params); err != nil {
			slog.Warn("geodata: a planned change has params of another shape", "schedule", c.ID, "error", err)
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DiscardPlannedChange deletes the pending planned change with schedule id
// id. The schedule row is locked first, so the engine cannot claim it
// meanwhile. ErrPlannedChangeRunning while a run of it is active (the run
// applies the change and notifies; deleting the row would not stop it).
// ErrPlannedChangeNotFound for an id that is not a schedule of
// geodata.change_area created by an admin (a schedule of another task is
// never touched), or one without a pending change: a change that ran
// stays in the history.
func DiscardPlannedChange(ctx context.Context, db DB, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return ErrPlannedChangeNotFound
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var pending, retired bool
		err := tx.QueryRow(ctx, `
			SELECT enabled OR disabled_run_requested_at IS NOT NULL, retired FROM task_schedules
			 WHERE id = $1::uuid AND task_key = $2 AND scope = $3 AND builtin_key IS NULL
			   FOR UPDATE`, id, ChangeAreaKey, tasks.ScopeSystem).Scan(&pending, &retired)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPlannedChangeNotFound
		}
		if err != nil {
			return fmt.Errorf("discard planned change %s: %w", id, err)
		}
		running, err := tasks.ActiveRunID(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("discard planned change %s: %w", id, err)
		}
		if running != nil {
			return ErrPlannedChangeRunning
		}
		if !pending || retired {
			return ErrPlannedChangeNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM task_schedules WHERE id = $1::uuid`, id); err != nil {
			return fmt.Errorf("discard planned change %s: %w", id, err)
		}
		return nil
	})
}

// plannedDate returns the zone a planned change was stored with and its
// planned day in that zone; a missing or unknown zone reads as UTC.
func plannedDate(runAt time.Time, zone *string) (string, string) {
	name := "UTC"
	if zone != nil && *zone != "" {
		name = *zone
	}
	name, loc := timezone.Resolve(name)
	return name, runAt.In(loc).Format(time.DateOnly)
}
