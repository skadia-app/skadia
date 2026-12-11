package geodata

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// States of the feature offline_map of an area (OfflineAreaState.State).
const (
	// OfflineStateOK: every cell of the area holds a published archive with
	// the area's tiles, built after the area's last "Aktualisieren".
	OfflineStateOK = "ok"
	// OfflineStateOutdated: as ok, but a move is in progress and a cell of
	// the area is not on its target yet.
	OfflineStateOutdated = "outdated"
	// OfflineStateWorking: a run builds a cell of the area right now.
	OfflineStateWorking = "working"
	// OfflineStateFailed: a cell of the area failed (its old archive, if
	// any, stays served).
	OfflineStateFailed = "failed"
	// OfflineStatePending: a cell of the area waits for its first archive
	// with the area's tiles or for its refresh.
	OfflineStatePending = "pending"
)

// OfflineAreaState is the state of the offline map of one area, derived from
// the published cells (no fingerprint is computed).
type OfflineAreaState struct {
	State string
	// Ready reports that the area's tiles are served: the overview is
	// published and every cell of the area holds an archive with the area
	// among its inputs. A refresh, a failed rebuild or a move in progress
	// do not take this away. An area without cells is never ready.
	Ready bool
	// Cells counts the cells the area's tiles touch; Present those holding
	// the area's tiles, Failed those with an error that concerns the area
	// (offlineCellRow.errorFor), Working those a run builds now. Bytes is the size of the published archives of the
	// area's cells (a cell shared with other areas counts in full).
	Cells, Present, Failed, Working int
	Bytes                           int64
	// Err is the newest error among the area's cells (a code of the
	// offline map runs: CodeUpstreamUnavailable, CodeUpstreamBuildGone,
	// CodeSchemaMismatch, CodeVerifyFailed, CodeStoreFailed, CodeTimeout,
	// CodeDiskLow, ...); nil without one.
	Err *ErrorInfo
}

// offlineCellsCacheMax bounds the entries of offlineCellsCache; when it is
// full it starts again empty.
const offlineCellsCacheMax = 1024

// offlineCellsKey is everything the cells of an offline area depend on: the
// catalogue polygons are part of the binary, so the result is the same in
// every process of one release.
type offlineCellsKey struct {
	id, kind string
	bbox     BBox
	maxZoom  int
}

// offlineAreaCells is an area as the builder sees it and its cells; ok is
// false when the area's geometry has no cells.
type offlineAreaCells struct {
	spec  offlinemap.AreaSpec
	cells []offlinemap.CellID
	ok    bool
}

var offlineCellsCache = struct {
	mu sync.Mutex
	m  map[offlineCellsKey]offlineAreaCells
}{m: map[offlineCellsKey]offlineAreaCells{}}

// offlineCellsOf returns the cell input of an area with offline_map and the
// cells its tiles touch (CellsOf), cached per process: the views read them
// on every request, and the canonical geometry hash of a large catalogue
// polygon is not free. ok is false for an area without offline_map or
// without cells (its geometry lies beyond the projection's limit).
func offlineCellsOf(a Area) (offlinemap.InputRef, []offlinemap.CellID, bool) {
	spec, cells, ok := offlineSpecOf(a)
	return spec.Ref(), cells, ok
}

// offlineSpecOf returns an area with offline_map as the builder sees it
// (OfflineAreaSpec) and its cells, cached as offlineCellsOf.
func offlineSpecOf(a Area) (offlinemap.AreaSpec, []offlinemap.CellID, bool) {
	if !a.HasFeature(FeatureOfflineMap) || a.OfflineMaxZoom == nil {
		return offlinemap.AreaSpec{}, nil, false
	}
	key := offlineCellsKey{id: a.ID, kind: a.Kind, bbox: a.BBox, maxZoom: *a.OfflineMaxZoom}
	offlineCellsCache.mu.Lock()
	e, hit := offlineCellsCache.m[key]
	offlineCellsCache.mu.Unlock()
	if !hit {
		spec, err := OfflineAreaSpec(a.ID, a.Kind, a.BBox, *a.OfflineMaxZoom)
		if err != nil {
			slog.Warn("geodata: offline area has no cells", "area", a.ID, "error", err)
		} else {
			e = offlineAreaCells{spec: spec, cells: offlinemap.CellsOf(spec), ok: true}
		}
		offlineCellsCache.mu.Lock()
		if len(offlineCellsCache.m) >= offlineCellsCacheMax {
			offlineCellsCache.m = map[offlineCellsKey]offlineAreaCells{}
		}
		offlineCellsCache.m[key] = e
		offlineCellsCache.mu.Unlock()
	}
	return e.spec, e.cells, e.ok && len(e.cells) > 0
}

// offlineViewData is what the views of the offline map read once per
// request: the state row and the cells.
type offlineViewData struct {
	state offlineState
	rows  map[string]*offlineCellRow
}

func loadOfflineViewData(ctx context.Context, q Querier) (offlineViewData, error) {
	var d offlineViewData
	var err error
	if d.state, err = loadOfflineState(ctx, q); err != nil {
		return d, err
	}
	d.rows, err = loadOfflineCells(ctx, q)
	return d, err
}

// size returns the stored size of the cell name (0 when unknown).
func (d offlineViewData) size(name string) int64 {
	if r := d.rows[name]; r != nil && r.SizeBytes != nil {
		return *r.SizeBytes
	}
	return 0
}

// overviewPublished reports whether the router serves the managed map.
func (d offlineViewData) overviewPublished() bool {
	r := d.rows[offlinemap.OverviewID]
	return r != nil && r.Key != nil
}

// offTarget reports whether a published cell waits for the move in
// progress: built before the move started and not on its target build and
// the supported schema major.
func (d offlineViewData) offTarget(r *offlineCellRow) bool {
	st := d.state
	if st.MoveSince == nil || r == nil || r.Key == nil {
		return false
	}
	if r.BuiltAt != nil && !r.BuiltAt.Before(*st.MoveSince) {
		return false
	}
	return st.TargetBuild == nil || r.Build == nil || *r.Build != *st.TargetBuild || !onSchemaMajor(r.Schema)
}

// areaState derives the offline map state of one area with offline_map.
func (d offlineViewData) areaState(a Area) OfflineAreaState {
	ref, cells, ok := offlineCellsOf(a)
	if !ok {
		return OfflineAreaState{State: OfflineStateOK}
	}
	return d.cellsState(ref, cells, a.OfflineRefreshRequestedAt)
}

// cellsState derives the offline map state of an area with the cell input
// ref, the cells cells (at least one) and the last "Aktualisieren"
// refreshAt.
func (d offlineViewData) cellsState(ref offlinemap.InputRef, cells []offlinemap.CellID, refreshAt *time.Time) OfflineAreaState {
	s := OfflineAreaState{Cells: len(cells)}
	current, outdated := 0, false
	for _, c := range cells {
		name := c.String()
		r := d.rows[name]
		if r == nil {
			continue
		}
		if r.WorkingJobID != nil {
			s.Working++
		}
		if r.errorFor(ref) {
			s.Failed++
			if s.Err == nil || newerError(r.Err, s.Err) {
				s.Err = r.Err
			}
		}
		if r.Key == nil {
			continue
		}
		s.Bytes += d.size(name)
		if !slices.Contains(r.Inputs, ref) {
			continue
		}
		s.Present++
		if refreshAt == nil || (r.BuiltAt != nil && !r.BuiltAt.Before(*refreshAt)) {
			current++
		}
		if d.offTarget(r) {
			outdated = true
		}
	}
	s.Ready = d.overviewPublished() && s.Present == s.Cells
	switch {
	case s.Working > 0:
		s.State = OfflineStateWorking
	case s.Failed > 0:
		s.State = OfflineStateFailed
	case current < s.Cells || !d.overviewPublished():
		s.State = OfflineStatePending
	case outdated:
		s.State = OfflineStateOutdated
	default:
		s.State = OfflineStateOK
	}
	return s
}

// newerError reports whether a was recorded after b (an error without a
// time is the older one).
func newerError(a, b *ErrorInfo) bool {
	switch {
	case a.At == nil:
		return false
	case b.At == nil:
		return true
	}
	return a.At.After(*b.At)
}

// OfflineAreaStates returns the offline map state of each of areas that has
// offline_map, by area id, read from the published cells in one pass (no
// fingerprint is computed; the cells of an area are cached per process).
// Areas without the feature are not in the result.
func OfflineAreaStates(ctx context.Context, q Querier, areas []Area) (map[string]OfflineAreaState, error) {
	out := map[string]OfflineAreaState{}
	if !slices.ContainsFunc(areas, func(a Area) bool { return a.HasFeature(FeatureOfflineMap) }) {
		return out, nil
	}
	d, err := loadOfflineViewData(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, a := range areas {
		if a.HasFeature(FeatureOfflineMap) {
			out[a.ID] = d.areaState(a)
		}
	}
	return out, nil
}

// OfflineReady returns the areas whose offline map is served
// (OfflineAreaState.Ready), for AvailableFeatures.
func OfflineReady(states map[string]OfflineAreaState) map[string]bool {
	out := make(map[string]bool, len(states))
	for id, s := range states {
		if s.Ready {
			out[id] = true
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Storage view (GET /admin/geodata/storage, "offline")
// ---------------------------------------------------------------------------

// Modes of the offline map as the router serves it (OfflineStorage.Mode).
const (
	OfflineModeManaged = "managed" // the published overview and cells
	OfflineModeLegacy  = "legacy"  // the manually placed archive
	OfflineModeNone    = "none"
)

// offlineStorageErrorsMax bounds OfflineStorage.Errors.
const offlineStorageErrorsMax = 20

// OfflineStorage is the offline map part of the storage view.
type OfflineStorage struct {
	// Mode is what the router serves: OfflineModeManaged when the overview
	// is published, else OfflineModeLegacy when a valid legacy archive lies
	// in the tiles directory, else OfflineModeNone.
	Mode string `json:"mode"`
	// Store is the kind of the store: "local" or "s3".
	Store string `json:"store"`
	// Available reports that a worker lists the volume offline_map;
	// UnavailableReason is OfflineNoWorker or OfflineStoreUnwritable
	// otherwise, else null.
	Available         bool    `json:"available"`
	UnavailableReason *string `json:"unavailable_reason"`
	// LocalStoreNotShared warns that the store is local while more than one
	// live process runs tasks with the volume offline_map: each would build
	// into a directory of its own unless the volume is one shared file
	// system.
	LocalStoreNotShared bool `json:"local_store_not_shared"`
	// Target is the build new cells are cut from; null before the first
	// overview build.
	Target *OfflineStorageTarget `json:"target"`
	// LatestBuild is the newest served build the last run saw; null before.
	LatestBuild *string `json:"latest_build"`
	// Overview is the published overview; null when none is.
	Overview *OfflineStorageOverview `json:"overview"`
	Cells    OfflineStorageCells     `json:"cells"`
	// Move is the move in progress; null when none is.
	Move *OfflineStorageMove `json:"move"`
	// Schemas counts the published cells per schema major (a cell with an
	// unreadable version counts under major 0).
	Schemas []OfflineStorageSchema `json:"schemas"`
	Legacy  OfflineStorageLegacy   `json:"legacy"`
	// Areas are the offline areas in id order.
	Areas []OfflineStorageArea `json:"areas"`
	// Errors are the failed cells, newest first, at most 20.
	Errors   []OfflineStorageError  `json:"errors"`
	Settings OfflineStorageSettings `json:"settings"`
}

// OfflineStorageTarget is the target build of the offline map.
type OfflineStorageTarget struct {
	Build         string  `json:"build"`
	SchemaVersion *string `json:"schema_version"`
	// SchemaCompatible reports that the target's schema major is the one
	// this version renders (offlinemap.SchemaMajor).
	SchemaCompatible bool `json:"schema_compatible"`
}

// OfflineStorageOverview is the published overview.
type OfflineStorageOverview struct {
	Bytes   int64      `json:"bytes"`
	Build   *string    `json:"build"`
	BuiltAt *time.Time `json:"built_at"`
}

// OfflineStorageCells summarises the cells (the overview not included).
type OfflineStorageCells struct {
	// Desired counts the cells the offline areas touch; Present those of
	// them that hold a published archive.
	Desired int `json:"desired"`
	Present int `json:"present"`
	// Failed counts cells with an error, Working cells a run builds now.
	Failed  int `json:"failed"`
	Working int `json:"working"`
	// Bytes is the size of every published cell archive, also of cells no
	// area touches any more that wait for their removal.
	Bytes int64 `json:"bytes"`
	// Builds counts the published cells per build, newest first.
	Builds []OfflineStorageBuild `json:"builds"`
}

// OfflineStorageBuild is the number of published cells of one build.
type OfflineStorageBuild struct {
	Build string `json:"build"`
	Cells int    `json:"cells"`
}

// OfflineStorageMove is the progress of the move in progress, over the
// overview and the desired cells: Done counts those built since the move
// started, Total those plus the ones the move still has to build, Failed
// those of the latter with an error.
type OfflineStorageMove struct {
	ToBuild *string   `json:"to_build"`
	Since   time.Time `json:"since"`
	Done    int       `json:"done"`
	Total   int       `json:"total"`
	Failed  int       `json:"failed"`
}

// OfflineStorageSchema is the number of published cells of one schema
// major.
type OfflineStorageSchema struct {
	Major int `json:"major"`
	Cells int `json:"cells"`
}

// OfflineStorageLegacy is the manually placed archive in the tiles
// directory.
type OfflineStorageLegacy struct {
	Present    bool       `json:"present"`
	Path       *string    `json:"path"`
	Bytes      *int64     `json:"bytes"`
	ModifiedAt *time.Time `json:"modified_at"`
	// ReplaceConfirmed reports that an admin confirmed that the managed map
	// replaces it.
	ReplaceConfirmed bool `json:"replace_confirmed"`
}

// OfflineStorageArea is one offline area.
type OfflineStorageArea struct {
	ID      string `json:"id"`
	MaxZoom int    `json:"max_zoom"`
	// State is one of the OfflineState constants.
	State string `json:"state"`
	Cells int    `json:"cells"`
	// CellsBytes is the size of the published archives of the area's cells;
	// a cell shared with other areas counts in full for each of them.
	CellsBytes int64 `json:"cells_bytes"`
}

// OfflineStorageError is the error of one cell ("overview" or "6/x/y").
type OfflineStorageError struct {
	Cell   string         `json:"cell"`
	Code   string         `json:"code"`
	Params map[string]any `json:"params"`
	At     *time.Time     `json:"at"`
}

// OfflineStorageSettings are the settings of the offline map.
type OfflineStorageSettings struct {
	RefreshDays  int   `json:"refresh_days"`
	MoveBudgetGB int64 `json:"move_budget_gb"`
}

// OfflineStorageEnv is what LoadOfflineStorage needs beyond the database.
type OfflineStorageEnv struct {
	// Store is the kind of the store (offlinemap.StoreKindLocal or
	// StoreKindS3).
	Store string
	// Legacy reports the valid legacy archive; nil: none.
	Legacy func(ctx context.Context) (offlinemap.LegacyInfo, bool)
	// Settings reads the offline map settings.
	Settings OfflineSettings
}

// LoadOfflineStorage returns the offline map part of the storage view, read
// in one pass over the state row, the cells and the offline areas.
func LoadOfflineStorage(ctx context.Context, q Querier, env OfflineStorageEnv) (OfflineStorage, error) {
	out := OfflineStorage{
		Store: env.Store, Mode: OfflineModeNone,
		Cells:    OfflineStorageCells{Builds: []OfflineStorageBuild{}},
		Schemas:  []OfflineStorageSchema{},
		Areas:    []OfflineStorageArea{},
		Errors:   []OfflineStorageError{},
		Settings: OfflineStorageSettings{RefreshDays: env.Settings.RefreshDays(), MoveBudgetGB: env.Settings.MoveBudgetBytes() >> 30},
	}
	if out.Store == "" {
		out.Store = offlinemap.StoreKindLocal
	}
	reason, err := OfflineWorkerState(ctx, q)
	if err != nil {
		return out, err
	}
	out.Available = reason == ""
	if reason != "" {
		out.UnavailableReason = &reason
	}
	if out.Store == offlinemap.StoreKindLocal {
		var n int
		if err := q.QueryRow(ctx, `
			SELECT count(*) FROM task_workers
			 WHERE runs_tasks AND $1 = ANY (volumes) AND heartbeat_at > now() - make_interval(secs => $2)`,
			tasks.VolumeOfflineMap, database.WorkerAliveLease.Seconds()).Scan(&n); err != nil {
			return out, fmt.Errorf("count offline map workers: %w", err)
		}
		out.LocalStoreNotShared = n > 1
	}
	d, err := loadOfflineViewData(ctx, q)
	if err != nil {
		return out, err
	}
	desired, err := DesiredOffline(ctx, q)
	if err != nil {
		return out, err
	}
	out.Legacy.ReplaceConfirmed = d.state.LegacyReplaceConfirmedAt != nil
	if env.Legacy != nil {
		if info, ok := env.Legacy(ctx); ok {
			out.Legacy.Present = true
			out.Legacy.Path, out.Legacy.Bytes, out.Legacy.ModifiedAt = &info.Path, &info.Size, &info.ModTime
		}
	}
	switch {
	case d.overviewPublished():
		out.Mode = OfflineModeManaged
	case out.Legacy.Present:
		out.Mode = OfflineModeLegacy
	}

	st := d.state
	if st.TargetBuild != nil {
		out.Target = &OfflineStorageTarget{Build: *st.TargetBuild, SchemaVersion: st.TargetSchema,
			SchemaCompatible: onSchemaMajor(st.TargetSchema)}
	}
	out.LatestBuild = st.LatestBuild
	if r := d.rows[offlinemap.OverviewID]; r != nil && r.Key != nil {
		out.Overview = &OfflineStorageOverview{Bytes: d.size(offlinemap.OverviewID), Build: r.Build, BuiltAt: r.BuiltAt}
	}

	builds, majors := map[string]int{}, map[int]int{}
	for name, r := range d.rows {
		if r.Err != nil {
			out.Errors = append(out.Errors, OfflineStorageError{Cell: name, Code: r.Err.Code, Params: r.Err.Params, At: r.Err.At})
		}
		if name == offlinemap.OverviewID {
			continue
		}
		if r.Err != nil {
			out.Cells.Failed++
		}
		if r.WorkingJobID != nil {
			out.Cells.Working++
		}
		if r.Key == nil {
			continue
		}
		out.Cells.Bytes += d.size(name)
		if r.Build != nil {
			builds[*r.Build]++
		}
		major, _ := schemaMajorOf(r.Schema)
		majors[major]++
	}
	out.Cells.Desired = len(desired.Cells)
	for c := range desired.Cells {
		if r := d.rows[c.String()]; r != nil && r.Key != nil {
			out.Cells.Present++
		}
	}
	for b, n := range builds {
		out.Cells.Builds = append(out.Cells.Builds, OfflineStorageBuild{Build: b, Cells: n})
	}
	slices.SortFunc(out.Cells.Builds, func(a, b OfflineStorageBuild) int { return strings.Compare(b.Build, a.Build) })
	for m, n := range majors {
		out.Schemas = append(out.Schemas, OfflineStorageSchema{Major: m, Cells: n})
	}
	slices.SortFunc(out.Schemas, func(a, b OfflineStorageSchema) int { return b.Major - a.Major })
	sort.SliceStable(out.Errors, func(i, j int) bool {
		a, b := out.Errors[i].At, out.Errors[j].At
		switch {
		case a == nil || b == nil:
			if (a == nil) != (b == nil) {
				return b == nil
			}
			return out.Errors[i].Cell < out.Errors[j].Cell
		case !a.Equal(*b):
			return a.After(*b)
		}
		return out.Errors[i].Cell < out.Errors[j].Cell
	})
	if len(out.Errors) > offlineStorageErrorsMax {
		out.Errors = out.Errors[:offlineStorageErrorsMax]
	}

	out.Move = offlineMoveProgress(desired, d)

	for _, a := range desired.Areas {
		sa := OfflineStorageArea{ID: a.ID, MaxZoom: a.Spec.MaxZoom, State: OfflineStateOK, Cells: len(a.Cells)}
		if len(a.Cells) > 0 {
			s := d.cellsState(a.Spec.Ref(), a.Cells, a.RefreshRequestedAt)
			sa.State, sa.CellsBytes = s.State, s.Bytes
		}
		out.Areas = append(out.Areas, sa)
	}
	slices.SortFunc(out.Areas, func(a, b OfflineStorageArea) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// offlineMoveProgress counts the progress of the move in progress over the
// overview and the desired cells, with the membership rules of the runs
// (offlinePlan.inMove); nil when no move is in progress.
func offlineMoveProgress(desired OfflineDesired, d offlineViewData) *OfflineStorageMove {
	st := d.state
	if st.MoveSince == nil {
		return nil
	}
	m := &OfflineStorageMove{ToBuild: st.TargetBuild, Since: *st.MoveSince}
	p := newOfflinePlan(desired, st, d.rows, false)
	count := func(r *offlineCellRow, spec *offlinemap.CellSpec) {
		switch {
		case r == nil || r.Key == nil:
		case p.inMove(r, spec):
			m.Total++
			if r.Err != nil {
				m.Failed++
			}
		case r.BuiltAt != nil && !r.BuiltAt.Before(*st.MoveSince):
			m.Total++
			m.Done++
		}
	}
	if desired.Overview {
		count(d.rows[offlinemap.OverviewID], nil)
	}
	for c, spec := range desired.Cells {
		count(d.rows[c.String()], &spec)
	}
	return m
}
