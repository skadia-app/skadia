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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ChangeAreaKey is the task key of geodata.change_area: a planned change of
// one area, run by a once schedule at the planned time.
const ChangeAreaKey = "geodata.change_area"

// changeAreaMaxRuntime bounds a run: it edits one row.
const changeAreaMaxRuntime = 15 * time.Minute

// changeAreaWorkingRetry are the waits before a planned removal is tried
// again while a run is applying the area: after the first skip, the second,
// and so on; the last one repeats. A geodata run can take hours, so the
// waits grow instead of adding a skipped run every few minutes.
var changeAreaWorkingRetry = []time.Duration{10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}

// workingRetryAfter is the wait after the skip that follows skipped earlier
// area_working skips of the same planned change.
func workingRetryAfter(skipped int) time.Duration {
	return changeAreaWorkingRetry[min(max(skipped, 0), len(changeAreaWorkingRetry)-1)]
}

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
	// again after workingRetryAfter.
	SkipAreaWorking = "area_working"
)

// Notification keys and category of a planned change. Every one names the
// area with {label, area_id, kind, region_id, iso, label_default} (kind and
// region_id null when unknown; region_id, iso and label_default name the
// catalogue region of a catalogue area as the area view does, so that the
// area can be shown by its localized name while it keeps the default
// label). Applied and skipped add
// {add_features, remove_features, auto_update, offline_detail, delete,
// reason}; applied carries the effective change (what the area did not have
// or keep already; auto_update and offline_detail null when unchanged) and
// run_requested (whether a run to apply the area, of geodata.reconcile or
// of geodata.offline_map, was requested). Failed carries the params of
// MessagePlannedChangeRefused.
const (
	NotifyPlannedChangeApplied = "notifications.geodata.plannedChangeApplied"
	NotifyPlannedChangeSkipped = "notifications.geodata.plannedChangeSkipped"
	NotifyPlannedChangeFailed  = "notifications.geodata.plannedChangeFailed"
	NotificationCategory       = "geodata"
)

// MessagePlannedChangeRefused is the message of a run whose planned change
// the rules of areas refused; params {label, area_id, kind, region_id,
// iso, label_default, reason, feature, requires}: reason is the code the API answers for the
// same edit (requirement_missing, feature_not_offered, no_feature, …),
// feature and requires those of a feature refusal, else null.
const MessagePlannedChangeRefused = "geodata.errors.planned_change_refused"

// appliedMarker is the background_jobs metadata key a run sets, in the
// transaction that applies its planned change, so that a retry of the same
// schedule does not apply and report the change again.
const appliedMarker = "planned_change_applied"

// CodeNothingPlanned rejects planned-change params that change nothing.
const CodeNothingPlanned = "nothing_planned"

// ChangeAreaParams are the params of a geodata.change_area schedule. The
// change is bound to the area created at AreaCreatedAt: area ids are reused
// (a catalogue area's id is its region id), and a plan must not apply to an
// area added again after the planned one was deleted. The features are a
// change of the stored set (EditRequest), so that edits made between
// planning and the run stay. OfflineDetail sets the detail of offline_map;
// it is valid only when the change adds offline_map or the area has it,
// and a planned change never confirms the replacement of the manually
// placed basemap archive (CodeOfflineLegacyConfirmRequired then refuses it).
type ChangeAreaParams struct {
	AreaID        string    `json:"area_id"`
	AreaCreatedAt time.Time `json:"area_created_at"`
	// Label and Kind are the area's label and kind when the change was
	// planned; the notifications use them when the area is gone.
	Label          string    `json:"label,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	AddFeatures    []Feature `json:"add_features,omitempty"`
	RemoveFeatures []Feature `json:"remove_features,omitempty"`
	AutoUpdate     *bool     `json:"auto_update,omitempty"`
	OfflineDetail  *int      `json:"offline_detail,omitempty"`
	Delete         bool      `json:"delete,omitempty"`
	// Confirmed is the admin's confirmation, given when planning, of a
	// removal of the area or of its map data.
	Confirmed bool `json:"confirmed,omitempty"`
}

// ParseChangeAreaParams parses and checks the params of a planned change:
// a valid area id and creation time; known features without repeats, none
// both added and removed; an offline detail within MinOfflineDetail to
// MaxOfflineDetail and not with a removal of offline_map
// (CodeOfflineDetailInvalid, CodeOfflineDetailWithoutFeature); a removal of
// the area alone (no other change); at least one change, the detail alone
// counting as one (an *AreaError CodeNothingPlanned otherwise); the
// confirmation for a removal of the area or of osm_data (ErrConfirmRequired
// otherwise). Feature errors are *FeatureError, others wrap ErrInvalidArea.
// Unknown fields are refused. Whether the features are offered, and whether
// the area has offline_map for a detail, is checked when the change runs.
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
	if p.Kind != "" && p.Kind != AreaKindCatalog && p.Kind != AreaKindBBox {
		return ChangeAreaParams{}, fmt.Errorf("%w: planned change for an area of kind %q", ErrInvalidArea, p.Kind)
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
	if err := checkOfflineDetail(p.OfflineDetail); err != nil {
		return ChangeAreaParams{}, err
	}
	if p.OfflineDetail != nil && slices.Contains(remove, FeatureOfflineMap) {
		return ChangeAreaParams{}, errOfflineDetailWithoutFeature()
	}
	if p.Delete && (len(add) > 0 || len(remove) > 0 || p.AutoUpdate != nil || p.OfflineDetail != nil) {
		return ChangeAreaParams{}, fmt.Errorf("%w: a planned removal cannot change the area as well", ErrInvalidArea)
	}
	if !p.Delete && len(add) == 0 && len(remove) == 0 && p.AutoUpdate == nil && p.OfflineDetail == nil {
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
		OfflineMaxZoom:   p.OfflineDetail,
	}
}

// changeSubject is the area a planned change applies to, as its
// notifications and messages name it.
type changeSubject struct {
	label, areaID, kind string
}

// subject names the area of p as planned: its label and kind. Without a
// planned label a catalogue area is named by its region's default label,
// any other area by its id.
func (p ChangeAreaParams) subject() changeSubject {
	label := p.Label
	if label == "" {
		label = p.AreaID
		if r, ok := subjectRegion(p.AreaID, p.Kind); ok {
			label = r.Label
		}
	}
	return changeSubject{label: label, areaID: p.AreaID, kind: p.Kind}
}

// subjectRegion is the catalogue region of a catalogue area.
func subjectRegion(areaID, kind string) (osm.Region, bool) {
	if kind != AreaKindCatalog {
		return osm.Region{}, false
	}
	return osm.RegionByID(areaID)
}

// of names the area as it is now.
func (s changeSubject) of(a Area) changeSubject {
	return changeSubject{label: a.Label, areaID: a.ID, kind: a.Kind}
}

// params returns {label, area_id, kind, region_id, iso, label_default},
// the naming fields of the area view: region_id, iso and label_default
// (the label is the region's default, not one an admin gave) come from the
// catalogue region of a catalogue area; null, [] and false without one.
func (s changeSubject) params() map[string]any {
	params := map[string]any{"label": s.label, "area_id": s.areaID, "kind": nil, "region_id": nil,
		"iso": []string{}, "label_default": false}
	if s.kind != "" {
		params["kind"] = s.kind
	}
	if r, ok := subjectRegion(s.areaID, s.kind); ok {
		params["region_id"] = r.ID
		params["label_default"] = r.IsDefaultLabel(s.label)
		if r.ISO != nil {
			params["iso"] = slices.Clone(r.ISO)
		}
	}
	return params
}

// changeDelta is a change of an area's features, automatic updates and
// offline detail.
type changeDelta struct {
	add, remove   []Feature
	autoUpdate    *bool
	offlineDetail *int
	delete        bool
}

// planned is the change p asks for.
func (p ChangeAreaParams) planned() changeDelta {
	return changeDelta{add: p.AddFeatures, remove: p.RemoveFeatures, autoUpdate: p.AutoUpdate,
		offlineDetail: p.OfflineDetail, delete: p.Delete}
}

// effectiveDelta is the change from before to after: the features after
// gained and lost, automatic updates and the offline detail when they
// changed (a detail that went away with offline_map is no detail change),
// and the removal.
func effectiveDelta(before, after Area, removal bool) changeDelta {
	d := changeDelta{delete: removal}
	for _, f := range after.Features {
		if !before.HasFeature(f) {
			d.add = append(d.add, f)
		}
	}
	for _, f := range before.Features {
		if !after.HasFeature(f) {
			d.remove = append(d.remove, f)
		}
	}
	if before.AutoUpdate != after.AutoUpdate {
		d.autoUpdate = new(after.AutoUpdate)
	}
	if after.OfflineMaxZoom != nil && !sameDetail(before.OfflineMaxZoom, after.OfflineMaxZoom) {
		d.offlineDetail = new(*after.OfflineMaxZoom)
	}
	return d
}

// changesFeatures reports whether d adds or removes features or the area.
func (d changeDelta) changesFeatures() bool {
	return d.delete || len(d.add) > 0 || len(d.remove) > 0
}

// notificationParams are the params of an applied or skipped notification
// about subject s with change d. reason is empty for an applied change.
func (d changeDelta) notificationParams(s changeSubject, reason string) map[string]any {
	params := s.params()
	params["add_features"] = FeatureStrings(d.add)
	params["remove_features"] = FeatureStrings(d.remove)
	params["auto_update"] = nil
	params["offline_detail"] = nil
	params["delete"] = d.delete
	params["reason"] = nil
	if d.autoUpdate != nil {
		params["auto_update"] = *d.autoUpdate
	}
	if d.offlineDetail != nil {
		params["offline_detail"] = *d.offlineDetail
	}
	if reason != "" {
		params["reason"] = reason
	}
	return params
}

// refusalParams are the params of MessagePlannedChangeRefused and
// NotifyPlannedChangeFailed for subject s refused with err.
func refusalParams(s changeSubject, err error) map[string]any {
	params := s.params()
	params["reason"] = refusalReason(err)
	params["feature"] = nil
	params["requires"] = nil
	if fe, ok := errors.AsType[*FeatureError](err); ok {
		if fe.Feature != "" {
			params["feature"] = string(fe.Feature)
		}
		if fe.Requires != "" {
			params["requires"] = string(fe.Requires)
		}
	}
	return params
}

// Reasons of refusals that carry no code of their own; the API answers the
// same codes for the same edit.
const (
	refusalConfirmRequired = "confirm_required"
	refusalInvalidArea     = "invalid_area"
)

// refusalReason is the code of a refusal (refusedChange).
func refusalReason(err error) string {
	if fe, ok := errors.AsType[*FeatureError](err); ok {
		return fe.Code
	}
	if ae, ok := errors.AsType[*AreaError](err); ok && ae.Code != "" {
		return ae.Code
	}
	if ce, ok := errors.AsType[*CategoryError](err); ok {
		return ce.Code
	}
	if errors.Is(err, ErrConfirmRequired) {
		return refusalConfirmRequired
	}
	return refusalInvalidArea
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
	// RequestOfflineRun requests a run of geodata.offline_map; defaults to
	// tasks.RequestRun of its built-in schedule.
	RequestOfflineRun func(ctx context.Context, mode tasks.RequestMode) error
	// OfflineGate returns the state an area gaining offline_map is checked
	// against (ActionOptions.Offline: worker state, legacy archive); nil
	// skips those checks.
	OfflineGate func(ctx context.Context) (*OfflineGate, error)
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
	if cfg.RequestOfflineRun == nil {
		cfg.RequestOfflineRun = func(ctx context.Context, mode tasks.RequestMode) error {
			_, err := tasks.RequestRun(ctx, OfflineMapKey, mode)
			return err
		}
	}
	return &AreaChanger{cfg: cfg}
}

// ChangeAreaDefinition returns the catalogue entry of geodata.change_area:
// it edits or removes one area as the API would, without the manual marker,
// and requests an automatic run of geodata.reconcile and, when the offline
// map is touched, of geodata.offline_map. No resource: it only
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
		Requests:      []string{ReconcileKey, OfflineMapKey},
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
// tried again later, at growing intervals (SkipAreaWorking, no
// notification). Otherwise the area is edited through EditArea, or its
// removal requested through RequestDelete, as an automatic action; the
// admins are notified of the effective change and the run is marked as
// having applied it, all in the same transaction, and a run of
// geodata.reconcile is requested when the change left it work, one of
// geodata.offline_map when it touched the offline map. A retry of a run
// whose change was committed (its completion failed after the commit)
// finds the mark and ends without applying or notifying again. A change
// the rules refuse (a feature no longer offered, a broken requirement)
// fails without retry: the run's message and one notification of the
// admins name the refusal, and the engine sends no generic one.
func (c *AreaChanger) Run(ctx context.Context, rc tasks.RunContext) error {
	p, err := ParseChangeAreaParams(rc.Params)
	if err != nil {
		return tasks.PermanentError(fmt.Errorf("planned change: %w", err))
	}
	db := c.cfg.DB
	prior, err := priorRunsOf(ctx, db, rc.JobID)
	if err != nil {
		return err
	}
	if prior.applied {
		slog.Info("geodata: planned change was applied by an earlier attempt", "area", p.AreaID)
		return nil
	}
	subject := p.subject()
	cur, err := GetArea(ctx, db, p.AreaID)
	switch {
	case errors.Is(err, ErrNotFound):
		return c.skip(ctx, p, subject, SkipAreaGone)
	case err != nil:
		return err
	}
	if !cur.CreatedAt.Equal(p.AreaCreatedAt) {
		return c.skip(ctx, p, subject, SkipAreaGone)
	}
	subject = subject.of(cur)
	if cur.HasOp(OpDelete) {
		return c.skip(ctx, p, subject, SkipAreaDeleting)
	}

	var gate *OfflineGate
	if c.cfg.OfflineGate != nil {
		if gate, err = c.cfg.OfflineGate(ctx); err != nil {
			return fmt.Errorf("planned change: offline map state: %w", err)
		}
	}
	var (
		a            Area
		delta        changeDelta
		effect       ActionEffect
		runRequested bool
	)
	opts := ActionOptions{Automatic: true, CreatedAt: &p.AreaCreatedAt, Offline: gate, Effect: &effect}
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		before, err := GetAreaForUpdate(ctx, tx, p.AreaID)
		if err != nil {
			return err
		}
		if p.Delete {
			a, err = RequestDelete(ctx, tx, p.AreaID, opts)
		} else {
			a, err = EditArea(ctx, tx, p.AreaID, p.editRequest(), c.cfg.Configured, opts)
		}
		if err != nil {
			return err
		}
		delta = effectiveDelta(before, a, p.Delete)
		effect.Reconcile = effect.Reconcile && delta.changesFeatures()
		runRequested = effect.Reconcile || effect.Offline
		params := delta.notificationParams(subject.of(a), "")
		params["run_requested"] = runRequested
		if _, err := database.NotifyAdminsKeyed(ctx, tx, NotificationCategory,
			"Planned change applied: "+a.Label, "", NotifyPlannedChangeApplied, params); err != nil {
			return err
		}
		return markApplied(ctx, tx, rc.JobID)
	})
	switch {
	case errors.Is(err, ErrNotFound):
		return c.skip(ctx, p, subject, SkipAreaGone)
	case errors.Is(err, ErrAreaDeleting):
		return c.skip(ctx, p, subject, SkipAreaDeleting)
	case errors.Is(err, ErrAreaWorking):
		wait := workingRetryAfter(prior.workingSkips)
		slog.Info("geodata: planned change waits for the run applying the area", "area", p.AreaID, "retry_in", wait)
		return &tasks.SkippedError{Reason: SkipAreaWorking, RetryAfter: wait}
	case refusedChange(err):
		return c.refuse(ctx, rc, p, subject, err)
	case err != nil:
		return err
	}
	slog.Info("geodata: planned change applied", "area", p.AreaID, "delete", p.Delete,
		"add", delta.add, "remove", delta.remove, "offline_detail", delta.offlineDetail,
		"run_requested", runRequested)
	if runRequested {
		// The change is stored: a failed request is logged only, the daily
		// run of the schedule applies the area.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if effect.Reconcile {
			if err := c.cfg.RequestRun(rctx, tasks.Automatic); err != nil {
				slog.Warn("geodata: requesting a run after a planned change failed", "area", p.AreaID, "error", err)
			}
		}
		if effect.Offline {
			if err := c.cfg.RequestOfflineRun(rctx, tasks.Automatic); err != nil {
				slog.Warn("geodata: requesting an offline map run after a planned change failed",
					"area", p.AreaID, "error", err)
			}
		}
	}
	return nil
}

// priorRuns is what earlier runs of the same schedule left.
type priorRuns struct {
	// applied: one of them applied the change (appliedMarker).
	applied bool
	// workingSkips counts the area_working skips among them.
	workingSkips int
}

// priorRunsOf reads the earlier runs of the schedule of run jobID. A run
// without a row or schedule (a run started outside the engine) has none.
func priorRunsOf(ctx context.Context, q Querier, jobID string) (priorRuns, error) {
	var out priorRuns
	if _, err := uuid.Parse(jobID); err != nil {
		return out, nil
	}
	if err := q.QueryRow(ctx, `
		SELECT COALESCE(bool_or(b.metadata->'`+appliedMarker+`' = 'true'::jsonb), false),
		       count(*) FILTER (WHERE b.metadata->>'skip_reason' = $2)
		  FROM background_jobs me
		  JOIN background_jobs b ON b.schedule_id = me.schedule_id AND b.id <> me.id
		 WHERE me.id = $1::uuid`, jobID, SkipAreaWorking).Scan(&out.applied, &out.workingSkips); err != nil {
		return priorRuns{}, fmt.Errorf("read earlier runs of the planned change: %w", err)
	}
	return out, nil
}

// markApplied marks run jobID, in the transaction tx that applies its
// change, as having applied it (appliedMarker).
func markApplied(ctx context.Context, tx pgx.Tx, jobID string) error {
	if _, err := uuid.Parse(jobID); err != nil {
		return nil
	}
	return dbaccount.InSystem(ctx, tx, dbaccount.Jobs, func(ctx context.Context) error {
		if _, err := tx.Exec(ctx, `
		UPDATE background_jobs SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object($2::text, true)
		 WHERE id = $1::uuid`, jobID, appliedMarker); err != nil {
			return fmt.Errorf("mark the planned change applied: %w", err)
		}
		return nil
	})
}

// refuse ends the run of a change the rules refused (err): it sets the
// run's message MessagePlannedChangeRefused and notifies the admins once
// with the same params, and fails without retry. When the notification
// cannot be stored the engine's generic failure notification stands in.
func (c *AreaChanger) refuse(ctx context.Context, rc tasks.RunContext, p ChangeAreaParams, s changeSubject, err error) error {
	failure := tasks.PermanentError(fmt.Errorf("planned change of area %s: %w", p.AreaID, err))
	params := refusalParams(s, err)
	if rc.Reporter != nil {
		rc.Reporter.SetMessage(MessagePlannedChangeRefused, params)
	}
	if _, nerr := database.NotifyAdminsKeyed(ctx, c.cfg.DB, NotificationCategory,
		"Planned change refused: "+s.label, "", NotifyPlannedChangeFailed, params); nerr != nil {
		slog.Warn("geodata: notifying the admins of a refused planned change failed", "area", p.AreaID, "error", nerr)
		return failure
	}
	slog.Info("geodata: planned change refused", "area", p.AreaID, "reason", params["reason"])
	return tasks.NotifiedError(failure)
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
func (c *AreaChanger) skip(ctx context.Context, p ChangeAreaParams, s changeSubject, reason string) error {
	if _, err := database.NotifyAdminsKeyed(ctx, c.cfg.DB, NotificationCategory,
		"Planned change skipped: "+s.label, "", NotifyPlannedChangeSkipped,
		p.planned().notificationParams(s, reason)); err != nil {
		return err
	}
	slog.Info("geodata: planned change skipped", "area", p.AreaID, "reason", reason)
	return &tasks.SkippedError{Reason: reason, Final: true}
}
