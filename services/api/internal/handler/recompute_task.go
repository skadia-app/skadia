package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The scheduled job that recomputes a user's activities (activities.recompute).
// Its params are a database.ReprocessFilter; the direct start of the
// Werkstatt page (RecomputeAllActivities) creates a run of it through the
// scheduler, and users may plan it once, on a calendar rhythm, after map
// updates (event geodata.changed) or without a timing of its own, started
// by their rules or by hand (manual).
const (
	// RecomputeTaskKey is the catalogue key of the bulk recompute.
	RecomputeTaskKey = "activities.recompute"
	// RecomputeEventKey is the event an event schedule of the bulk
	// recompute follows: the map data of some areas changed. Its payload is
	// {"bboxes": [[minLon, minLat, maxLon, maxLat], …]}.
	RecomputeEventKey = "geodata.changed"

	recomputeAllJobType = "activity_recompute_all"

	recomputeMaxRuntime       = 12 * time.Hour
	recomputeMinInterval      = 7 * 24 * time.Hour
	recomputeEventMinInterval = 24 * time.Hour

	// recomputeMaxBBoxes and recomputeMaxIDs bound the params a user may
	// store in a schedule.
	recomputeMaxBBoxes = 50
	recomputeMaxIDs    = 5000
	// recomputeMaxBodyBytes bounds the body of a direct start; 5,000 ids
	// and 50 boxes need about 200 KiB.
	recomputeMaxBodyBytes = 1 << 20

	// Run messages (i18n keys) of the bulk recompute.
	recomputeMsgDone             = "workshopOperations.reprocess.run.done"
	recomputeMsgTooManyFailures  = "workshopOperations.reprocess.run.tooManyFailures"
	recomputeMsgScopeUnavailable = "workshopOperations.reprocess.run.scopeUnavailable"

	// Reasons of a run that ended without work (final skips).
	recomputeSkipNoMatchingScope      = "no_matching_scope"
	recomputeSkipNoMatchingActivities = "no_matching_activities"
)

var recomputeRetry = []time.Duration{time.Hour}

// RecomputeTaskDefinition returns the catalogue entry of the bulk recompute
// (activities.recompute), run by this handler. The API registers it with
// tasks.Register at start-up.
//
// A run lists the owner's activities by the filter of its params, recomputes
// them with RECOMPUTE_WORKERS workers and ends with the message
// workshopOperations.reprocess.run.done {processed, failed, total}. It fails
// without a retry when more than 10 % of the activities failed
// (…run.tooManyFailures) or when a scope its params name needs a feature
// this server cannot serve (…run.scopeUnavailable); params that name no
// scope recompute every scope the server can serve at run time. A run that
// follows a map update recomputes only the map-data scopes of the schedule
// and only the activities in the changed areas, and is skipped for good
// when no such scope is left or no activity lies in those areas. A run
// stopped at its 12 h limit fails for good (engine code timeout; a retry
// would start the same list again and take as long). Any other failure is
// retried once an hour later; an interrupted run starts its list again.
func (h *Handler) RecomputeTaskDefinition() tasks.Definition {
	return tasks.Definition{
		Key:              RecomputeTaskKey,
		JobType:          recomputeAllJobType,
		Scope:            tasks.ScopeUser,
		Locality:         tasks.Cluster,
		Resource:         tasks.ResourceUserBulk,
		MaxRuntime:       recomputeMaxRuntime,
		Retry:            recomputeRetry,
		RetryInterrupted: true,
		TimeoutFinal:     true,
		UserSchedulable:  true,
		MinInterval:      recomputeMinInterval,
		EventMinInterval: recomputeEventMinInterval,
		EventKeys:        []string{RecomputeEventKey},
		ScheduleKinds:    []string{tasks.KindOnce, tasks.KindCalendar, tasks.KindManual},
		VolumesFn:        h.recomputeVolumes,
		ValidateParams: func(raw json.RawMessage) error {
			_, err := parseRecomputeParams(raw)
			return err
		},
		Run: h.runRecomputeTask,
	}
}

// recomputeVolumes returns the shared volumes this worker needs for a bulk
// recompute, in the order of tasks.AllVolumes; the engine asks at every
// claim. A bulk recompute must give the same result whichever worker runs
// it:
//   - routing, when this process reads routing tiles: the track analysis
//     (surfaces, difficulty) prefers the tiles and falls back to another
//     match without them. A process reads tiles once they exist on its tile
//     directory (also when they appear after start-up), never with the
//     deployment profile core. When the installation has routing tiles
//     (geo_artifacts) but this process does not read them, it would compute
//     another result than the workers that do: the answer then wraps
//     tasks.ErrNotThisWorker and the schedule stays due for another worker.
//     An installation without routing tiles needs no tile volume at all.
//     The forest and the protected-area share of that other match are the
//     exception to the same result: they are measured in the coverage files
//     the running worker has loaded, and no volume is asked for them. A
//     worker without coverage for a track stores no share, which also
//     replaces one measured before.
//     The disk guard watches the tile volume of a worker that needs it,
//     although the run writes nothing there; it stops a run only below half
//     the reserve, an emergency for the whole host.
//   - library, when originals can be stored locally: every activity's
//     original is read through ShadowFS (loadOriginalActivityFile), which
//     serves a file stored with storage_backend 'local' from the library
//     directory, and the run refreshes the library paths of the activities
//     there (refreshActivityFilePathBestEffort). Local files exist whenever a
//     library directory is configured, also next to an object store (files
//     written before a switch of the storage backend). Without one every
//     original lives in the object store, which every worker reaches.
func (h *Handler) recomputeVolumes(ctx context.Context, tx pgx.Tx) ([]string, error) {
	if err := h.checkRoutingTiles(ctx, tx); err != nil {
		return nil, err
	}
	var vols []string
	if h.readsRoutingTiles() {
		vols = append(vols, tasks.VolumeRouting)
	}
	return append(vols, h.originalVolumes()...), nil
}

// originalVolumes returns the volume a worker needs to read and store originals.
func (h *Handler) originalVolumes() []string {
	if h.Config != nil && (h.Config.LibraryBasePath != "" || h.Config.StorageBackend == "local") {
		return []string{tasks.VolumeLibrary}
	}
	return nil
}

func (h *Handler) readsRoutingTiles() bool {
	return h.GraphManager != nil && h.GraphManager.Reader() != nil
}

// checkRoutingTiles returns an error that wraps tasks.ErrNotThisWorker when
// the installation has routing tiles that this process does not read: its
// track analysis would give another result than that of the processes that do.
func (h *Handler) checkRoutingTiles(ctx context.Context, tx pgx.Tx) error {
	if h.readsRoutingTiles() {
		return nil
	}
	installed, err := h.routingTilesInstalled(ctx, tx)
	if err == nil && installed {
		err = fmt.Errorf("%w: the installation has routing tiles that this process does not read", tasks.ErrNotThisWorker)
	}
	return err
}

// routingTilesInstalled reports whether the installation records a routing
// tile as present (geo_artifacts, shared by every process). Without a
// database it reports none.
func (h *Handler) routingTilesInstalled(ctx context.Context, tx pgx.Tx) (bool, error) {
	var q database.Querier = tx
	if tx == nil {
		if h.DB == nil || h.DB.Pool == nil {
			return false, nil
		}
		q, ctx = h.DB.Pool, dbaccount.System(ctx, dbaccount.Maps)
	}
	var installed bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM geo_artifacts WHERE kind = $1 AND state = 'present')`,
		string(geodata.KindRoutingTile)).Scan(&installed)
	if err != nil {
		return false, fmt.Errorf("read routing tile state: %w", err)
	}
	return installed, nil
}

// recomputeParams is the JSON shape of database.ReprocessFilter as a user
// sends it. Boxes are decoded as plain lists so that a box with more or
// fewer than four numbers is refused instead of being cut or padded.
type recomputeParams struct {
	SportTypes []string    `json:"sport_types"`
	Format     string      `json:"format"`
	Before     *time.Time  `json:"before"`
	After      *time.Time  `json:"after"`
	IDs        []string    `json:"ids"`
	Scope      []string    `json:"scope"`
	BBox       [][]float64 `json:"bbox"`
}

// parseRecomputeParams decodes and validates the params of a bulk recompute
// (a direct start's body or a schedule's params). Empty input and null are
// the empty filter (all activities, all scopes). Unknown keys, invalid
// scopes, more than recomputeMaxIDs ids, ids that are not UUIDs, more than
// recomputeMaxBBoxes boxes and invalid boxes are refused.
func parseRecomputeParams(raw []byte) (database.ReprocessFilter, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return database.ReprocessFilter{}, nil
	}
	var p recomputeParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return database.ReprocessFilter{}, fmt.Errorf("invalid filter: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return database.ReprocessFilter{}, errors.New("invalid filter: trailing data")
	}
	if _, err := parseRecomputeScopeValues(p.Scope); err != nil {
		return database.ReprocessFilter{}, err
	}
	if len(p.IDs) > recomputeMaxIDs {
		return database.ReprocessFilter{}, fmt.Errorf("invalid filter: at most %d ids", recomputeMaxIDs)
	}
	for _, id := range p.IDs {
		if _, err := uuid.Parse(id); err != nil {
			return database.ReprocessFilter{}, fmt.Errorf("invalid filter: id %q is not a UUID", id)
		}
	}
	if len(p.BBox) > recomputeMaxBBoxes {
		return database.ReprocessFilter{}, fmt.Errorf("invalid filter: at most %d boxes", recomputeMaxBBoxes)
	}
	boxes, err := parseRecomputeBBoxes(p.BBox)
	if err != nil {
		return database.ReprocessFilter{}, fmt.Errorf("invalid filter: %w", err)
	}
	return database.ReprocessFilter{
		SportTypes: p.SportTypes,
		Format:     p.Format,
		Before:     p.Before,
		After:      p.After,
		IDs:        p.IDs,
		Scope:      p.Scope,
		BBox:       boxes,
	}, nil
}

// parseRecomputeBBoxes checks boxes [minLon, minLat, maxLon, maxLat]:
// longitudes within −180…180, latitudes within −90…90, min below max (a box
// cannot cross the antimeridian).
func parseRecomputeBBoxes(in [][]float64) ([][4]float64, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([][4]float64, 0, len(in))
	for i, b := range in {
		if len(b) != 4 {
			return nil, fmt.Errorf("box %d needs 4 numbers [minLon, minLat, maxLon, maxLat]", i)
		}
		minLon, minLat, maxLon, maxLat := b[0], b[1], b[2], b[3]
		if minLon < -180 || maxLon > 180 || minLat < -90 || maxLat > 90 {
			return nil, fmt.Errorf("box %d lies outside −180…180 / −90…90", i)
		}
		if minLon >= maxLon || minLat >= maxLat {
			return nil, fmt.Errorf("box %d: min must be below max", i)
		}
		out = append(out, [4]float64{minLon, minLat, maxLon, maxLat})
	}
	return out, nil
}

// recomputeEvent is the payload of geodata.changed.
type recomputeEvent struct {
	BBoxes [][]float64 `json:"bboxes"`
}

// parseRecomputeEvent returns the changed areas of the run's event and
// whether the run follows an event at all. Keys other than bboxes are
// ignored; an event without boxes changed no area.
func parseRecomputeEvent(raw json.RawMessage) (boxes [][4]float64, isEvent bool, err error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false, nil
	}
	var ev recomputeEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, true, fmt.Errorf("invalid event payload: %w", err)
	}
	boxes, err = parseRecomputeBBoxes(ev.BBoxes)
	if err != nil {
		return nil, true, fmt.Errorf("invalid event payload: %w", err)
	}
	return boxes, true, nil
}

// runRecomputeTask is the Run of activities.recompute.
func (h *Handler) runRecomputeTask(ctx context.Context, rc tasks.RunContext) error {
	filter, err := parseRecomputeParams(rc.Params)
	if err != nil {
		return tasks.PermanentError(fmt.Errorf("recompute params: %w", err))
	}
	scope, err := parseRecomputeScopeValues(filter.Scope)
	if err != nil {
		return tasks.PermanentError(fmt.Errorf("recompute params: %w", err))
	}
	eventBoxes, isEvent, err := parseRecomputeEvent(rc.Event)
	if err != nil {
		return tasks.PermanentError(err)
	}
	plan, ok, err := h.recomputeRunPlan(ctx, scope, isEvent)
	if e, unavailable := errors.AsType[*featureUnavailableError](err); unavailable {
		// A scope the params name became unavailable: it would fail every
		// activity, so the run fails once with the reason instead. A failed
		// check says nothing about the scope: that run is tried again.
		rc.Reporter.SetMessage(recomputeMsgScopeUnavailable, map[string]any{"feature": e.key, "reason": e.reason})
		if e.reason != capabilities.ReasonCheckFailed {
			return tasks.PermanentError(err)
		}
	}
	if err != nil {
		return err
	}
	if !ok {
		return &tasks.SkippedError{Reason: recomputeSkipNoMatchingScope, Final: true}
	}
	if isEvent {
		if eventBoxes, err = h.boxesWithMapData(ctx, eventBoxes); err != nil {
			return err
		}
		var matched bool
		filter, matched, err = h.restrictRecomputeToBoxes(ctx, rc.UserID, filter, eventBoxes)
		if err != nil {
			return err
		}
		if !matched {
			return &tasks.SkippedError{Reason: recomputeSkipNoMatchingActivities, Final: true}
		}
	}
	processed, failed, err := h.runBulkRecompute(ctx, rc.UserID, filter, plan, rc.Reporter)
	if err != nil {
		return err
	}
	if processed+failed == 0 {
		if isEvent {
			return &tasks.SkippedError{Reason: recomputeSkipNoMatchingActivities, Final: true}
		}
		rc.Reporter.SetMessage(recomputeMsgDone, map[string]any{"processed": 0, "failed": 0, "total": 0})
	}
	return nil
}

// recomputeRunPlan returns what a run computes. Without named scopes that is
// everything the server can serve; named scopes it cannot serve make the run
// fail (planRecompute). A run that follows a map update keeps only the map-data
// scopes of that set, never falling back to all scopes. ok is false when no
// scope is left (a final skip).
func (h *Handler) recomputeRunPlan(ctx context.Context, named map[string]bool, isEvent bool) (plan recomputePlan, ok bool, err error) {
	if !isEvent {
		plan, err = h.planRecompute(ctx, named)
		return plan, err == nil, err
	}
	scope := geoRecomputeScope(named)
	if len(named) == 0 {
		everything, err := h.planRecompute(ctx, nil)
		if err != nil {
			return recomputePlan{}, false, err
		}
		for _, leaf := range everything.leftOut {
			delete(scope, leaf)
		}
	}
	if len(scope) == 0 {
		return recomputePlan{}, false, nil
	}
	plan, err = h.planRecompute(ctx, scope)
	return plan, err == nil, err
}

// boxesWithMapData keeps the boxes of areas that have map data now. An event
// can wait for a day: map data removed meanwhile would leave nothing to find,
// and the run would replace good results with empty ones. The box of another
// area that overlaps a removed one stays, if the event names it. An area moved
// meanwhile is reported again with its new box once that is loaded.
func (h *Handler) boxesWithMapData(ctx context.Context, boxes [][4]float64) ([][4]float64, error) {
	if len(boxes) == 0 {
		return nil, nil
	}
	areas, err := h.areasWithMapData(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(boxes, func(box [4]float64) bool {
		return !slices.ContainsFunc(areas, func(a geodata.Area) bool { return a.BBox.LonLat() == box })
	}), nil
}

// restrictRecomputeToBoxes narrows filter to activities that also lie in
// one of boxes (the areas of a map update). A filter without boxes of its
// own takes boxes as its box list; a filter with boxes of its own is
// resolved to its activities first, so that an activity must match both
// lists. ok is false when no activity can match.
func (h *Handler) restrictRecomputeToBoxes(ctx context.Context, userID string, filter database.ReprocessFilter, boxes [][4]float64) (out database.ReprocessFilter, ok bool, err error) {
	if len(boxes) == 0 {
		return filter, false, nil
	}
	if len(filter.BBox) == 0 {
		filter.BBox = boxes
		return filter, true, nil
	}
	ids, err := h.DB.ListActivityIDsFiltered(ctx, userID, &filter)
	if err != nil {
		return filter, false, fmt.Errorf("list activities: %w", err)
	}
	if len(ids) == 0 {
		return filter, false, nil
	}
	return database.ReprocessFilter{IDs: ids, Scope: filter.Scope, BBox: boxes}, true, nil
}

// tooManyRecomputeFailures is the failure rule of a bulk recompute: more
// than 10 % of its activities failed (exactly, without rounding: 2 of 19
// is more, 1 of 10 is not).
func tooManyRecomputeFailures(failed, total int) bool {
	return total > 0 && failed*10 > total
}
