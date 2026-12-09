package geodata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ChangeAreaKey is the task key of geodata.change_area: a planned change of
// one area, run by a once schedule at the planned time.
const ChangeAreaKey = "geodata.change_area"

const (
	// changeAreaMaxRuntime bounds a run: it edits one row.
	changeAreaMaxRuntime = 15 * time.Minute
	// changeAreaWorkingRetry is the wait before a planned removal is tried
	// again while a run is applying the area.
	changeAreaWorkingRetry = 10 * time.Minute
)

// changeAreaRetry is the backoff after a failed attempt (a database error,
// for example); a change the rules refuse is not retried.
var changeAreaRetry = []time.Duration{5 * time.Minute, 30 * time.Minute}

// Skip reasons of geodata.change_area (background_jobs metadata
// skip_reason, task_schedules.last_error).
const (
	// SkipAreaGone: the area no longer exists, or another area was added
	// under its id since the change was planned. Final.
	SkipAreaGone = "area_gone"
	// SkipAreaDeleting: the area waits for its removal. Final.
	SkipAreaDeleting = "area_deleting"
	// SkipAreaWorking: a planned removal while a run applies the area; tried
	// again after changeAreaWorkingRetry.
	SkipAreaWorking = "area_working"
)

// Notification keys and category of a planned change; params {label,
// add_features, remove_features, auto_update, delete, reason}.
const (
	NotifyPlannedChangeApplied = "notifications.geodata.plannedChangeApplied"
	NotifyPlannedChangeSkipped = "notifications.geodata.plannedChangeSkipped"
	NotificationCategory       = "geodata"
)

// CodeNothingPlanned rejects planned-change params that change nothing.
const CodeNothingPlanned = "nothing_planned"

// ChangeAreaParams are the params of a geodata.change_area schedule. The
// change is bound to the area created at AreaCreatedAt: area ids are reused
// (a catalogue area's id is its region id), and a plan must not apply to an
// area added again after the planned one was deleted. The features are a
// change of the stored set (EditRequest), so that edits made between
// planning and the run stay.
type ChangeAreaParams struct {
	AreaID        string    `json:"area_id"`
	AreaCreatedAt time.Time `json:"area_created_at"`
	// Label is the area's label when the change was planned; the
	// notifications use it when the area is gone.
	Label          string    `json:"label,omitempty"`
	AddFeatures    []Feature `json:"add_features,omitempty"`
	RemoveFeatures []Feature `json:"remove_features,omitempty"`
	AutoUpdate     *bool     `json:"auto_update,omitempty"`
	Delete         bool      `json:"delete,omitempty"`
	// Confirmed is the admin's confirmation, given when planning, of a
	// removal of the area or of its map data.
	Confirmed bool `json:"confirmed,omitempty"`
}

// ParseChangeAreaParams parses and checks the params of a planned change:
// a valid area id and creation time; known features without repeats, none
// both added and removed; a removal of the area alone (no other change);
// at least one change (an *AreaError CodeNothingPlanned otherwise); the
// confirmation for a removal of the area or of osm_data (ErrConfirmRequired
// otherwise). Feature errors are *FeatureError, others wrap ErrInvalidArea.
// Unknown fields are refused. Whether the features are offered is checked
// when the change runs.
func ParseChangeAreaParams(raw json.RawMessage) (ChangeAreaParams, error) {
	var p ChangeAreaParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return ChangeAreaParams{}, fmt.Errorf("%w: planned change params: %v", ErrInvalidArea, err)
	}
	if !ValidID(p.AreaID) {
		return ChangeAreaParams{}, fmt.Errorf("%w: planned change for area %q", ErrInvalidArea, p.AreaID)
	}
	if p.AreaCreatedAt.IsZero() {
		return ChangeAreaParams{}, fmt.Errorf("%w: planned change without area_created_at", ErrInvalidArea)
	}
	add, err := ParseFeatures(FeatureStrings(p.AddFeatures))
	if err != nil {
		return ChangeAreaParams{}, err
	}
	remove, err := ParseFeatures(FeatureStrings(p.RemoveFeatures))
	if err != nil {
		return ChangeAreaParams{}, err
	}
	for _, f := range add {
		if slices.Contains(remove, f) {
			return ChangeAreaParams{}, &FeatureError{Code: CodeDuplicateFeature, Feature: f}
		}
	}
	p.AddFeatures, p.RemoveFeatures = nilIfEmpty(add), nilIfEmpty(remove)
	if p.Delete && (len(add) > 0 || len(remove) > 0 || p.AutoUpdate != nil) {
		return ChangeAreaParams{}, fmt.Errorf("%w: a planned removal cannot change the area as well", ErrInvalidArea)
	}
	if !p.Delete && len(add) == 0 && len(remove) == 0 && p.AutoUpdate == nil {
		return ChangeAreaParams{}, &AreaError{Code: CodeNothingPlanned, Message: "the planned change changes nothing"}
	}
	if (p.Delete || slices.Contains(remove, FeatureOSMData)) && !p.Confirmed {
		return ChangeAreaParams{}, ErrConfirmRequired
	}
	return p, nil
}

func nilIfEmpty(fs []Feature) []Feature {
	if len(fs) == 0 {
		return nil
	}
	return fs
}

// editRequest is the edit the params ask for (not for a removal).
func (p ChangeAreaParams) editRequest() EditRequest {
	return EditRequest{
		AddFeatures:      FeatureStrings(p.AddFeatures),
		RemoveFeatures:   FeatureStrings(p.RemoveFeatures),
		AutoUpdate:       p.AutoUpdate,
		ConfirmRemoveOSM: p.Confirmed,
	}
}

// notificationParams are the params of a planned-change notification.
// reason is empty for an applied change.
func (p ChangeAreaParams) notificationParams(label, reason string) map[string]any {
	params := map[string]any{
		"label":           label,
		"add_features":    FeatureStrings(p.AddFeatures),
		"remove_features": FeatureStrings(p.RemoveFeatures),
		"auto_update":     nil,
		"delete":          p.Delete,
		"reason":          nil,
	}
	if p.AutoUpdate != nil {
		params["auto_update"] = *p.AutoUpdate
	}
	if reason != "" {
		params["reason"] = reason
	}
	return params
}

// ChangeAreaConfig wires an AreaChanger. DB is required.
type ChangeAreaConfig struct {
	DB DB
	// Configured is capabilities' Configured lookup: a feature the area
	// gains must be offered (nil skips the check).
	Configured func(capability string) bool
	// RequestRun requests a run of geodata.reconcile; defaults to
	// tasks.RequestRun of its built-in schedule.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) error
}

// AreaChanger is the run of geodata.change_area.
type AreaChanger struct {
	cfg ChangeAreaConfig
}

// NewAreaChanger returns a changer; missing hooks get their defaults.
func NewAreaChanger(cfg ChangeAreaConfig) *AreaChanger {
	if cfg.RequestRun == nil {
		cfg.RequestRun = requestReconcile
	}
	return &AreaChanger{cfg: cfg}
}

// ChangeAreaDefinition returns the catalogue entry of geodata.change_area:
// it edits or removes one area as the API would, without the manual marker,
// and requests an automatic run of geodata.reconcile. No resource: it only
// edits rows. It has no built-in schedule; planned changes create once
// schedules with ChangeAreaParams. Admins may give it once schedules only:
// a change applied in every period would notify every admin each time.
func ChangeAreaDefinition(c *AreaChanger, gate *AdoptionGate) tasks.Definition {
	return tasks.Definition{
		Key:           ChangeAreaKey,
		Scope:         tasks.ScopeSystem,
		Locality:      tasks.Cluster,
		Resource:      tasks.ResourceNone,
		MaxRuntime:    changeAreaMaxRuntime,
		Retry:         changeAreaRetry,
		Enabled:       gate.Enabled,
		DisabledCode:  DisabledNotAdopted,
		Requests:      []string{ReconcileKey},
		ScheduleKinds: []string{tasks.KindOnce},
		ValidateParams: func(raw json.RawMessage) error {
			_, err := ParseChangeAreaParams(raw)
			return err
		},
		Run: c.Run,
	}
}

// Run applies the planned change. A missing area, or one added again under
// the same id, ends the run as skipped for good (SkipAreaGone), as does an
// area that waits for its removal (SkipAreaDeleting); both notify the
// admins. A planned removal while a run applies the area is skipped and
// tried again later (SkipAreaWorking, no notification). Otherwise the area
// is edited through EditArea, or its removal requested through
// RequestDelete, as an automatic action; the admins are notified in the same
// transaction, and a run of geodata.reconcile is requested when work is
// pending. A change the rules refuse (a feature no longer offered, a broken
// requirement) fails without retry; the engine notifies the admins of the
// failure.
func (c *AreaChanger) Run(ctx context.Context, rc tasks.RunContext) error {
	p, err := ParseChangeAreaParams(rc.Params)
	if err != nil {
		return tasks.PermanentError(fmt.Errorf("planned change: %w", err))
	}
	db := c.cfg.DB
	label := p.Label
	if label == "" {
		label = p.AreaID
	}
	cur, err := GetArea(ctx, db, p.AreaID)
	switch {
	case errors.Is(err, ErrNotFound):
		return c.skip(ctx, p, label, SkipAreaGone)
	case err != nil:
		return err
	}
	if !cur.CreatedAt.Equal(p.AreaCreatedAt) {
		return c.skip(ctx, p, label, SkipAreaGone)
	}
	label = cur.Label
	if cur.HasOp(OpDelete) {
		return c.skip(ctx, p, label, SkipAreaDeleting)
	}

	opts := ActionOptions{Automatic: true, CreatedAt: &p.AreaCreatedAt}
	var a Area
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var err error
		if p.Delete {
			a, err = RequestDelete(ctx, tx, p.AreaID, opts)
		} else {
			a, err = EditArea(ctx, tx, p.AreaID, p.editRequest(), c.cfg.Configured, opts)
		}
		if err != nil {
			return err
		}
		_, err = database.NotifyAdminsKeyed(ctx, tx, NotificationCategory,
			"Geplante Änderung ausgeführt: "+a.Label, "", NotifyPlannedChangeApplied, p.notificationParams(a.Label, ""))
		return err
	})
	switch {
	case errors.Is(err, ErrNotFound):
		return c.skip(ctx, p, label, SkipAreaGone)
	case errors.Is(err, ErrAreaDeleting):
		return c.skip(ctx, p, label, SkipAreaDeleting)
	case errors.Is(err, ErrAreaWorking):
		slog.Info("geodata: planned change waits for the run applying the area", "area", p.AreaID)
		return &tasks.SkippedError{Reason: SkipAreaWorking, RetryAfter: changeAreaWorkingRetry}
	case refusedChange(err):
		return tasks.PermanentError(fmt.Errorf("planned change of area %s: %w", p.AreaID, err))
	case err != nil:
		return err
	}
	slog.Info("geodata: planned change applied", "area", p.AreaID, "delete", p.Delete,
		"add", p.AddFeatures, "remove", p.RemoveFeatures)
	if (p.Delete || len(p.AddFeatures) > 0 || len(p.RemoveFeatures) > 0) && a.Pending() {
		// The change is stored: a failed request is logged only, the daily
		// run of the schedule applies the area.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if err := c.cfg.RequestRun(rctx, tasks.Automatic); err != nil {
			slog.Warn("geodata: requesting a run after a planned change failed", "area", p.AreaID, "error", err)
		}
	}
	return nil
}

// refusedChange reports whether err is a refusal of the change by the rules
// of areas, which trying again cannot cure.
func refusedChange(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*FeatureError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*CategoryError](err); ok {
		return true
	}
	return errors.Is(err, ErrConfirmRequired) || errors.Is(err, ErrInvalidArea)
}

// skip notifies the admins that the planned change was skipped for reason
// and ends the run as skipped for good.
func (c *AreaChanger) skip(ctx context.Context, p ChangeAreaParams, label, reason string) error {
	if _, err := database.NotifyAdminsKeyed(ctx, c.cfg.DB, NotificationCategory,
		"Geplante Änderung übersprungen: "+label, "", NotifyPlannedChangeSkipped,
		p.notificationParams(label, reason)); err != nil {
		return err
	}
	slog.Info("geodata: planned change skipped", "area", p.AreaID, "reason", reason)
	return &tasks.SkippedError{Reason: reason, Final: true}
}
