package geodata

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Plan warning codes of the offline map. Each carries the param area.
const (
	// {area, reason}: no figures for the offline map; reason is one of the
	// OfflineUpstream constants. The area can still be saved; the run checks
	// each cell's disk need itself.
	WarnOfflineUpstreamUnavailable = "offline_upstream_unavailable"
	// {area, schema, supported_major}: the build the cells would come from
	// has another tile schema major; the run fails them with
	// schema_mismatch.
	WarnOfflineSchemaMismatch = "offline_schema_mismatch"
	// {area, path, bytes, modified_at}: the area gains offline_map while the
	// manually placed archive is served; saving needs the confirmation.
	WarnOfflineLegacyArchive = "offline_legacy_archive"
	// {area, reason}: the area gains offline_map but no worker can build it
	// (OfflineNoWorker, OfflineStoreUnwritable); saving is refused.
	WarnOfflineUnavailable = "offline_unavailable"
	// {area, build_date, neighbour_dates}: the change's cells come from
	// another build than published neighbouring cells.
	WarnOfflineSeams = "offline_seams"
)

// Reasons of WarnOfflineUpstreamUnavailable.
const (
	OfflineUpstreamNotConfigured = "not_configured" // no upstream URL in this process
	OfflineUpstreamUnreachable   = "unreachable"    // the host failed after its retries
	OfflineUpstreamNoBuild       = "no_build"       // no build served within the search window
	OfflineUpstreamTimeout       = "timeout"        // the preview's time for the estimate ran out
)

// Time bounds of the upstream reads of one preview. The upstream client
// retries for minutes on its own; a preview gives up earlier and warns.
// Variables for tests.
var (
	offlinePlanResolveTimeout  = 30 * time.Second
	offlinePlanEstimateTimeout = 4 * time.Minute
)

// OfflinePlanEnv is what the offline map part of a preview needs.
type OfflinePlanEnv struct {
	// Upstream is the process's one client of the upstream build host
	// (shared with the builds); nil: no figures
	// (OfflineUpstreamNotConfigured).
	Upstream *offlinemap.Upstream
	// Gate returns the state an area gaining offline_map is checked against
	// (WarnOfflineUnavailable, WarnOfflineLegacyArchive); nil: no warnings.
	Gate func(ctx context.Context) (*OfflineGate, error)
	// Legacy reports the valid legacy archive (WarnOfflineLegacyArchive);
	// nil: none.
	Legacy func(ctx context.Context) (offlinemap.LegacyInfo, bool)
	// Store is the kind of the store (offlinemap.StoreKindLocal or
	// StoreKindS3): a local store keeps the cells on the offline map volume,
	// a bucket only the scratch copy while a cell is built.
	Store string
}

// OfflinePlan is the offline map part of an area's plan.
type OfflinePlan struct {
	// MaxZoom is the area's detail level after the change (0 when the area
	// loses offline_map).
	MaxZoom int `json:"max_zoom"`
	// Bytes is the tile data of the area's own tile set at MaxZoom; ByZoom
	// the same for the detail levels 10-15. Both are read from the build's
	// directories and cached per geometry and build for an hour.
	Bytes  int64         `json:"bytes"`
	ByZoom map[int]int64 `json:"by_zoom"`
	// Cells counts the cells the change touches; LocalCells those built
	// without a download (removed, or cut from their own archive).
	Cells      int `json:"cells"`
	LocalCells int `json:"local_cells"`
	// DownloadBytes is what the change reads from the upstream build (the
	// overview included when it is built with it).
	DownloadBytes int64 `json:"download_bytes"`
	// OverviewDownloadBytes is included once, under the first area that needs it.
	OverviewDownloadBytes int64   `json:"overview_download_bytes,omitempty"`
	Seconds               float64 `json:"seconds"`
	// Build is the build the cells would be cut from ("" when nothing is
	// downloaded or no build could be resolved).
	Build string `json:"build"`
	// Basis is always BasisMeasured: the figures are read from the build.
	Basis string `json:"basis"`
}

// ---------------------------------------------------------------------------
// Area figures cache
// ---------------------------------------------------------------------------

// The area figures (OfflinePlan.Bytes and ByZoom) depend on the area's
// geometry and the build only: a build is immutable, so the cache holds the
// same answer in every process.
const (
	offlineEstimateTTL      = time.Hour
	offlineEstimateCacheMax = 256
)

type offlineEstimateKey struct{ geomHash, build string }

type offlineEstimateEntry struct {
	byZoom map[int]uint64
	at     time.Time
}

var offlineEstimateCache = struct {
	mu sync.Mutex
	m  map[offlineEstimateKey]offlineEstimateEntry
}{m: map[offlineEstimateKey]offlineEstimateEntry{}}

func cachedAreaFigures(k offlineEstimateKey, now time.Time) (map[int]uint64, bool) {
	offlineEstimateCache.mu.Lock()
	defer offlineEstimateCache.mu.Unlock()
	e, ok := offlineEstimateCache.m[k]
	if !ok || now.Sub(e.at) >= offlineEstimateTTL {
		return nil, false
	}
	return e.byZoom, true
}

func storeAreaFigures(k offlineEstimateKey, byZoom map[int]uint64, now time.Time) {
	offlineEstimateCache.mu.Lock()
	defer offlineEstimateCache.mu.Unlock()
	if len(offlineEstimateCache.m) >= offlineEstimateCacheMax {
		for key, e := range offlineEstimateCache.m {
			if now.Sub(e.at) >= offlineEstimateTTL {
				delete(offlineEstimateCache.m, key)
			}
		}
		if len(offlineEstimateCache.m) >= offlineEstimateCacheMax {
			offlineEstimateCache.m = map[offlineEstimateKey]offlineEstimateEntry{}
		}
	}
	offlineEstimateCache.m[k] = offlineEstimateEntry{byZoom: byZoom, at: now}
}

// ---------------------------------------------------------------------------
// Planner
// ---------------------------------------------------------------------------

// desiredOfAreas derives the desired offline map from hypothetical areas as
// DesiredOffline does from the stored ones.
func desiredOfAreas(areas []Area) OfflineDesired {
	d := OfflineDesired{Cells: map[offlinemap.CellID]offlinemap.CellSpec{}}
	for _, a := range areas {
		if !hasOfflineMap(a) {
			continue
		}
		d.Overview = true
		spec, cells, ok := offlineSpecOf(a)
		oa := OfflineArea{ID: a.ID, Label: a.Label, Spec: spec, AutoUpdate: a.AutoUpdate,
			RefreshRequestedAt: a.OfflineRefreshRequestedAt}
		if ok {
			oa.Cells = cells
		}
		d.Areas = append(d.Areas, oa)
		for _, c := range oa.Cells {
			cs := d.Cells[c]
			cs.Cell = c
			cs.Inputs = append(cs.Inputs, spec)
			d.Cells[c] = cs
		}
	}
	return d
}

// hasOfflineMap reports whether the area wants offline cells: it has
// offline_map with a detail and is not being removed.
func hasOfflineMap(a Area) bool {
	return a.HasFeature(FeatureOfflineMap) && a.OfflineMaxZoom != nil && !a.HasOp(OpDelete)
}

// offlinePlanner previews the offline map for the areas of one BuildPlan.
// Cells (and the overview) are counted for the first area of the preview
// that touches them.
type offlinePlanner struct {
	env     OfflinePlanEnv
	now     time.Time
	view    offlineViewData
	desired OfflineDesired
	counted map[string]bool

	confirmed bool // legacy_replace_confirmed_at is set
	gate      *OfflineGate
	gateErr   error
	gateRead  bool

	builds  map[bool]string // resolved build by refresh (rule 1) or not (rule 3)
	sources map[string]*offlinemap.Source
}

func newOfflinePlanner(ctx context.Context, q Querier, env OfflinePlanEnv, others []Area, now time.Time) (*offlinePlanner, error) {
	view, err := loadOfflineViewData(ctx, q)
	if err != nil {
		return nil, err
	}
	return &offlinePlanner{env: env, now: now, view: view, desired: desiredOfAreas(others), counted: map[string]bool{},
		confirmed: view.state.LegacyReplaceConfirmedAt != nil,
		builds:    map[bool]string{}, sources: map[string]*offlinemap.Source{}}, nil
}

// offlineChanged reports whether a change of an area (before; nil for an
// add) to after gives the offline map work, and whether it is a refresh.
func offlineChanged(before *Area, after Area) (changed, refresh bool) {
	had := before != nil && hasOfflineMap(*before)
	has := hasOfflineMap(after)
	if has && after.OfflineRefreshRequestedAt != nil && (before == nil || before.OfflineRefreshRequestedAt == nil ||
		after.OfflineRefreshRequestedAt.After(*before.OfflineRefreshRequestedAt)) {
		refresh = true
	}
	switch {
	case had != has:
		return true, refresh
	case !has:
		return false, false
	}
	return *before.OfflineMaxZoom != *after.OfflineMaxZoom || refresh, refresh
}

// offlineArea is the work of one area's change on the cells.
type offlineAreaWork struct {
	cells, local int
	download     []offlinemap.CellSpec
	overview     bool
}

// work sorts the cells the change touches: removed and shrunk cells are
// local, the others downloaded; cells an earlier area of the preview counted
// and cells whose inputs stay as they are are left out.
func (p *offlinePlanner) work(before *Area, after Area, refresh bool) offlineAreaWork {
	var w offlineAreaWork
	var touched []offlinemap.CellID
	mine := map[offlinemap.CellID]bool{}
	if before != nil && hasOfflineMap(*before) {
		_, cells, _ := offlineSpecOf(*before)
		touched = append(touched, cells...)
	}
	if hasOfflineMap(after) {
		_, cells, _ := offlineSpecOf(after)
		for _, c := range cells {
			mine[c] = true
		}
		touched = append(touched, cells...)
	}
	offlinemap.SortCells(touched)
	touched = slices.Compact(touched)
	for _, c := range touched {
		name := c.String()
		if p.counted[name] {
			continue
		}
		r := p.view.rows[name]
		published := r != nil && r.Key != nil
		spec, desired := p.desired.Cells[c]
		if !desired {
			if published {
				p.counted[name] = true
				w.cells++
				w.local++
			}
			continue
		}
		refs := spec.InputRefs()
		if (!refresh || !mine[c]) && published && r.Fingerprint != nil &&
			*r.Fingerprint == offlinemap.FingerprintOf(refs, offlinemap.SchemaMajor) {
			continue
		}
		p.counted[name] = true
		w.cells++
		if (!refresh || !mine[c]) && published && onSchemaMajor(r.Schema) && r.Build != nil &&
			offlinemap.ShrinkableFrom(refs, r.Inputs) {
			w.local++
			continue
		}
		w.download = append(w.download, spec)
	}
	if p.desired.Overview && !p.view.overviewPublished() && !p.counted[offlinemap.OverviewID] {
		p.counted[offlinemap.OverviewID] = true
		w.overview = true
	}
	return w
}

// readGate reads the gate once per preview.
func (p *offlinePlanner) readGate(ctx context.Context) (*OfflineGate, error) {
	if !p.gateRead && p.env.Gate != nil {
		p.gate, p.gateErr = p.env.Gate(ctx)
		p.gateRead = true
	}
	return p.gate, p.gateErr
}

// upstreamReason maps an upstream failure to the reason of
// WarnOfflineUpstreamUnavailable.
func upstreamReason(err error) string {
	switch {
	case errors.Is(err, offlinemap.ErrNoBuild):
		return OfflineUpstreamNoBuild
	case errors.Is(err, context.DeadlineExceeded):
		return OfflineUpstreamTimeout
	}
	return OfflineUpstreamUnreachable
}

// resolveBuild returns the build the change's cells would be cut from: the
// newest served build for a refresh (rule 1), else the target while it is
// served, else Resolve (rule 3).
func (p *offlinePlanner) resolveBuild(ctx context.Context, refresh bool) (string, error) {
	if b, ok := p.builds[refresh]; ok {
		return b, nil
	}
	ctx, cancel := context.WithTimeout(ctx, offlinePlanResolveTimeout)
	defer cancel()
	up := p.env.Upstream
	var build string
	switch {
	case refresh:
		b, err := up.Latest(ctx)
		if err != nil {
			return "", err
		}
		build = b
	default:
		if t := p.view.state.TargetBuild; t != nil {
			ok, err := up.Served(ctx, *t)
			if err != nil {
				return "", err
			}
			if ok {
				build = *t
			}
		}
		if build == "" {
			res, err := up.Resolve(ctx)
			if err != nil {
				return "", err
			}
			build = res.Build
		}
	}
	p.builds[refresh] = build
	return build, nil
}

// open returns the source of build, opened once per preview.
func (p *offlinePlanner) open(ctx context.Context, build string) (*offlinemap.Source, error) {
	if s, ok := p.sources[build]; ok {
		return s, nil
	}
	s, err := p.env.Upstream.Open(ctx, build)
	if err != nil {
		return nil, err
	}
	p.sources[build] = s
	return s, nil
}

// bytesPerSecond is the measured download rate, else the start value.
func (p *offlinePlanner) bytesPerSecond() float64 {
	if r := p.view.state.BytesPerSecond; r != nil && *r > 0 {
		return *r
	}
	return offlineStartBytesPerSecond
}

// plan previews the offline map of one area's change (before nil for an
// add). It returns nil when the change gives the offline map no work, the
// warnings, and the area's need on the offline map volume (nil without
// downloads).
func (p *offlinePlanner) plan(ctx context.Context, before *Area, after Area) (*OfflinePlan, []PlanWarning, *tasks.VolumeNeed) {
	changed, refresh := offlineChanged(before, after)
	if !changed {
		return nil, nil, nil
	}
	id := after.ID
	warn := func(code string, params map[string]any) PlanWarning {
		params["area"] = id
		return PlanWarning{Code: code, Params: params}
	}
	var warns []PlanWarning
	gains := hasOfflineMap(after) && (before == nil || !hasOfflineMap(*before))
	if gains {
		gate, err := p.readGate(ctx)
		switch {
		case err != nil:
			warns = append(warns, warn(WarnOfflineUnavailable, map[string]any{"reason": OfflineNoWorker}))
		case gate != nil && gate.Unavailable != "":
			warns = append(warns, warn(WarnOfflineUnavailable, map[string]any{"reason": gate.Unavailable}))
		}
		if p.env.Legacy != nil && !p.confirmed && !p.view.overviewPublished() {
			if info, ok := p.env.Legacy(ctx); ok {
				warns = append(warns, warn(WarnOfflineLegacyArchive, map[string]any{
					"path": info.Path, "bytes": info.Size, "modified_at": info.ModTime.UTC()}))
			}
		}
	}

	op := &OfflinePlan{Basis: BasisMeasured}
	var spec offlinemap.AreaSpec
	hasArea := false
	if hasOfflineMap(after) {
		op.MaxZoom = *after.OfflineMaxZoom
		var ok bool
		spec, _, ok = offlineSpecOf(after)
		hasArea = ok
	}
	w := p.work(before, after, refresh)
	op.Cells, op.LocalCells = w.cells, w.local
	if len(w.download) == 0 && !w.overview && !hasArea {
		return op, warns, nil
	}
	if p.env.Upstream == nil {
		warns = append(warns, warn(WarnOfflineUpstreamUnavailable, map[string]any{"reason": OfflineUpstreamNotConfigured}))
		return op, warns, nil
	}
	build, err := p.resolveBuild(ctx, refresh)
	if err != nil {
		warns = append(warns, warn(WarnOfflineUpstreamUnavailable, map[string]any{"reason": upstreamReason(err)}))
		return op, warns, nil
	}
	op.Build = build

	var byZoom map[int]uint64
	key := offlineEstimateKey{geomHash: spec.GeomHash, build: build}
	cached := false
	if hasArea {
		byZoom, cached = cachedAreaFigures(key, p.now)
	}
	req := offlinemap.EstimateRequest{Overview: w.overview, Cells: w.download}
	if hasArea && !cached {
		req.Area = &spec
	}
	var est offlinemap.EstimateResult
	if req.Overview || len(req.Cells) > 0 || req.Area != nil {
		ectx, cancel := context.WithTimeout(ctx, offlinePlanEstimateTimeout)
		defer cancel()
		src, err := p.open(ectx, build)
		if err == nil {
			est, err = offlinemap.Estimate(ectx, src, req)
		}
		if err != nil {
			if mm, ok := errors.AsType[*offlinemap.SchemaMismatchError](err); ok {
				warns = append(warns, warn(WarnOfflineSchemaMismatch, map[string]any{
					"schema": mm.Version.Raw, "supported_major": mm.Supported}))
			} else {
				warns = append(warns, warn(WarnOfflineUpstreamUnavailable, map[string]any{"reason": upstreamReason(err)}))
			}
			return op, warns, nil
		}
		if req.Area != nil {
			byZoom = est.AreaByZoom
			storeAreaFigures(key, byZoom, p.now)
		}
	}
	if hasArea {
		op.Bytes = int64(byZoom[op.MaxZoom])
		op.ByZoom = map[int]int64{}
		for z := 10; z <= MaxOfflineDetail; z++ {
			op.ByZoom[z] = int64(byZoom[z])
		}
	}
	var files, largest int64
	for _, t := range est.Targets {
		if t.Empty {
			continue
		}
		op.DownloadBytes += int64(t.DownloadBytes)
		if t.Target.Overview {
			op.OverviewDownloadBytes += int64(t.DownloadBytes)
		}
		files += int64(t.FileBytes)
		largest = max(largest, int64(t.FileBytes))
	}
	op.Seconds = float64(op.DownloadBytes) / p.bytesPerSecond()
	if len(w.download) > 0 {
		if dates := p.neighbourBuilds(w.download, build); len(dates) > 0 {
			warns = append(warns, warn(WarnOfflineSeams, map[string]any{"build_date": build, "neighbour_dates": dates}))
		}
	}
	if files == 0 {
		return op, warns, nil
	}
	need := &tasks.VolumeNeed{Volume: tasks.VolumeOfflineMap, Transient: largest, Measured: true}
	if p.env.Store != offlinemap.StoreKindS3 {
		// The local store keeps every new archive beside the one it
		// replaces until that one is collected.
		need.Persistent = files
	}
	return op, warns, need
}

// neighbourBuilds returns the builds, other than build, of the published
// desired cells next to the downloaded cells that this preview does not
// rebuild, sorted. Neighbours wrap around the antimeridian (x), not around
// the poles (y).
func (p *offlinePlanner) neighbourBuilds(download []offlinemap.CellSpec, build string) []string {
	rebuilt := map[offlinemap.CellID]bool{}
	for _, s := range download {
		rebuilt[s.Cell] = true
	}
	seen := map[string]bool{}
	for _, s := range download {
		for dx := -1; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				x := (int64(s.Cell.X) + int64(dx) + offlinemap.CellsPerAxis) % offlinemap.CellsPerAxis
				y := int64(s.Cell.Y) + int64(dy)
				if y < 0 || y >= offlinemap.CellsPerAxis {
					continue
				}
				c := offlinemap.CellID{X: uint32(x), Y: uint32(y)}
				if rebuilt[c] {
					continue
				}
				if _, ok := p.desired.Cells[c]; !ok {
					continue
				}
				if r := p.view.rows[c.String()]; r != nil && r.Key != nil && r.Build != nil && *r.Build != build {
					seen[*r.Build] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
