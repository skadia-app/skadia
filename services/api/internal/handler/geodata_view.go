package handler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Area states of the overview.
const (
	areaStateOK        = "ok"
	areaStateWorking   = "working"
	areaStatePending   = "pending"
	areaStateAttention = "attention"
	areaStateFailed    = "failed"
	areaStateDeleting  = "deleting"
)

// Feature states of the overview.
const (
	featureStateOK       = "ok"
	featureStateWorking  = "working"
	featureStatePending  = "pending"
	featureStateOutdated = "outdated"
	featureStateFailed   = "failed"
)

// sourceAgeLimit is the age of map data beyond which an incremental update
// is no longer possible (90 daily diffs): the overview warns about it.
const sourceAgeLimit = 90 * 24 * time.Hour

// attentionCodes are the last_error codes that put an area in state
// attention instead of failed: they ask for a decision or report something
// that is not a defect.
var attentionCodes = []string{
	geodata.CodeNoData, geodata.CodeInterrupted, geodata.CodeCancelled,
	geodata.CodeSourceTooOld, geodata.CodeInsufficientDisk,
}

// featureSteps are the steps whose failure is a failure of the feature.
// osm_extract runs for rectangle areas only; a catalogue area never fails
// in it.
var featureSteps = map[geodata.Feature][]geodata.StepID{
	geodata.FeatureOSMData: {geodata.StepSourceFetch, geodata.StepOSMExtract, geodata.StepOSMImport,
		geodata.StepOSMEnrich, geodata.StepOSMRemove, geodata.StepSourceRemove},
	geodata.FeatureElevation:        {geodata.StepDEMDownload},
	geodata.FeatureRoutingBRouter:   {geodata.StepBRouterSegments},
	geodata.FeatureCoverage:         {geodata.StepCoverageBuild},
	geodata.FeatureRoutingBadRouter: {geodata.StepRoutingTiles},
}

// updateSteps are the steps whose duration is the duration of an update
// (geodata's refresh steps). A catalogue area has no osm_extract figure, so
// the sum is that of its other steps.
var updateSteps = []geodata.StepID{geodata.StepSourceFetch, geodata.StepOSMExtract, geodata.StepOSMImport,
	geodata.StepOSMEnrich}

// GeodataAreaNaming are the fields that name an area in the user's
// language: a catalogue area is shown with the localized name of its
// region while its label is the catalogue default.
type GeodataAreaNaming struct {
	// RegionID is the catalogue region of a catalogue area whose id the
	// catalogue knows; nil otherwise (rectangles).
	RegionID *string `json:"region_id"`
	// LabelDefault reports that the label equals the catalogue default (not
	// renamed by an admin); false for areas without a catalogue region.
	LabelDefault bool `json:"label_default"`
	// ISO lists the ISO 3166-1 alpha-2 codes of the catalogue region.
	ISO []string `json:"iso,omitempty"`
}

// areaNaming derives the naming fields of an area from the catalogue.
func areaNaming(a geodata.Area) GeodataAreaNaming {
	if a.Kind != geodata.AreaKindCatalog {
		return GeodataAreaNaming{}
	}
	reg, ok := osm.RegionByID(a.ID)
	if !ok {
		return GeodataAreaNaming{}
	}
	id := reg.ID
	return GeodataAreaNaming{RegionID: &id, LabelDefault: reg.IsDefaultLabel(a.Label), ISO: reg.ISO}
}

// GeodataAreaView is an area as the admin overview shows it.
type GeodataAreaView struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	GeodataAreaNaming
	BBox     geodata.BBox `json:"bbox"`
	Features []string     `json:"features"`
	// OfflineDetail is the detail level (max zoom) of offline_map; null
	// without the feature.
	OfflineDetail  *int                            `json:"offline_detail"`
	Categories     []string                        `json:"categories"`
	CategoriesAll  []string                        `json:"categories_all"`
	AutoUpdate     bool                            `json:"auto_update"`
	State          string                          `json:"state"`
	OSM            GeodataAreaOSM                  `json:"osm"`
	Sources        []GeodataAreaSource             `json:"sources"`
	FeaturesStatus map[string]GeodataFeatureStatus `json:"features_status"`
	RequestedOps   []string                        `json:"requested_ops"`
	LastError      *geodata.ErrorInfo              `json:"last_error"`
	NextAttemptAt  *time.Time                      `json:"next_attempt_at"`
	HiresDEMCells  int                             `json:"hires_dem_cells"`
	ManualRequest  bool                            `json:"manual_requested"`
	// WorkingJobID is the job of the run that applies the area right now
	// (null otherwise); cancelling it stops the area's work.
	WorkingJobID *string           `json:"working_job_id"`
	ContinuesAt  *string           `json:"continues_at,omitempty"`
	Update       GeodataAreaUpdate `json:"update"`
	// PlannedChanges are the changes planned for later days, earliest
	// first.
	PlannedChanges []GeodataPlannedChange `json:"planned_changes"`
}

// GeodataAreaOSM is the map data part of an area.
type GeodataAreaOSM struct {
	HasData           bool            `json:"has_data"`
	SourceTimestamp   *time.Time      `json:"source_timestamp"`
	Generation        int64           `json:"generation"`
	LastImportFailed  bool            `json:"last_import_failed"`
	CurrentRead       *osm.ImportRead `json:"current_read,omitempty"`
	LastRead          *osm.ImportRead `json:"last_read,omitempty"`
	MemoryInterrupted bool            `json:"memory_interrupted,omitempty"`
	OlderContent      bool            `json:"older_content,omitempty"`
}

// GeodataAreaSource is one source file of an area.
type GeodataAreaSource struct {
	ID              string     `json:"id"`
	State           string     `json:"state"`
	SourceTimestamp *time.Time `json:"source_timestamp"`
	SizeBytes       *int64     `json:"size_bytes"`
}

// GeodataFeatureStatus is the state of one feature of an area.
type GeodataFeatureStatus struct {
	State        string `json:"state"`
	CellsPresent int    `json:"cells_present"`
	CellsEmpty   int    `json:"cells_empty"`
	CellsFailed  int    `json:"cells_failed"`
	CellsTotal   int    `json:"cells_total"`
	// CellsOutdated counts the present or empty cells of the area built
	// from inputs that changed since (they need a rebuild).
	CellsOutdated int `json:"cells_outdated"`
	// CellsOlderContent counts the cells that are current, but would hold more
	// of the map data if they were built again. Only an admin starts that.
	CellsOlderContent  int        `json:"cells_older_content,omitempty"`
	BuiltFromTimestamp *time.Time `json:"built_from_timestamp,omitempty"`
	// Error is the newest error among the area's cells (offline_map only;
	// a code of the offline map runs with its params).
	Error *geodata.ErrorInfo `json:"error,omitempty"`
}

// GeodataAreaUpdate are the figures of the update hint.
type GeodataAreaUpdate struct {
	LastSeconds   *float64 `json:"last_seconds,omitempty"`
	PeriodSeconds *int64   `json:"period_seconds,omitempty"`
}

// areaViewInputs are the facts the views of several areas share, each read
// once per request.
type areaViewInputs struct {
	now       time.Time
	running   map[string]bool                                  // working_job_id → job running
	sources   map[string]geodata.Source                        // by id
	artifacts map[geodata.CellKind]map[string]geodata.Artifact // rows per kind, by cell
	hires     map[string]bool                                  // HGT cell ids with a higher-resolution file
	period    *int64                                           // shortest refresh period, seconds
	cells     map[string]map[geodata.CellKind]cellCounts       // cells behind the current build per area and kind
	planned   map[string][]geodata.PlannedChange               // pending planned changes per area
	offline   map[string]geodata.OfflineAreaState              // offline map state per area with offline_map
}

// areaViews returns the views of the areas with the given ids (every area
// for nil), ordered by id. withContinue fills continues_at (admin views).
func (g *GeodataHandler) areaViews(ctx context.Context, ids []string, withContinue bool) ([]GeodataAreaView, error) {
	all, err := geodata.ListAreas(ctx, g.DB)
	if err != nil {
		return nil, err
	}
	areas := all
	if ids != nil {
		areas = slices.DeleteFunc(slices.Clone(all), func(a geodata.Area) bool { return !slices.Contains(ids, a.ID) })
	}
	in, err := g.loadViewInputs(ctx, areas, ids != nil)
	if err != nil {
		return nil, err
	}
	in.cells = g.cellCounts(ctx, areas, all)
	out := make([]GeodataAreaView, 0, len(areas))
	for _, a := range areas {
		v := buildAreaView(a, in)
		if withContinue {
			v.ContinuesAt = g.continuesAt(ctx, a, v.State)
		}
		out = append(out, v)
	}
	return out, nil
}

// loadViewInputs reads the shared facts of the views of areas. With subset
// the cell rows are read for the cells of these areas only (one area after
// an action), else every row of the kinds.
func (g *GeodataHandler) loadViewInputs(ctx context.Context, areas []geodata.Area, subset bool) (areaViewInputs, error) {
	in := areaViewInputs{
		now:       g.now(),
		running:   map[string]bool{},
		sources:   map[string]geodata.Source{},
		artifacts: map[geodata.CellKind]map[string]geodata.Artifact{},
	}
	if len(areas) == 0 {
		return in, nil
	}
	var jobIDs, sourceIDs []string
	kinds := map[geodata.CellKind]bool{}
	for _, a := range areas {
		if a.WorkingJobID != nil {
			jobIDs = append(jobIDs, *a.WorkingJobID)
		}
		for _, s := range a.SourceIDs {
			if !slices.Contains(sourceIDs, s) {
				sourceIDs = append(sourceIDs, s)
			}
		}
		for _, f := range a.Features {
			if k, ok := f.CellKind(); ok {
				kinds[k] = true
			}
		}
	}
	running, err := runningAreaJobs(ctx, g.DB, jobIDs)
	if err != nil {
		return in, err
	}
	in.running = running
	if len(sourceIDs) > 0 {
		srcs, err := geodata.ListSources(ctx, g.DB, sourceIDs)
		if err != nil {
			return in, err
		}
		for _, s := range srcs {
			in.sources[s.ID] = s
		}
	}
	var kindList []geodata.CellKind
	for _, k := range geodata.AllCellKinds {
		if kinds[k] {
			kindList = append(kindList, k)
		}
	}
	var forAreas []geodata.Area
	if subset {
		forAreas = areas
	}
	arts, err := loadAreaArtifacts(ctx, g.DB, kindList, forAreas)
	if err != nil {
		return in, err
	}
	in.artifacts = arts
	if kinds[geodata.KindDEMCell] {
		in.hires = hiresDEMCells(g.Volumes.Dirs)
	}
	in.period = g.refreshPeriod(ctx)
	if in.planned, err = geodata.ListPlannedChanges(ctx, g.DB, areas); err != nil {
		return in, err
	}
	if in.offline, err = geodata.OfflineAreaStates(ctx, g.DB, areas); err != nil {
		return in, err
	}
	return in, nil
}

// cellCounts holds the numbers of a kind's cells in an area that CellsToBuild
// finds outdated or with older content.
type cellCounts struct{ outdated, olderContent int }

// cellCounts counts, per area and grid kind of its features, the cells
// whose stored input version differs from the current one (CellsToBuild
// under the current policy). all are every area: shared cells take their
// inputs from each area they lie in. The counts come from the handler's
// outdatedCache while its key still holds. A failure is logged and leaves
// the area without counts: the overview still shows the rest.
func (g *GeodataHandler) cellCounts(ctx context.Context, areas, all []geodata.Area) map[string]map[geodata.CellKind]cellCounts {
	out := make(map[string]map[geodata.CellKind]cellCounts, len(areas))
	if len(areas) == 0 {
		return out
	}
	policy := g.policyReader()()
	cache := g.outdatedCache()
	key, keyErr := outdatedKey(ctx, g.DB, policy, all)
	if keyErr != nil {
		slog.Warn("geodata: reading the key of the outdated cell counts failed", "error", keyErr)
	}
	var missing []geodata.Area
	for _, a := range areas {
		if keyErr == nil {
			if counts, ok := cache.get(key, a.ID, g.now()); ok {
				out[a.ID] = counts
				continue
			}
		}
		missing = append(missing, a)
	}
	if len(missing) == 0 {
		return out
	}
	// One reading of the builder files for every area of the view.
	env := g.versionEnv(policy).Snapshot()
	computed := make(map[string]map[geodata.CellKind]cellCounts, len(missing))
	for _, a := range missing {
		st, err := geodata.AreaCellStatus(ctx, g.DB, env, a, all)
		if err != nil {
			slog.Warn("geodata: comparing the cell versions of an area failed", "area", a.ID, "error", err)
			continue
		}
		counts := make(map[geodata.CellKind]cellCounts, len(st))
		for kind, cs := range st {
			counts[kind] = cellCounts{outdated: len(cs.Outdated), olderContent: len(cs.OlderContent)}
		}
		out[a.ID] = counts
		computed[a.ID] = counts
	}
	if keyErr == nil {
		cache.put(key, computed, g.now())
	}
	return out
}

// outdatedCacheMaxAge bounds how long counts are reused under an unchanged
// key: files the key does not see (elevation files, the segment builder's
// profiles) may change on disk without a run.
const outdatedCacheMaxAge = 10 * time.Minute

// outdatedCountCache keeps the outdated cell counts per area under the key
// they were computed for (outdatedKey). A count is reused while the key is
// the same and the entry is younger than outdatedCacheMaxAge. The key comes
// from the database, so the cache of each process follows changes other
// processes make.
type outdatedCountCache struct {
	mu     sync.Mutex
	key    string
	counts map[string]outdatedEntry // by area id
}

type outdatedEntry struct {
	at     time.Time
	counts map[geodata.CellKind]cellCounts
}

// outdatedCaches holds the cache of each handler (one per process in
// production).
var outdatedCaches sync.Map // *GeodataHandler → *outdatedCountCache

func (g *GeodataHandler) outdatedCache() *outdatedCountCache {
	c, _ := outdatedCaches.LoadOrStore(g, &outdatedCountCache{})
	return c.(*outdatedCountCache)
}

func (c *outdatedCountCache) get(key, area string, now time.Time) (map[geodata.CellKind]cellCounts, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key {
		return nil, false
	}
	e, ok := c.counts[area]
	if !ok || now.Sub(e.at) >= outdatedCacheMaxAge || now.Before(e.at) {
		return nil, false
	}
	return e.counts, true
}

func (c *outdatedCountCache) put(key string, counts map[string]map[geodata.CellKind]cellCounts, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key {
		c.key, c.counts = key, map[string]outdatedEntry{}
	}
	for id, n := range counts {
		c.counts[id] = outdatedEntry{at: now, counts: n}
	}
}

// outdatedKey returns the key of the outdated cell counts: everything they
// are computed from that the database holds. geodata.version (bumped after
// every run that changed data), the policy (the segment mode decides the
// segment versions), a digest of the areas (id, creation and last change:
// every write of an area sets updated_at) and a digest of the cell rows
// (count and an order-independent sum of a hash of each row's identity,
// state, stored version and built time; changed by steps during a run, by
// the inventory and the cleanup without a bump). Both
// digests are exact for every row, unlike a maximum of updated_at, which
// a transaction that started earlier but commits later would not raise,
// and neither sorts nor builds a string of all rows.
func outdatedKey(ctx context.Context, q geodata.Querier, p geodata.Policy, all []geodata.Area) (string, error) {
	version, err := geodata.ReadVersion(ctx, q)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, a := range all {
		var b []byte
		b = append(b, a.ID...)
		b = append(b, '|')
		b = a.CreatedAt.UTC().AppendFormat(b, time.RFC3339Nano)
		b = append(b, '|')
		b = a.UpdatedAt.UTC().AppendFormat(b, time.RFC3339Nano)
		b = append(b, '\n')
		h.Write(b)
	}
	var (
		count int64
		sum   string
	)
	if err := q.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(hashtextextended(
		           kind || '/' || cell || '/' || state || '/' || COALESCE(input_version, '') || '/' ||
		           COALESCE(built_at::text, ''), 0)), 0)::text
		  FROM geo_artifacts`).Scan(&count, &sum); err != nil {
		return "", fmt.Errorf("digest of the cell rows: %w", err)
	}
	return fmt.Sprintf("%d|%s|%s|%d:%x|%d:%s", version, p.DerivedRebuild, p.BRouterMode, len(all), h.Sum(nil), count, sum), nil
}

// loadAreaArtifacts reads the cell rows of kinds, by kind and cell: only
// the cells of the bboxes of areas, or every row of the kinds for nil areas.
func loadAreaArtifacts(ctx context.Context, q geodata.Querier, kinds []geodata.CellKind,
	areas []geodata.Area) (map[geodata.CellKind]map[string]geodata.Artifact, error) {
	out := make(map[geodata.CellKind]map[string]geodata.Artifact, len(kinds))
	for _, k := range kinds {
		var cells []string
		if areas != nil {
			cells = []string{}
			seen := map[string]bool{}
			for _, a := range areas {
				for _, c := range geodata.CellIDsFor(k, a.BBox) {
					if !seen[c] {
						seen[c] = true
						cells = append(cells, c)
					}
				}
			}
		}
		rows, err := geodata.ListArtifacts(ctx, q, k, cells)
		if err != nil {
			return nil, err
		}
		out[k] = rows
	}
	return out, nil
}

// runningAreaJobs returns which of the working jobs of areas are running,
// read in one query.
func runningAreaJobs(ctx context.Context, q geodata.Querier, jobIDs []string) (map[string]bool, error) {
	running := map[string]bool{}
	if len(jobIDs) == 0 {
		return running, nil
	}
	rows, err := q.Query(ctx, `SELECT id::text FROM background_jobs
		WHERE id = ANY($1::uuid[]) AND status = 'running'`, jobIDs)
	if err != nil {
		return nil, fmt.Errorf("read running area jobs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		running[id] = true
	}
	return running, rows.Err()
}

// hiresDEMCells lists the HGT cells that the higher-resolution elevation
// directories hold (detected only; never downloaded or deleted).
func hiresDEMCells(d geodata.Dirs) map[string]bool {
	out := map[string]bool{}
	if d.DEM == "" {
		return out
	}
	glo30, _ := d.KindDir(geodata.KindDEMCell)
	for _, dir := range dem.HGTDirsForConfig(d.DEM) {
		if filepath.Clean(dir) == filepath.Clean(glo30) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("geodata: reading an elevation directory failed", "dir", dir, "error", err)
			}
			continue
		}
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".hgt")
			if !ok || e.IsDir() {
				continue
			}
			if c, err := geodata.ParseCell(geodata.KindDEMCell, name); err == nil {
				out[c.ID()] = true
			}
		}
	}
	return out
}

// refreshPeriod returns the shortest period among the enabled schedules of
// geodata.refresh; nil when there is none or they cannot be read.
func (g *GeodataHandler) refreshPeriod(ctx context.Context) *int64 {
	list := g.Schedules
	if list == nil {
		e := tasks.Default()
		if e == nil {
			return nil
		}
		list = func(ctx context.Context) ([]tasks.Schedule, error) { return e.ListSchedules(ctx, tasks.ScopeSystem) }
	}
	schedules, err := list(ctx)
	if err != nil {
		slog.Warn("geodata: reading the refresh schedules failed", "error", err)
		return nil
	}
	var best int64
	for _, s := range schedules {
		if s.TaskKey != geodata.RefreshKey || !s.Enabled || s.Retired {
			continue
		}
		if p := int64(s.Timing.Period() / time.Second); p > 0 && (best == 0 || p < best) {
			best = p
		}
	}
	if best == 0 {
		return nil
	}
	return &best
}

// buildAreaView derives the overview of one area from its row and the
// shared inputs.
func buildAreaView(a geodata.Area, in areaViewInputs) GeodataAreaView {
	working := a.WorkingJobID != nil && in.running[*a.WorkingJobID]
	v := GeodataAreaView{
		ID: a.ID, Kind: a.Kind, Label: a.Label, GeodataAreaNaming: areaNaming(a), BBox: a.BBox,
		Features:       geodata.FeatureStrings(a.Features),
		Categories:     a.Categories,
		CategoriesAll:  geodata.AllCategories(),
		AutoUpdate:     a.AutoUpdate,
		Sources:        []GeodataAreaSource{},
		FeaturesStatus: map[string]GeodataFeatureStatus{},
		RequestedOps:   []string{},
		LastError:      a.LastError,
		NextAttemptAt:  a.NextAttemptAt,
		ManualRequest:  a.ManualRequestedAt != nil,
	}
	if a.OfflineMaxZoom != nil {
		d := *a.OfflineMaxZoom
		v.OfflineDetail = &d
	}
	if working {
		id := *a.WorkingJobID
		v.WorkingJobID = &id
	}
	for _, op := range a.RequestedOps {
		v.RequestedOps = append(v.RequestedOps, string(op))
	}
	v.OSM = GeodataAreaOSM{
		HasData:         a.OSMGeneration > 0,
		SourceTimestamp: a.OSMSourceTimestamp,
		Generation:      a.OSMGeneration,
		LastImportFailed: a.LastError != nil && (a.LastError.Code == geodata.CodeFailedBeforeAdoption ||
			a.LastError.Step == string(geodata.StepOSMImport)),
	}
	v.OSM.CurrentRead, v.OSM.LastRead, v.OSM.MemoryInterrupted = a.ImportReads(working)
	// Even an empty import advances the generation. Until the area is
	// finalized its no-data result still lives in the attempt.
	emptyImport := a.Attempt.NoData || (a.LastError != nil && a.LastError.Code == geodata.CodeNoData)
	v.OSM.OlderContent = v.OSM.HasData && !working && !emptyImport && a.Import.ContentVersion < geodata.ImportContentVersion
	for _, id := range a.SourceIDs {
		s, ok := in.sources[id]
		if !ok {
			continue
		}
		v.Sources = append(v.Sources, GeodataAreaSource{
			ID: s.ID, State: s.State, SourceTimestamp: s.SourceTimestamp, SizeBytes: s.SizeBytes,
		})
	}
	outdated := false
	for _, f := range a.Features {
		st := featureStatus(a, f, working, in)
		// The offline map is brought to newer builds by its own moves; an
		// area whose cells wait for one needs no attention.
		if st.State == featureStateOutdated && f != geodata.FeatureOfflineMap {
			outdated = true
		}
		v.FeaturesStatus[string(f)] = st
	}
	if a.HasFeature(geodata.FeatureElevation) {
		for _, c := range geodata.CellIDsFor(geodata.KindDEMCell, a.BBox) {
			if in.hires[c] {
				v.HiresDEMCells++
			}
		}
	}
	var last float64
	seen := false
	lastRun := geodata.LastRun(a.LastRunStats)
	for _, s := range updateSteps {
		if st, ok := lastRun[string(s)]; ok {
			last += st.Seconds
			seen = true
		}
	}
	if seen {
		v.Update.LastSeconds = &last
	}
	v.Update.PeriodSeconds = in.period
	v.PlannedChanges = make([]GeodataPlannedChange, 0, len(in.planned[a.ID]))
	for _, c := range in.planned[a.ID] {
		v.PlannedChanges = append(v.PlannedChanges, plannedChangeView(c))
	}
	v.State = areaState(a, working, outdated, in.now)
	return v
}

// areaState derives the state of the overview row (in this order): working
// while a run applies the area, deleting while its removal waits, failed or
// attention with an error, attention for map data too old to update while
// updates are on or for outdated derived data, pending while work waits,
// else ok.
func areaState(a geodata.Area, working, outdated bool, now time.Time) string {
	switch {
	case working:
		return areaStateWorking
	case a.HasOp(geodata.OpDelete):
		return areaStateDeleting
	case a.LastError != nil:
		if slices.Contains(attentionCodes, a.LastError.Code) {
			return areaStateAttention
		}
		return areaStateFailed
	case a.AutoUpdate && a.OSMGeneration > 0 && a.OSMSourceTimestamp != nil &&
		now.Sub(*a.OSMSourceTimestamp) > sourceAgeLimit:
		return areaStateAttention
	case outdated:
		return areaStateAttention
	case a.Pending():
		return areaStatePending
	}
	return areaStateOK
}

// featureStatus derives the state and the cell counts of one feature.
func featureStatus(a geodata.Area, f geodata.Feature, working bool, in areaViewInputs) GeodataFeatureStatus {
	if f == geodata.FeatureOfflineMap {
		return offlineFeatureStatus(in.offline[a.ID])
	}
	var st GeodataFeatureStatus
	complete := true
	if k, ok := f.CellKind(); ok {
		rows := in.artifacts[k]
		for _, c := range geodata.CellIDsFor(k, a.BBox) {
			st.CellsTotal++
			switch rows[c].State {
			case geodata.ArtifactPresent:
				st.CellsPresent++
			case geodata.ArtifactEmpty:
				st.CellsEmpty++
			case geodata.ArtifactFailed:
				st.CellsFailed++
			}
		}
		complete = st.CellsPresent+st.CellsEmpty == st.CellsTotal
		counts := in.cells[a.ID][k]
		st.CellsOutdated, st.CellsOlderContent = counts.outdated, counts.olderContent
	}
	derived := f.IsDerived()
	built := a.DerivedGeneration[f]
	switch {
	case f == geodata.FeatureOSMData:
		complete = a.OSMGeneration > 0 && !a.HasOp(geodata.OpReimport) && !a.HasOp(geodata.OpRemoveOSM)
	case derived:
		if built == 0 || a.HasOp(geodata.OpRebuild) {
			complete = false
		}
		if built > 0 && built == a.OSMGeneration {
			st.BuiltFromTimestamp = a.OSMSourceTimestamp
		}
	}
	pending := a.Pending()
	switch {
	case working && pending && !complete:
		st.State = featureStateWorking
	// A failure counts for the feature while the work it was part of still
	// waits; a failure without pending work (the import that failed before
	// adoption) leaves the data the feature has usable.
	case pending && a.LastError != nil && slices.Contains(featureSteps[f], geodata.StepID(a.LastError.Step)) &&
		!slices.Contains(attentionCodes, a.LastError.Code):
		st.State = featureStateFailed
	case st.CellsFailed > 0:
		st.State = featureStateFailed
	case pending && !complete:
		st.State = featureStatePending
	case derived && built > 0 && built < a.OSMGeneration, st.CellsOutdated > 0:
		st.State = featureStateOutdated
	default:
		st.State = featureStateOK
	}
	return st
}

// offlineFeatureStatus is the feature state of offline_map: built by its
// own task from the published cells (geodata.OfflineAreaStates), not by
// the area's runs. The cell counts are those of the area's z6 cells;
// present cells hold the area's tiles.
func offlineFeatureStatus(s geodata.OfflineAreaState) GeodataFeatureStatus {
	st := GeodataFeatureStatus{State: featureStateOK, CellsPresent: s.Present, CellsFailed: s.Failed,
		CellsTotal: s.Cells, Error: s.Err}
	switch s.State {
	case geodata.OfflineStateWorking:
		st.State = featureStateWorking
	case geodata.OfflineStateFailed:
		st.State = featureStateFailed
	case geodata.OfflineStatePending:
		st.State = featureStatePending
	case geodata.OfflineStateOutdated:
		st.State = featureStateOutdated
	}
	return st
}

// continuesAt returns the first step a begun attempt still has to do, for
// an area that waits with pending work and no error (an orderly restart
// stopped its run). The steps come from the work preview of the area, which
// skips the steps the attempt already did and steps without work.
func (g *GeodataHandler) continuesAt(ctx context.Context, a geodata.Area, state string) *string {
	if state == areaStateWorking || !a.Attempt.Begun() || !a.Pending() || a.LastError != nil ||
		!a.Attempt.Matches(a.DesiredRev, a.RefreshRequestedAt, a.RequestedOps) {
		return nil
	}
	env := g.planEnv()
	// The preview here only names the next step: no size requests and no
	// disk check.
	env.Sizes, env.Replication = nil, nil
	env.CheckDisk = func(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }
	p, err := geodata.PlanArea(ctx, env, a)
	if err != nil {
		slog.Warn("geodata: previewing the remaining steps of an area failed", "area", a.ID, "error", err)
		return nil
	}
	step := string(geodata.StepFinalize)
	if len(p.Steps) > 0 {
		step = string(p.Steps[0].Step)
	}
	return &step
}
