package geodata

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Plan shapes (POST /admin/geodata/plan)
// ---------------------------------------------------------------------------

// Basis of an estimate.
const (
	BasisDefault  = "default"  // rests on start values: "grobe Schätzung"
	BasisMeasured = "measured" // from earlier runs on this installation
)

// Plan warning codes.
const (
	WarnLongRun           = "long_run"           // {area, seconds}: the area is estimated above 12 h
	WarnRedownloadNeeded  = "redownload_needed"  // {area, source, download_bytes}: too old to patch, planned as a download
	WarnSourceShared      = "source_shared"      // {area, source, areas}: removal keeps the source file, other areas use it
	WarnSizeUnknown       = "size_unknown"       // {source}: no size known for the source file
	WarnDatabaseUnchecked = "database_unchecked" // {bytes}: database growth that the disk check cannot see
	WarnDiskCheckFailed   = "disk_check_failed"  // {errors}: a volume could not be probed
	// {area, kind, areas}: a build of the area may rewrite cells of kind that
	// the other areas share (harmless, the builders are inclusive).
	WarnSharedCells = "shared_cells"
	// {area}: the area's explicit category list names no category this
	// version knows; its import fails until an admin picks categories.
	WarnCategoriesUnknown = "categories_unknown"
	// {area, source}: a refresh or reimport of the area meets a source that
	// no longer exists upstream; fetching it fails with source_gone.
	WarnSourceGone = "source_gone"
)

// PlanVolume is the space one step needs on one volume.
type PlanVolume struct {
	Name       string `json:"name"`
	Persistent int64  `json:"persistent"`
	Transient  int64  `json:"transient"`
	// The net change cannot be inferred when a replacement lacks either size.
	PersistentUnknown bool `json:"persistent_unknown,omitempty"`
	// Never rely on a future saving to fund an earlier download in this step.
	savings int64
}

// PlanStep is one step the apply run would execute for an area.
type PlanStep struct {
	Step               StepID       `json:"step"`
	Cells              int          `json:"cells,omitempty"`
	DownloadBytes      int64        `json:"download_bytes,omitempty"`
	Volumes            []PlanVolume `json:"volumes"`
	DatabasePersistent int64        `json:"database_persistent,omitempty"`
	DatabaseTransient  int64        `json:"database_transient,omitempty"`
	// FreedBytes is the space a removal step gives back (source files and
	// a rectangle's extract).
	FreedBytes int64   `json:"freed_bytes,omitempty"`
	Seconds    float64 `json:"seconds,omitempty"`
	// Basis is measured only when every figure of the step is.
	Basis string `json:"basis"`
	// Conditional marks a step that runs only when the source_fetch before
	// it changes a source (a patch may find nothing new). The preview
	// counts it, so its figures are an upper estimate.
	Conditional bool `json:"conditional,omitempty"`

	sizeMeasured    bool // volume figures measured
	dbMeasured      bool // database figures measured
	secondsMeasured bool // Seconds measured
	removal         bool // a removal step: no duration estimate needed
}

// DiskNeed returns the step's estimate in the shape of the disk check.
func (s PlanStep) DiskNeed() tasks.DiskNeed {
	n := tasks.DiskNeed{
		DatabasePersistent: s.DatabasePersistent, DatabaseTransient: s.DatabaseTransient,
		DatabaseMeasured: s.dbMeasured,
	}
	for _, v := range s.Volumes {
		n.Volumes = append(n.Volumes, tasks.VolumeNeed{
			Volume: v.Name, Persistent: max(v.Persistent+v.savings, 0), Transient: v.Transient, Measured: s.sizeMeasured,
		})
	}
	return n
}

// AreaPlan is the work of one area.
type AreaPlan struct {
	ID    string     `json:"id"`
	Steps []PlanStep `json:"steps"`
	// Seconds is the estimated duration of the area's work (§ time limit):
	// the sum of the steps when every step has a measured figure, else the
	// larger of the measured sum and the start value per megabyte of the
	// area's source files (StartSecondsPerSourceMB, or
	// StartSecondsPerSourceMBMapOnly for map data alone).
	Seconds float64 `json:"seconds"`
	Basis   string  `json:"basis"`
	// Sources lists the files chosen for a rectangle or used by map data.
	Sources []PlanSource `json:"sources,omitempty"`
	// Offline is the work of the change on the offline map, built by
	// geodata.offline_map; omitted when the change gives it none. It is
	// not part of Steps, Seconds or DiskNeed (the area run's figures).
	Offline *OfflinePlan `json:"offline,omitempty"`
}

// PlanSource is a map source in the plan.
type PlanSource struct {
	ID    string `json:"id"`
	Label string `json:"label"` // catalogue label
	// State is the geo_sources state; "known" for a source without row.
	State string `json:"state"`
	// SourceTimestamp dates the installed file, before any planned fetch.
	SourceTimestamp *time.Time `json:"source_timestamp,omitempty"`
	// Fetch is FetchDownload or FetchPatch only if the step acts on this file.
	Fetch string `json:"fetch,omitempty"`
	// DownloadBytes is the estimated full download (0 if unknown or not needed).
	DownloadBytes int64 `json:"download_bytes"`
}

// DiskNeed returns the estimate of the whole area for the disk check: the
// volumes of every step (persistent figures add up, the largest transient
// counts) and the database figures.
func (p AreaPlan) DiskNeed() tasks.DiskNeed {
	n := tasks.DiskNeed{DatabaseMeasured: true}
	for _, s := range p.Steps {
		sn := s.DiskNeed()
		n.Volumes = append(n.Volumes, sn.Volumes...)
		n.DatabasePersistent += sn.DatabasePersistent
		n.DatabaseTransient = max(n.DatabaseTransient, sn.DatabaseTransient)
		if (sn.DatabasePersistent > 0 || sn.DatabaseTransient > 0) && !sn.DatabaseMeasured {
			n.DatabaseMeasured = false
		}
	}
	if n.DatabasePersistent == 0 && n.DatabaseTransient == 0 {
		n.DatabaseMeasured = false
	}
	return n
}

// HasStep reports whether the plan contains step.
func (p AreaPlan) HasStep(step StepID) bool {
	return slices.ContainsFunc(p.Steps, func(s PlanStep) bool { return s.Step == step })
}

// Step returns the planned step id.
func (p AreaPlan) Step(id StepID) (PlanStep, bool) {
	i := slices.IndexFunc(p.Steps, func(s PlanStep) bool { return s.Step == id })
	if i < 0 {
		return PlanStep{}, false
	}
	return p.Steps[i], true
}

// PlanFileSystem is the need of the plan on one file system.
type PlanFileSystem struct {
	Volumes   []string `json:"volumes"`
	NeedBytes int64    `json:"need_bytes"` // Σ persistent + largest transient, without margin and reserve
	FreeBytes int64    `json:"free_bytes"`
	// MissingBytes is what the disk check misses on this file system, with
	// its margins and reserve (0 when OK). It can be positive while
	// NeedBytes < FreeBytes.
	MissingBytes int64 `json:"missing_bytes"`
	OK           bool  `json:"ok"`
}

// PlanTotals sums a plan.
type PlanTotals struct {
	DownloadBytes int64            `json:"download_bytes"`
	FileSystems   []PlanFileSystem `json:"filesystems"`
	DatabaseBytes int64            `json:"database_bytes"` // Σ persistent + largest transient
}

// PlanWarning is a hint of the plan.
type PlanWarning struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// Plan is the preview of hypothetical changes.
type Plan struct {
	Areas    []AreaPlan    `json:"areas"`
	Totals   PlanTotals    `json:"totals"`
	OK       bool          `json:"ok"` // the disk check passes (with its margins and reserve)
	Warnings []PlanWarning `json:"warnings"`
}

// ChangeOp is the kind of a hypothetical change.
type ChangeOp string

// Change kinds of POST /plan.
const (
	ChangeAdd        ChangeOp = "add"
	ChangeUpdate     ChangeOp = "update"
	ChangeRemove     ChangeOp = "remove"
	ChangeRefresh    ChangeOp = "refresh"
	ChangeRedownload ChangeOp = "redownload"
	ChangeRebuild    ChangeOp = "rebuild"
	ChangeReimport   ChangeOp = "reimport"
	// ChangeRetry previews "Erneut versuchen": the area as stored, with its
	// pending work (also a pending delete). ErrNothingPending without work.
	ChangeRetry ChangeOp = "retry"
)

// PlanChange is one hypothetical change.
type PlanChange struct {
	Op   ChangeOp       `json:"op"`
	ID   string         `json:"id,omitempty"`   // every op but add
	Area *PlanAreaInput `json:"area,omitempty"` // add, update
}

// PlanAreaInput is the area part of an add or update change.
type PlanAreaInput struct {
	Kind       string    `json:"kind,omitempty"`      // add: "catalog" (default) or "bbox"
	RegionID   string    `json:"region_id,omitempty"` // add catalog: catalogue region id
	Label      string    `json:"label,omitempty"`     // add bbox: the name
	BBox       *BBox     `json:"bbox,omitempty"`      // add bbox: the rectangle
	Features   []string  `json:"features,omitempty"`  // add: required; update: nil = unchanged
	Categories *[]string `json:"categories,omitempty"`
	// OfflineDetail is the detail level of offline_map (as NewArea and
	// EditRequest take it); nil: DefaultOfflineDetail on an add or a gain,
	// else unchanged.
	OfflineDetail *int `json:"offline_detail,omitempty"`
}

// ErrUnknownRegion is returned for an add of a region the catalogue does not
// know.
var ErrUnknownRegion = errors.New("geodata: unknown catalogue region")

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

// SizeProber asks the download server for the size of a file (one HEAD
// request).
type SizeProber interface {
	ContentLength(ctx context.Context, url string) (int64, error)
}

// HeadClient is the part of the download client a HeadSizeProber uses.
type HeadClient interface {
	Head(ctx context.Context, url string) (*http.Response, error)
}

// HeadSizeProber is a SizeProber over a HEAD-capable client.
type HeadSizeProber struct{ Client HeadClient }

// ContentLength returns the announced length of url.
func (p HeadSizeProber) ContentLength(ctx context.Context, url string) (int64, error) {
	resp, err := p.Client.Head(ctx, url)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, fmt.Errorf("size of %s: HTTP %d", url, resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return 0, fmt.Errorf("size of %s: no length announced", url)
	}
	return resp.ContentLength, nil
}

// ReplicationProber returns the current sequence of a replication URL (one
// small request for its state file).
type ReplicationProber interface {
	CurrentSequence(ctx context.Context, replicationURL string) (int64, error)
}

// PlanEnv is what planning needs.
type PlanEnv struct {
	DB      Querier
	Volumes Volumes
	// CheckDisk evaluates a DiskNeed; nil: tasks.CheckDisk (default engine).
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// Sizes probes unknown source sizes; nil: the catalogue value is used.
	Sizes SizeProber
	// Replication checks whether a source is too old to patch; nil: judged
	// by the age of its data.
	Replication ReplicationProber
	// Now returns the current time; nil: time.Now.
	Now func() time.Time
	// MaxBBoxSqDeg is the setting geodata.max_bbox_sq_deg, the largest
	// rectangle of an add; 0: DefaultMaxBBoxSqDeg.
	MaxBBoxSqDeg float64
	// Versions is the environment of the input versions the preview compares
	// stored cells with (its Mode is replaced by the policy's segment mode).
	// A zero Dirs falls back to Volumes.Dirs.
	Versions VersionEnv
	// Policy returns the derived data policy; nil: manual, download.
	Policy func() Policy
	// Offline is what the offline map part of a preview needs.
	Offline OfflinePlanEnv

	// budget bounds the outbound probes of one preview (nil: unbounded).
	budget *probeBudget
}

// Bounds of the outbound probes (sizes, replication states) of one preview,
// so that a large preview does not block its request for minutes. Beyond
// them the catalogue's size estimate and the age of the data stand in.
// Variables for tests.
var (
	maxPlanProbes    = 10
	maxPlanProbeTime = 10 * time.Second
)

// probeBudget is what is left of the outbound probes of one preview.
type probeBudget struct {
	left     int
	deadline time.Time // wall clock
}

// withProbeBudget returns env with a fresh probe budget.
func (e PlanEnv) withProbeBudget() PlanEnv {
	e.budget = &probeBudget{left: maxPlanProbes, deadline: time.Now().Add(maxPlanProbeTime)}
	return e
}

// probeContext returns the context for one outbound probe, bounded by the
// budget's deadline; false when the budget is used up.
func (e PlanEnv) probeContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	b := e.budget
	if b == nil {
		return ctx, func() {}, true
	}
	if b.left <= 0 || !time.Now().Before(b.deadline) {
		return nil, nil, false
	}
	b.left--
	c, cancel := context.WithDeadline(ctx, b.deadline)
	return c, cancel, true
}

// contentLength probes the size of url within the budget.
func (e PlanEnv) contentLength(ctx context.Context, url string) (int64, bool) {
	pctx, cancel, ok := e.probeContext(ctx)
	if !ok {
		return 0, false
	}
	defer cancel()
	n, err := e.Sizes.ContentLength(pctx, url)
	return n, err == nil && n > 0
}

// policy returns the derived data policy of the preview.
func (e PlanEnv) policy() Policy {
	if e.Policy == nil {
		return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	}
	return e.Policy()
}

// versionEnv returns the version environment under policy p.
func (e PlanEnv) versionEnv(p Policy) VersionEnv {
	env := e.Versions
	if env.Dirs == (Dirs{}) {
		env.Dirs = e.Volumes.Dirs
	}
	return p.VersionEnv(env)
}

func (e PlanEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e PlanEnv) checkDisk(ctx context.Context, n tasks.DiskNeed) tasks.DiskCheck {
	if e.CheckDisk != nil {
		return e.CheckDisk(ctx, n)
	}
	return tasks.CheckDisk(ctx, n)
}

// ---------------------------------------------------------------------------
// Start values and rates
// ---------------------------------------------------------------------------

const mb = 1 << 20

// Start values of the plan, measured on the reference instance; replaced by
// this installation's medians as soon as it has its own figures.
const (
	startDEMCellBytes          = 26 * mb // HGT cell kept
	startDEMCellTransientBytes = 35 * mb // source file while it is converted
	startRoutingTileBytes      = 38 * mb
	startCoverageCellBytes     = 24 * mb // all layers of a cell
	startSegmentBytes          = 41 * mb
	// startDBPerSourceByte is the growth of the OSM tables per source byte
	// of a first import (measured 3.5 to 3.7; 4.6 to 4.9 with the
	// enrichment, which startDBEnrichPerSourceByte books).
	startDBPerSourceByte = 4
	// startDBEnrichPerSourceByte is the growth of the OSM tables per source
	// byte of the first enrichment of an area, which rewrites its ways
	// (measured 0.86 and 1.35).
	startDBEnrichPerSourceByte = 1
	// startFilteredPerSourceByte is the size of the filtered copy the
	// import keeps beside a source, per source byte (measured 0.67 and
	// 0.79).
	startFilteredPerSourceByte = 0.8
	// startDBPeakPerSourceByte is the database's peak growth during any
	// import per source byte: the staging import exists beside the tables
	// it replaces. Measured 5.9 for a 48 MB source and 12.6 to 12.7 for a
	// 308 MB source, whose peak was 2.76 times the region's table size;
	// the larger value stands, so that a mid-sized import is not
	// understated.
	startDBPeakPerSourceByte = 13
)

// Start values of the duration per cell of the grid steps, used while a step
// has no rate measured on this installation and the area's plan has no OSM
// step (whose per-megabyte start value covers the whole area). Rough: no
// complete measurement exists yet.
var startSecondsPerCell = map[StepID]float64{
	StepDEMDownload:     20,  // one elevation cell (about 25 MB) downloaded and converted
	StepBRouterSegments: 30,  // one 5° segment (about 40 MB) downloaded
	StepCoverageBuild:   120, // every layer of one cell built from the OSM tables
	StepRoutingTiles:    120, // one routing tile built from the OSM tables
}

// minCellsForMedian is the number of present cells of a kind from which
// their median size replaces the start value.
const minCellsForMedian = 5

// sourceRefreshAfter is the age after which a remembered remote size is asked
// again.
const sourceRefreshAfter = 7 * 24 * time.Hour

// maxPatchDiffs is the largest gap a patch closes with daily diffs; a source
// further behind is downloaded again.
const maxPatchDiffs = 90

// rates are this installation's medians.
type rates struct {
	secPerMB map[StepID]float64 // osm_import, osm_enrich
	// secPerMBFetch is the source_fetch rate per fetch kind (FetchDownload,
	// FetchPatch): a download and a patch of the same file take very
	// different times.
	secPerMBFetch map[string]float64
	secPerCell    map[StepID]float64 // the four cell steps
	bytesPerCell  map[CellKind]float64
	dbPerByte     float64 // first-import database growth per source byte
	// dbPerByteMaxSource is the largest source of the imports dbPerByte
	// was measured on.
	dbPerByteMaxSource int64
	dbPeakPerByte      float64
	// dbEnrichPerByte is the database growth of a first enrichment per
	// source byte.
	dbEnrichPerByte float64
	// filteredPerByte is the size of the import's filtered copy per source
	// byte.
	filteredPerByte float64
}

func median(v []float64) (float64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2], true
	}
	return (s[n/2-1] + s[n/2]) / 2, true
}

var cellStepKind = map[StepID]CellKind{
	StepDEMDownload: KindDEMCell, StepBRouterSegments: KindBRouterSegment,
	StepCoverageBuild: KindCoverageTile, StepRoutingTiles: KindRoutingTile,
}

func loadRates(ctx context.Context, q Querier, areas []Area) (rates, error) {
	r := rates{secPerMB: map[StepID]float64{}, secPerMBFetch: map[string]float64{}, secPerCell: map[StepID]float64{},
		bytesPerCell: map[CellKind]float64{}}
	perMB := map[StepID][]float64{}
	perMBFetch := map[string][]float64{}
	perCell := map[StepID][]float64{}
	var dbF, peakF, filteredF, enrichF []float64
	for _, a := range areas {
		for key, st := range a.LastRunStats {
			step := StepID(key)
			if _, ok := cellStepKind[step]; ok {
				if st.Cells > 0 {
					perCell[step] = append(perCell[step], st.Seconds/float64(st.Cells))
				}
				continue
			}
			if st.SourceBytes <= 0 {
				continue
			}
			if step == StepSourceFetch {
				// Only runs that fetched every source the same way.
				if st.Fetch == FetchDownload || st.Fetch == FetchPatch {
					perMBFetch[st.Fetch] = append(perMBFetch[st.Fetch], st.Seconds/(float64(st.SourceBytes)/mb))
				}
				continue
			}
			perMB[step] = append(perMB[step], st.Seconds/(float64(st.SourceBytes)/mb))
			if step == StepOSMEnrich && st.DBBytes > 0 {
				enrichF = append(enrichF, float64(st.DBBytes)/float64(st.SourceBytes))
			}
			if step == StepOSMImport {
				if st.DBBytes > 0 {
					dbF = append(dbF, float64(st.DBBytes)/float64(st.SourceBytes))
					r.dbPerByteMaxSource = max(r.dbPerByteMaxSource, st.SourceBytes)
				}
				if st.DBPeakBytes > 0 {
					peakF = append(peakF, float64(st.DBPeakBytes)/float64(st.SourceBytes))
				}
				if st.FilteredBytes > 0 {
					filteredF = append(filteredF, float64(st.FilteredBytes)/float64(st.SourceBytes))
				}
			}
		}
	}
	for step, v := range perMB {
		r.secPerMB[step], _ = median(v)
	}
	for kind, v := range perMBFetch {
		r.secPerMBFetch[kind], _ = median(v)
	}
	for step, v := range perCell {
		r.secPerCell[step], _ = median(v)
	}
	r.dbPerByte, _ = median(dbF)
	r.dbPeakPerByte, _ = median(peakF)
	r.filteredPerByte, _ = median(filteredF)
	r.dbEnrichPerByte, _ = median(enrichF)

	// Before the first run of this version the import duration recorded by
	// the pipeline, scaled by the source size, stands for the import step.
	if _, ok := r.secPerMB[StepOSMImport]; !ok {
		var v float64
		err := q.QueryRow(ctx, `
			SELECT COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY import_duration_s / (pbf_size_bytes / 1048576.0)), 0)
			  FROM osm_import_regions
			 WHERE status = 'imported' AND import_duration_s > 0 AND pbf_size_bytes > 0`).Scan(&v)
		if err != nil {
			return rates{}, fmt.Errorf("plan: import durations: %w", err)
		}
		if v > 0 {
			r.secPerMB[StepOSMImport] = v
		}
	}
	// Cell sizes vary by a factor of ten with terrain and road density: the
	// median stands only on enough cells, so that one large cell (an
	// adopted alpine tile, say) does not decide the estimate of every area.
	rows, err := q.Query(ctx, `
		SELECT kind, percentile_cont(0.5) WITHIN GROUP (ORDER BY size_bytes)
		  FROM geo_artifacts WHERE state = 'present' AND size_bytes > 0
		 GROUP BY kind HAVING count(*) >= $1`, minCellsForMedian)
	if err != nil {
		return rates{}, fmt.Errorf("plan: cell sizes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k string
			v float64
		)
		if err := rows.Scan(&k, &v); err != nil {
			return rates{}, err
		}
		r.bytesPerCell[CellKind(k)] = v
	}
	return r, rows.Err()
}

// ---------------------------------------------------------------------------
// Inputs of one area
// ---------------------------------------------------------------------------

// areaInputs is the data the steps of an area are decided on.
type areaInputs struct {
	sources      map[string]Source // by id; a source without row is absent
	sizes        map[string]planSize
	importedCats []string // osm_import_regions.categories; nil without row
	cells        map[CellKind]CellCounts
	// build holds, per grid kind of the area's features, the desired cells
	// of its bbox that are missing, failed or outdated (CellsToBuild).
	build map[CellKind]CellStatus
	// policy is the derived data policy the run would apply.
	policy Policy
	// tiles is what the routing tiles on disk hold (landmark estimate).
	tiles  tileNodes
	tooOld map[string]bool // source id → too old to patch
	// filtered is the state of each source's filtered copy on disk.
	filtered map[string]filteredCopy
	// extract is the own file of a rectangle area with map data.
	extract extractFile
}

// extractFile is the estimate of a rectangle's own file, cut out of its
// sources by osm_extract.
type extractFile struct {
	bytes    int64        // estimated size
	present  int64        // size of the file on disk; 0 without one
	filtered filteredCopy // the import's filtered copy of it
	// stale: the file is missing or older than a source file on disk, so an
	// import cuts it again (ensureExtract) when osm_extract does not run.
	stale bool
}

// minExtractBytes is the smallest estimate of a rectangle's own file.
const minExtractBytes = 10 * mb

// countryBoundaryShare is the allowance for the country boundaries
// osm_extract copies whole out of a country or territory source (relations
// with admin_level=2 and their members), which the extract keeps, as a share
// of the source's size. Measured copies were 1.3 to 3.5 % of their source
// (0.12 MB of a 3.5 MB file to 5.4 MB of a 430 MB one).
const countryBoundaryShare = 0.05

// minCountryBoundaryBytes is the smallest country boundary allowance.
const minCountryBoundaryBytes = 1 * mb

// countryBoundaryAllowance returns the allowance for the country boundaries
// of a country or territory source of the given size.
func countryBoundaryAllowance(sourceBytes int64) float64 {
	return max(countryBoundaryShare*float64(sourceBytes), minCountryBoundaryBytes)
}

// extractEstimate returns the estimated size of a rectangle's own file: per
// source its size times the share of its catalogue bbox the rectangle
// covers (a source the catalogue does not know counts whole), plus, with
// boundaries (countryBoundariesWanted), countryBoundaryAllowance per country
// or territory source; at least minExtractBytes.
func extractEstimate(b BBox, sources []string, sizes map[string]planSize, boundaries bool) int64 {
	var est float64
	for _, id := range sources {
		share := 1.0
		if r, ok := osm.RegionByID(id); ok {
			share = bboxShare(b, RegionBBox(r))
			if boundaries && (r.Class == osm.ClassCountry || r.Class == osm.ClassTerritory) {
				est += countryBoundaryAllowance(sizes[id].bytes)
			}
		}
		est += share * float64(sizes[id].bytes)
	}
	return max(int64(est), minExtractBytes)
}

// bboxShare returns the share of src that b covers (0..1); 1 for a
// degenerate src.
func bboxShare(b, src BBox) float64 {
	full := src.AreaSqDeg()
	if full <= 0 {
		return 1
	}
	w := min(b.MaxLon, src.MaxLon) - max(b.MinLon, src.MinLon)
	h := min(b.MaxLat, src.MaxLat) - max(b.MinLat, src.MinLat)
	if w <= 0 || h <= 0 {
		return 0
	}
	return min(w*h/full, 1)
}

// importFile is a file osm_import reads: a source of a catalogue area, or
// the own file of a rectangle.
type importFile struct {
	bytes    int64
	measured bool
	filtered filteredCopy
}

// importFiles returns the files osm_import of a reads.
func (in areaInputs) importFiles(a Area) []importFile {
	if a.Kind == AreaKindBBox {
		return []importFile{{bytes: in.extract.bytes, filtered: in.extract.filtered}}
	}
	out := make([]importFile, 0, len(a.SourceIDs))
	for _, id := range a.SourceIDs {
		out = append(out, importFile{bytes: in.sizes[id].bytes, measured: in.sizes[id].measured, filtered: in.filtered[id]})
	}
	return out
}

// importBytes returns the size of the files osm_import of a reads.
func (in areaInputs) importBytes(a Area) int64 {
	var n int64
	for _, f := range in.importFiles(a) {
		n += f.bytes
	}
	return n
}

// sourceBytes returns the size of a's source files.
func (in areaInputs) sourceBytes(a Area) int64 {
	var n int64
	for _, id := range a.SourceIDs {
		n += in.sizes[id].bytes
	}
	return n
}

// filteredCopy is the filtered copy of a source the import keeps.
type filteredCopy struct {
	exists bool
	fresh  bool // newer than the source: the import reuses it
}

type planSize struct {
	bytes    int64
	measured bool // exact (file or server), not the catalogue's estimate
	// If a remote replacement size is unavailable, bytes is only a fallback
	// for the scratch space, import and time budgets, never a download quote.
	replacementUnknown bool
}

func (s planSize) downloadBytes() int64 {
	if s.replacementUnknown {
		return 0
	}
	return s.bytes
}

// loadInputs reads the inputs of area a; areas is the full list of areas
// (stored, or as a preview's changes leave them) the input versions of its
// cells are computed from.
func (e PlanEnv) loadInputs(ctx context.Context, a Area, areas []Area) (areaInputs, []PlanWarning, error) {
	in := areaInputs{sources: map[string]Source{}, sizes: map[string]planSize{}, tooOld: map[string]bool{},
		cells: map[CellKind]CellCounts{}, filtered: map[string]filteredCopy{}, policy: e.policy()}
	var warns []PlanWarning
	srcs, err := ListSources(ctx, e.DB, a.SourceIDs)
	if err != nil {
		return areaInputs{}, nil, err
	}
	for _, s := range srcs {
		in.sources[s.ID] = s
	}
	// An independent offline edit can show installed file dates without
	// probing the files, their patchability, or any of the area-run inputs.
	if !a.Pending() {
		return in, nil, nil
	}
	// Only osm_data has a source step (fetch, import, enrichment read the
	// file); without it the area's sources are neither sized nor probed.
	var sized []string
	if a.HasFeature(FeatureOSMData) {
		sized = a.SourceIDs
	}
	fetch := !a.HasOp(OpDelete) && HasWork(StepSourceFetch, planWorkState(a, in))
	for _, id := range sized {
		s, ok := in.sources[id]
		if fetch && s.State == SourcePresent && a.RefreshRequestedAt != nil && !a.HasOp(OpRedownload) {
			in.tooOld[id] = e.tooOldToPatch(ctx, s)
		}
		replace := fetch && s.State == SourcePresent && sourceFetchKind(a, in, id) == FetchDownload
		size, err := e.sourceSize(ctx, id, s, ok, replace)
		if err != nil {
			return areaInputs{}, nil, err
		}
		if size.replacementUnknown {
			warns = append(warns, PlanWarning{Code: WarnSizeUnknown, Params: map[string]any{"source": id, "replacement": true}})
		} else if size.bytes <= 0 {
			warns = append(warns, PlanWarning{Code: WarnSizeUnknown, Params: map[string]any{"source": id}})
		}
		in.sizes[id] = size
		in.filtered[id] = e.filteredCopy(id)
	}
	if a.Kind == AreaKindBBox {
		// The extract on disk counts for a removal too, which may come
		// with map data no longer wanted.
		if path, err := e.Volumes.Dirs.SourcePath(a.ID); err == nil {
			size, mod, ok, _ := statFile(path)
			if ok {
				in.extract.present = size
			}
			in.extract.stale = !ok || e.sourceNewerThan(a.SourceIDs, mod)
		}
		if a.HasFeature(FeatureOSMData) {
			in.extract.bytes = extractEstimate(a.BBox, a.SourceIDs, in.sizes, countryBoundariesWanted(a.Categories))
			in.extract.filtered = e.filteredCopy(a.ID)
		}
	}
	var cats []string
	err = e.DB.QueryRow(ctx, `SELECT categories FROM osm_import_regions WHERE region_id = $1`, a.ID).Scan(&cats)
	switch {
	case err == nil:
		if cats == nil {
			cats = []string{}
		}
		in.importedCats = cats
	case !errors.Is(err, pgx.ErrNoRows):
		return areaInputs{}, nil, fmt.Errorf("plan: imported categories of %s: %w", a.ID, err)
	}
	for _, f := range a.Features {
		kind, ok := f.CellKind()
		if !ok {
			continue
		}
		c, err := CountCells(ctx, e.DB, kind, CellIDsFor(kind, a.BBox))
		if err != nil {
			return areaInputs{}, nil, err
		}
		in.cells[kind] = c
	}
	build, err := AreaCellStatus(ctx, e.DB, e.versionEnv(in.policy), a, areas)
	if err != nil {
		return areaInputs{}, nil, fmt.Errorf("plan: %w", err)
	}
	in.build = build
	if a.HasFeature(FeatureRoutingBadRouter) {
		if dir, ok := e.Volumes.Dirs.KindDir(KindRoutingTile); ok {
			in.tiles = readTileNodes(dir)
		}
	}
	return in, warns, nil
}

// sourceNewerThan reports whether a source file of ids on disk was written
// after t (the rule of ensureExtract).
func (e PlanEnv) sourceNewerThan(ids []string, t time.Time) bool {
	for _, id := range ids {
		path, err := e.Volumes.Dirs.SourcePath(id)
		if err != nil {
			continue
		}
		if _, mod, ok, _ := statFile(path); ok && mod.After(t) {
			return true
		}
	}
	return false
}

// filteredCopy returns the state of the filtered copy of source id on the
// osm volume (none without the volume).
func (e PlanEnv) filteredCopy(id string) filteredCopy {
	path, err := e.Volumes.Dirs.SourcePath(id)
	if err != nil {
		return filteredCopy{}
	}
	_, srcMod, srcOK, _ := statFile(path)
	_, mod, ok, _ := statFile(osm.FilteredPath(path))
	return filteredCopy{exists: ok, fresh: ok && srcOK && mod.After(srcMod)}
}

// sourceSize returns the expected input size. A present row records the
// installed file, even when SizeCheckedAt is recent. A full replacement
// must probe the remote file separately and leave that row untouched.
func (e PlanEnv) sourceSize(ctx context.Context, id string, s Source, exists, replace bool) (planSize, error) {
	if !replace && exists && s.State == SourcePresent && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	now := e.now()
	if !replace && exists && s.SizeBytes != nil && s.SizeCheckedAt != nil && now.Sub(*s.SizeCheckedAt) < sourceRefreshAfter {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	url := s.PBFURL
	cat, inCat := osm.RegionByID(id)
	if url == "" && inCat {
		url = cat.URL
	}
	if e.Sizes != nil && url != "" {
		if n, ok := e.contentLength(ctx, url); ok {
			if exists && s.State != SourcePresent {
				if err := storeKnownSize(ctx, e.DB, id, n, now); err != nil {
					return planSize{}, err
				}
			}
			return planSize{bytes: n, measured: true}, nil
		}
	}
	if replace {
		fallback := int64(cat.SizeMB) * mb
		if s.SizeBytes != nil {
			fallback = max(fallback, *s.SizeBytes)
		}
		return planSize{bytes: fallback, replacementUnknown: true}, nil
	}
	if exists && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: s.SizeCheckedAt != nil}, nil
	}
	if inCat && cat.SizeMB > 0 {
		return planSize{bytes: int64(cat.SizeMB) * mb}, nil
	}
	return planSize{}, nil
}

// storeKnownSize remembers a probed remote size on an existing source row
// that is not on disk; a present source keeps its file size. A preview never
// creates a row: the size of a source no area lists yet stays in the plan.
func storeKnownSize(ctx context.Context, q Querier, id string, n int64, at time.Time) error {
	if _, err := q.Exec(ctx, `
		UPDATE geo_sources SET size_bytes = $2, size_checked_at = $3, updated_at = now()
		 WHERE id = $1 AND state <> 'present'`, id, n, at); err != nil {
		return fmt.Errorf("plan: store size of %s: %w", id, err)
	}
	return nil
}

// tooOldToPatch reports whether a refresh of the source would need a new
// download, by the rules of the source_fetch step: no stored replication URL
// or sequence (never recorded, or reset by RefreshSourceURLs because the
// feed changed), more than maxPatchDiffs behind the replication server (a
// server behind the stored sequence leaves the file as it is), or, when the
// server cannot be asked (or the probe budget is used up), data older than
// maxPatchDiffs days.
func (e PlanEnv) tooOldToPatch(ctx context.Context, s Source) bool {
	if s.ReplicationURL == nil || *s.ReplicationURL == "" || s.Sequence == nil {
		return true
	}
	if e.Replication != nil {
		if pctx, cancel, ok := e.probeContext(ctx); ok {
			cur, err := e.Replication.CurrentSequence(pctx, *s.ReplicationURL)
			cancel()
			if err == nil {
				return cur-*s.Sequence > maxPatchDiffs
			}
		}
	}
	if s.SourceTimestamp == nil {
		return false
	}
	return e.now().Sub(*s.SourceTimestamp) > maxPatchDiffs*24*time.Hour
}

// ---------------------------------------------------------------------------
// Steps of one area
// ---------------------------------------------------------------------------

type stepBuilder struct {
	r    rates
	plan AreaPlan
	// freed are the sources already counted as freed in this preview.
	freed map[string]bool
	// conditional marks the steps added next as Conditional.
	conditional bool
}

func (b *stepBuilder) add(s PlanStep) {
	s.Basis = BasisDefault
	s.Conditional = b.conditional
	if s.sizeMeasured && (s.dbMeasured || (s.DatabasePersistent == 0 && s.DatabaseTransient == 0)) &&
		(s.secondsMeasured || s.removal) {
		s.Basis = BasisMeasured
	}
	if s.Volumes == nil {
		s.Volumes = []PlanVolume{}
	}
	b.plan.Steps = append(b.plan.Steps, s)
}

// sourceSeconds returns the duration of an OSM step from its rate.
func (b *stepBuilder) sourceSeconds(step StepID, bytes int64) (float64, bool) {
	rate, ok := b.r.secPerMB[step]
	if !ok {
		return 0, false
	}
	return rate * float64(bytes) / mb, true
}

// cellStep adds a grid step over cells cells, newCells of them not on disk
// yet. A step with no cell is shown too: the run executes it (a coverage or
// tile step records the area's new generation although every cell is
// current; a segment step checks present cells upstream), with no space
// and no duration.
func (b *stepBuilder) cellStep(step StepID, kind CellKind, cells, newCells int, persistentStart, transientStart int64) {
	cells = max(cells, 0)
	per, measured := b.r.bytesPerCell[kind]
	if !measured {
		per = float64(persistentStart)
	}
	transient := transientStart
	if transient == 0 {
		transient = int64(per)
	}
	if cells == 0 {
		transient = 0
	}
	s := PlanStep{
		Step: step, Cells: cells, sizeMeasured: measured, dbMeasured: true,
		Volumes: []PlanVolume{{Name: kindVolume(kind), Persistent: int64(per * float64(newCells)), Transient: transient}},
	}
	if rate, ok := b.r.secPerCell[step]; ok {
		s.Seconds, s.secondsMeasured = rate*float64(cells), true
	} else {
		s.Seconds = startSecondsPerCell[step] * float64(cells)
	}
	b.add(s)
}

func kindVolume(kind CellKind) string {
	for _, f := range AllFeatures {
		if slices.Contains(f.CellKinds(), kind) {
			return f.Volume()
		}
	}
	return ""
}

// planWorkState returns the state the apply run would decide the area's steps
// on when it started the area now: the work it would capture, the attempt it
// would continue or begin, and the area's sources, import record and grids.
func planWorkState(a Area, in areaInputs) WorkState {
	w := Work{Rev: a.DesiredRev, RefreshAt: a.RefreshRequestedAt, Ops: SortOps(a.RequestedOps)}
	attempt, _ := continueOrBegin(a.Attempt, w)
	s := WorkState{Area: a, Work: w, Attempt: attempt, ImportedCategories: in.importedCats,
		CellsComplete: map[CellKind]bool{}}
	for _, id := range a.SourceIDs {
		if src, ok := in.sources[id]; ok {
			s.Sources = append(s.Sources, src)
		}
	}
	for kind, c := range in.cells {
		s.CellsComplete[kind] = c.Present+c.Empty >= c.Total
	}
	s.CellsOutdated = map[CellKind]bool{}
	for kind, st := range in.build {
		s.CellsOutdated[kind] = len(st.Outdated) > 0
	}
	s.Policy = in.policy
	return s
}

// advance applies the expected outcome of a previewed step to the state the
// later steps are decided on, as the apply run records it after the step
// succeeded. With fetchChanges a fetched source is taken as changed, so the
// import follows; without, the fetch leaves the sources as they are.
func advance(s *WorkState, step StepID, fetchChanges bool) {
	a := &s.Area
	switch step {
	case StepSourceFetch:
		if !fetchChanges {
			return
		}
		imported := maps.Clone(a.OSMImportedSources)
		for _, id := range a.SourceIDs {
			delete(imported, id)
		}
		a.OSMImportedSources = imported
	case StepOSMImport:
		a.OSMGeneration++
		// The new generation changes the input version of every cell the
		// area's data feeds.
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		if s.CellsOutdated == nil {
			s.CellsOutdated = map[CellKind]bool{}
		}
		for _, kind := range importFedKinds(s.Policy) {
			s.CellsOutdated[kind] = true
		}
	case StepOSMEnrich:
		a.EnrichedGeneration = a.OSMGeneration
	case StepDEMDownload:
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsComplete[KindDEMCell] = true
		s.Attempt.DEMAdded = true
	case StepBRouterSegments:
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsComplete[KindBRouterSegment] = true
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		delete(s.CellsOutdated, KindBRouterSegment)
	case StepCoverageBuild, StepRoutingTiles:
		f := FeatureCoverage
		if step == StepRoutingTiles {
			f = FeatureRoutingBadRouter
		}
		// The cells built are current afterwards; a rebuilt coverage cell
		// makes its routing tile outdated (the tile's version holds the
		// coverage cell's build time).
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		if s.CellsOutdated == nil {
			s.CellsOutdated = map[CellKind]bool{}
		}
		kind, _ := f.CellKind()
		if s.CellsComplete != nil {
			if _, read := s.CellsComplete[kind]; read {
				s.CellsComplete[kind] = true
			}
		}
		s.CellsOutdated[kind] = false
		if step == StepCoverageBuild && s.Area.HasFeature(FeatureRoutingBadRouter) {
			s.CellsOutdated[KindRoutingTile] = true
		}
		derived := maps.Clone(a.DerivedGeneration)
		if derived == nil {
			derived = map[Feature]int64{}
		}
		derived[f] = a.OSMGeneration
		a.DerivedGeneration = derived
	case StepSourceRemove:
		if s.Work.HasOp(OpRemoveOSM) && !s.Work.HasOp(OpDelete) {
			a.OSMGeneration, a.EnrichedGeneration = 0, 0
			a.OSMImportedSources, a.DerivedGeneration = map[string]ImportedSource{}, map[Feature]int64{}
		}
	}
}

// decidedStep is a step the preview expects the run to execute, with the
// state it is decided and estimated on.
type decidedStep struct {
	step  StepID
	state WorkState
}

// decideSteps returns the steps the apply run would execute from s: HasWork,
// the rules of the run, decides each step on a state that every earlier
// step advances as the run records it. A delete runs the removal steps only.
func decideSteps(s WorkState, fetchChanges bool) []decidedStep {
	var steps []StepID
	if s.Work.HasOp(OpDelete) || s.Work.HasOp(OpRemoveOSM) {
		steps = append(steps, RemovalSteps...)
	}
	if !s.Work.HasOp(OpDelete) {
		steps = append(steps, ApplySteps...)
	}
	var out []decidedStep
	for _, step := range steps {
		if !HasWork(step, s) {
			continue
		}
		out = append(out, decidedStep{step: step, state: s})
		advance(&s, step, fetchChanges)
	}
	return out
}

// planSteps returns the steps the apply run would execute for a, with their
// estimates: a step without work is left out, a step done in an attempt that
// is continued is not repeated, and an area without a pending revision (a
// refresh only) runs the OSM steps alone. Whether a fetch changes a source
// is known only after it ran: the preview assumes it does and marks the
// steps that depend on it Conditional.
func planSteps(a Area, in areaInputs, r rates, others []Area) (AreaPlan, []PlanWarning) {
	return planStepsIn(a, in, r, others, map[string]bool{}, claimedCells{})
}

// planStepsIn is planSteps within a preview of several areas: freed holds
// the sources an earlier removal of the preview already counted as freed,
// so that a source shared by two removed areas counts once; claimed holds
// the grid cells an earlier area of the preview already builds or
// downloads, so that a cell shared by two areas counts once (claimedCells).
func planStepsIn(a Area, in areaInputs, r rates, others []Area, freed map[string]bool,
	claimed claimedCells) (AreaPlan, []PlanWarning) {
	b := &stepBuilder{r: r, plan: AreaPlan{ID: a.ID}, freed: freed}
	if !a.Pending() {
		return b.finish(a, in), nil
	}
	s := planWorkState(a, in)
	certain := map[StepID]bool{}
	for _, d := range decideSteps(s, false) {
		certain[d.step] = true
	}

	importBytes := in.importBytes(a)
	missing := func(kind CellKind) int {
		c := in.cells[kind]
		return max(c.Total-c.Present-c.Empty, 0)
	}
	notPresent := func(kind CellKind) int { return max(in.cells[kind].Total-in.cells[kind].Present, 0) }
	cells := newPlanCells(a, in, claimed)

	var warns []PlanWarning
	if s.Work.RefreshAt != nil || s.Work.HasOp(OpReimport) || s.Work.HasOp(OpRedownload) {
		for _, id := range a.SourceIDs {
			if sourceGone(id) {
				warns = append(warns, PlanWarning{Code: WarnSourceGone, Params: map[string]any{"area": a.ID, "source": id}})
			}
		}
	}
	for _, d := range decideSteps(s, true) {
		b.conditional = !certain[d.step]
		switch d.step {
		case StepOSMRemove, StepSourceRemove:
			warns = append(warns, b.removalStep(d.step, a, in, others)...)
		case StepSourceFetch:
			warns = append(warns, b.fetchStep(d.state, in)...)
		case StepOSMExtract:
			b.extractStep(d.state.Area, in)
		case StepOSMImport:
			b.importStep(d.state.Area, in, importBytes)
			cells.imported()
		case StepOSMEnrich:
			b.enrichStep(d.state.Area, importBytes)
		case StepDEMDownload:
			n := missing(KindDEMCell)
			// The tiles near the new elevation cells are outdated whoever
			// downloads the cells.
			cells.demAdded(n)
			n, added, skip := cells.take(KindDEMCell, cells.missingIDs(KindDEMCell), n, n, false)
			if skip { // an earlier area downloads every cell: no work left
				break
			}
			b.cellStep(StepDEMDownload, KindDEMCell, n, added, startDEMCellBytes, startDEMCellTransientBytes)
		case StepBRouterSegments:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n, ids := missing(KindBRouterSegment), cells.missingIDs(KindBRouterSegment)
			if sc.All || sc.Outdated {
				n, ids = cells.count(KindBRouterSegment, sc.All), cells.ids(KindBRouterSegment, sc.All)
			}
			n, added, skip := cells.take(KindBRouterSegment, ids, n, min(n, notPresent(KindBRouterSegment)), sc.All)
			if skip && !sc.CheckUpstream { // the upstream check of present cells runs all the same
				break
			}
			b.cellStep(StepBRouterSegments, KindBRouterSegment, n, added, startSegmentBytes, 0)
		case StepCoverageBuild:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n := cells.count(KindCoverageTile, sc.All)
			// Shown also without cells: it records the area's generation.
			n, added, _ := cells.take(KindCoverageTile, cells.ids(KindCoverageTile, sc.All), n,
				min(n, notPresent(KindCoverageTile)), sc.All)
			b.cellStep(StepCoverageBuild, KindCoverageTile, n, added, startCoverageCellBytes, 0)
			cells.coverageBuilt(sc.All)
		case StepRoutingTiles:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n := cells.count(KindRoutingTile, sc.All)
			n, added, _ := cells.take(KindRoutingTile, cells.ids(KindRoutingTile, sc.All), n,
				min(n, notPresent(KindRoutingTile)), sc.All)
			b.cellStep(StepRoutingTiles, KindRoutingTile, n, added, startRoutingTileBytes, 0)
			if n > 0 { // landmarks follow only a run that wrote a tile
				b.landmarkNeed(in.tiles, added)
			}
		}
	}
	return b.finish(a, in), warns
}

// importFedKinds are the grid kinds whose input versions hold the map data
// generations of the areas: coverage, routing tiles, and segments when they
// are built here.
func importFedKinds(p Policy) []CellKind {
	kinds := []CellKind{KindCoverageTile, KindRoutingTile}
	if p.BuildsSegments() {
		kinds = append(kinds, KindBRouterSegment)
	}
	return kinds
}

// planCells follows, through the steps of a preview, which desired cells of
// the area the derived steps would build: the missing, failed and outdated
// cells read before the run, grown by what earlier steps change (an import
// outdates every cell its data feeds, a new elevation cell the routing tiles
// that read it, a rebuilt coverage cell its routing tile).
type planCells struct {
	a       Area
	in      areaInputs
	sets    map[CellKind]map[string]bool
	whole   map[CellKind]bool // every desired cell of the bbox
	policy  Policy
	claimed claimedCells
}

// claimedCells are, per kind, the cells that areas earlier in a preview
// build or download. The areas of one preview are applied by one run: the
// first of them that builds a shared cell builds it from the map data of all
// of them (the grid pass runs after every import), a later one finds it
// current, and an elevation cell or a segment downloaded once is present for
// the next. Only a forced rebuild builds a claimed cell again.
type claimedCells map[CellKind]map[string]bool

func newPlanCells(a Area, in areaInputs, claimed claimedCells) *planCells {
	if claimed == nil {
		claimed = claimedCells{}
	}
	c := &planCells{a: a, in: in, sets: map[CellKind]map[string]bool{}, whole: map[CellKind]bool{}, policy: in.policy,
		claimed: claimed}
	for kind, st := range in.build {
		set := map[string]bool{}
		for _, id := range st.All() {
			set[id] = true
		}
		c.sets[kind] = set
	}
	return c
}

// count returns the number of cells of kind the step builds; all: every
// desired cell (forced rebuild). Without cell ids read (no version
// environment), the missing and failed cells of the counts stand in.
func (c *planCells) count(kind CellKind, all bool) int {
	total := c.in.cells[kind].Total
	if all || c.whole[kind] {
		return total
	}
	cc := c.in.cells[kind]
	return min(max(len(c.sets[kind]), cc.Total-cc.Present-cc.Empty), total)
}

// ids returns the cells of kind that count counts, when they are known by
// id: every desired cell for all or after an import, else the cells read
// before the run grown by the earlier steps. nil when only the counts are
// known (no cell status of the kind).
func (c *planCells) ids(kind CellKind, all bool) map[string]bool {
	if all || c.whole[kind] {
		set := map[string]bool{}
		for _, id := range CellIDsFor(kind, c.a.BBox) {
			set[id] = true
		}
		return set
	}
	if _, ok := c.in.build[kind]; !ok {
		return nil
	}
	if c.sets[kind] == nil {
		return map[string]bool{}
	}
	return c.sets[kind]
}

// missingIDs returns the desired cells of kind that are missing or failed
// (the cells a download asks for); nil without a cell status of the kind.
func (c *planCells) missingIDs(kind CellKind) map[string]bool {
	st, ok := c.in.build[kind]
	if !ok {
		return nil
	}
	set := map[string]bool{}
	for _, id := range slices.Concat(st.Missing, st.Failed) {
		set[id] = true
	}
	return set
}

// take leaves out of a step over the cells ids (n of them, added not on disk
// yet) those an earlier area of the preview builds or downloads already, and
// claims the others for the areas after. It returns the cells the step works
// on and adds. A forced rebuild (all) works on the claimed cells again but
// adds none of them, as they are on disk by then. skip reports that every
// cell was claimed: a download step has nothing left. Without ids nothing is
// left out.
func (c *planCells) take(kind CellKind, ids map[string]bool, n, added int, all bool) (int, int, bool) {
	if ids == nil {
		return n, added, false
	}
	claimed := c.claimed[kind]
	if claimed == nil {
		claimed = map[string]bool{}
		c.claimed[kind] = claimed
	}
	notOnDisk := c.missingIDs(kind)
	dup, dupAdded := 0, 0
	for id := range ids {
		if !claimed[id] {
			claimed[id] = true
			continue
		}
		dup++
		if notOnDisk[id] {
			dupAdded++
		}
	}
	if dup == 0 {
		return n, added, false
	}
	if !all {
		n = max(n-dup, 0)
	}
	added = min(n, max(added-dupAdded, 0))
	return n, added, n == 0
}

func (c *planCells) imported() {
	for _, kind := range importFedKinds(c.policy) {
		c.whole[kind] = true
	}
}

// demAdded adds the routing tiles that read the n elevation cells the
// download adds (a tile reads its cell and the eight neighbours).
func (c *planCells) demAdded(n int) {
	if n <= 0 {
		return
	}
	st, ok := c.in.build[KindDEMCell]
	if !ok {
		c.whole[KindRoutingTile] = true
		return
	}
	var added []Cell
	for _, id := range append(slices.Clone(st.Missing), st.Failed...) {
		if cell, err := ParseCell(KindDEMCell, id); err == nil {
			added = append(added, cell)
		}
	}
	c.addTilesNear(added)
}

// coverageBuilt adds the routing tiles of the coverage cells built.
func (c *planCells) coverageBuilt(all bool) {
	if all || c.whole[KindCoverageTile] {
		c.whole[KindRoutingTile] = true
		return
	}
	set := c.tileSet()
	for id := range c.sets[KindCoverageTile] {
		set[id] = true // coverage and routing tiles share ids
	}
}

func (c *planCells) tileSet() map[string]bool {
	set := c.sets[KindRoutingTile]
	if set == nil {
		set = map[string]bool{}
		c.sets[KindRoutingTile] = set
	}
	return set
}

// addTilesNear adds the desired routing tiles that lie within one degree of
// one of the given 1° cells.
func (c *planCells) addTilesNear(near []Cell) {
	set := c.tileSet()
	for _, cell := range CellsFor(KindRoutingTile, c.a.BBox) {
		for _, n := range near {
			if abs(cell.Lat-n.Lat) <= 1 && abs(cell.Lon-n.Lon) <= 1 {
				set[cell.ID()] = true
				break
			}
		}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// Landmark preprocessing after a tile build (one run phase over all tiles)
// keeps one checkpoint per Dijkstra in the tile directory until it ends:
// 4 bytes per node of the whole tile set, 64 of them (4 sets of 16
// landmarks). Removed at the end, so transient on the routing volume.
const (
	landmarkCheckpoints       = 64
	landmarkBytesPerNode      = 4
	startLandmarkNodesPerTile = 65_000 // reference instance: 50.8 M nodes in 787 tiles
)

// tileNodes is what the routing tile files on disk hold.
type tileNodes struct {
	tiles int   // files whose header was read
	nodes int64 // nodes over these files
}

// readTileNodes sums the node counts of the routing tile headers in dir.
// Unreadable files and files of another format are skipped.
func readTileNodes(dir string) tileNodes {
	var tn tileNodes
	entries, err := os.ReadDir(dir)
	if err != nil {
		return tn
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if _, ok := cellIDFromFileName(KindRoutingTile, e.Name()); !ok {
			continue
		}
		if n, ok := tileHeaderNodes(filepath.Join(dir, e.Name())); ok {
			tn.tiles++
			tn.nodes += int64(n)
		}
	}
	return tn
}

// tileHeaderNodes reads the node count from a routing tile header.
func tileHeaderNodes(path string) (uint32, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var h [12]byte
	if _, err := io.ReadFull(f, h[:]); err != nil || string(h[0:4]) != graph.Magic {
		return 0, false
	}
	return binary.LittleEndian.Uint32(h[8:12]), true
}

// landmarkNeed adds to the routing tile step the transient space of the
// landmark preprocessing that follows it: the checkpoints over the tiles on
// disk plus the added tiles at the installation's mean node count per tile
// (the start value below minCellsForMedian tiles).
func (b *stepBuilder) landmarkNeed(tn tileNodes, added int) {
	if len(b.plan.Steps) == 0 || b.plan.Steps[len(b.plan.Steps)-1].Step != StepRoutingTiles {
		return
	}
	perTile := float64(startLandmarkNodesPerTile)
	if tn.tiles >= minCellsForMedian {
		perTile = float64(tn.nodes) / float64(tn.tiles)
	}
	nodes := float64(tn.nodes) + perTile*float64(added)
	if nodes <= 0 {
		return
	}
	s := &b.plan.Steps[len(b.plan.Steps)-1]
	s.Volumes = append(s.Volumes, PlanVolume{Name: kindVolume(KindRoutingTile),
		Transient: int64(nodes * landmarkBytesPerNode * landmarkCheckpoints)})
}

// sourceFetchKind is shared by the step estimate and the per-file preview.
// It is called only when source_fetch is actually in the plan.
func sourceFetchKind(a Area, in areaInputs, id string) string {
	switch {
	case in.sources[id].State != SourcePresent || a.HasOp(OpRedownload):
		return FetchDownload
	case a.RefreshRequestedAt == nil:
		return ""
	case in.tooOld[id]:
		return FetchDownload
	default:
		return FetchPatch
	}
}

// fetchStep estimates source_fetch: per source a download (not on disk, a
// redownload op, or too old to patch on a refresh) or a patch (a refresh).
func (b *stepBuilder) fetchStep(s WorkState, in areaInputs) []PlanWarning {
	var warns []PlanWarning
	a := s.Area
	st := PlanStep{Step: StepSourceFetch, sizeMeasured: true, dbMeasured: true}
	var vol PlanVolume
	secMeasured := true
	for _, id := range a.SourceIDs {
		src, ok := in.sources[id]
		size := in.sizes[id]
		present := ok && src.State == SourcePresent
		kind := sourceFetchKind(a, in, id)
		if kind == "" {
			continue
		}
		if present && kind == FetchDownload && !s.Work.HasOp(OpRedownload) && !s.Work.HasOp(OpRedownloadIfTooOld) {
			warns = append(warns, PlanWarning{Code: WarnRedownloadNeeded,
				Params: map[string]any{"area": a.ID, "source": id, "download_bytes": size.downloadBytes()}})
		}
		if !size.measured {
			st.sizeMeasured = false
		}
		if kind == FetchDownload {
			st.DownloadBytes += size.downloadBytes()
			if present {
				// The full new file exists beside the old one until the rename.
				vol.Transient = max(vol.Transient, size.bytes)
				if src.SizeBytes == nil || *src.SizeBytes <= 0 || size.replacementUnknown {
					vol.PersistentUnknown = true
					st.sizeMeasured = false
				} else {
					delta := size.bytes - *src.SizeBytes
					vol.Persistent += delta
					vol.savings += max(-delta, 0)
				}
			} else {
				vol.Persistent += size.bytes
			}
		} else {
			vol.Transient = max(vol.Transient, size.bytes) // patch output
		}
		if rate, ok := b.r.secPerMBFetch[kind]; ok {
			st.Seconds += rate * float64(size.bytes) / mb
		} else {
			secMeasured = false
		}
	}
	vol.Name = tasks.VolumeOSM
	st.Volumes = []PlanVolume{vol}
	st.secondsMeasured = secMeasured
	b.add(st)
	return warns
}

// extractStep estimates osm_extract of a rectangle (extractNeed). The
// duration scales with the sources, which the extract reads whole.
func (b *stepBuilder) extractStep(a Area, in areaInputs) {
	st := PlanStep{Step: StepOSMExtract, dbMeasured: true, Volumes: []PlanVolume{extractNeed(in.extract)}}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMExtract, in.sourceBytes(a))
	b.add(st)
}

// extractNeed returns the space a build of the rectangle's own file needs on
// the osm volume. osm.BuildExtract holds at most two copies of the new file
// at a time (the parts and their merge, then the merge and the output; each
// copy is the extract with its country boundaries, as e.bytes counts it),
// beside the old file until the rename. Persistent is the growth of the
// file (never below 0: a smaller new file does not lower the area's need);
// transient is the rest of the peak.
func extractNeed(e extractFile) PlanVolume {
	peak := 2 * e.bytes
	persistent := max(e.bytes-e.present, 0)
	return PlanVolume{Name: tasks.VolumeOSM, Persistent: persistent, Transient: peak - persistent}
}

// importStep estimates osm_import: the filtered copy of the files it reads
// (the sources of a catalogue area, the own file of a rectangle) on the osm
// volume, the tables' growth on a first import and their peak on any. The
// import keeps the filtered copy: a new one is persistent, one that replaces
// a stale copy exists beside it until the rename, and a copy newer than its
// file (not fetched or extracted in this plan) is reused. A rectangle whose
// own file is missing or older than a source while osm_extract does not run
// is cut again by the import, which then books the extract's space and time.
func (b *stepBuilder) importStep(a Area, in areaInputs, sourceBytes int64) {
	filteredF, filteredMeasured := b.r.filteredPerByte, b.r.filteredPerByte > 0
	if !filteredMeasured {
		filteredF = startFilteredPerSourceByte
	}
	fetched := b.plan.HasStep(StepSourceFetch)
	vol := PlanVolume{Name: tasks.VolumeOSM}
	st := PlanStep{Step: StepOSMImport, sizeMeasured: true}
	// recut: the import cuts a rectangle's missing or stale file itself
	// (ensureExtract) when osm_extract is not part of the run; its space
	// and time are the import's then.
	var recut bool
	var recutSeconds float64
	recutMeasured := true
	if a.Kind == AreaKindBBox {
		fetched = b.plan.HasStep(StepOSMExtract)
		if !fetched && in.extract.stale {
			recut, fetched = true, true
			vol = extractNeed(in.extract)
			recutSeconds, recutMeasured = b.sourceSeconds(StepOSMExtract, in.sourceBytes(a))
		}
	}
	for _, size := range in.importFiles(a) {
		if !size.measured {
			st.sizeMeasured = false
		}
		f := size.filtered
		copyBytes := int64(filteredF * float64(size.bytes))
		switch {
		case f.fresh && !fetched:
			continue
		case f.exists:
			vol.Transient = max(vol.Transient, copyBytes)
		default:
			vol.Persistent += copyBytes
		}
		if !filteredMeasured {
			st.sizeMeasured = false
		}
	}
	st.Volumes = []PlanVolume{vol}
	// The disk check protects against a full disk, so understating the
	// database is the dangerous direction: a measured factor may lower an
	// estimate only where it is representative. The peak grows faster than
	// the source (5.9 times a 48 MB source, 12.6 times a 308 MB one), so a
	// measured peak never goes below the start value. The lasting growth
	// is nearly proportional (3.5 and 3.7 times the source); a measured
	// factor stands unless every region it comes from is smaller than half
	// the source planned, then the start value is its floor.
	peakF, peakMeasured := dbFactor(b.r.dbPeakPerByte, startDBPeakPerSourceByte, true)
	st.dbMeasured = peakMeasured
	st.DatabaseTransient = int64(peakF * float64(sourceBytes))
	if a.OSMGeneration == 0 {
		small := b.r.dbPerByteMaxSource > 0 && 2*b.r.dbPerByteMaxSource < sourceBytes
		persistentF, persistentMeasured := dbFactor(b.r.dbPerByte, startDBPerSourceByte, small)
		st.DatabasePersistent = int64(persistentF * float64(sourceBytes))
		st.dbMeasured = st.dbMeasured && persistentMeasured
	}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMImport, sourceBytes)
	if recut {
		st.Seconds += recutSeconds
		st.secondsMeasured = st.secondsMeasured && recutMeasured
	}
	b.add(st)
}

// dbFactor returns the database factor of an import: the measured one, or
// the start value when nothing is measured or, with floor, when the start
// value is larger. measured reports whether a measured factor exists: a
// floored figure counts as measured too, because the floor is a deliberate
// safety value, not a rough guess, and the disk check must not add its
// margin for rough figures on top of it.
func dbFactor(measured, start float64, floor bool) (float64, bool) {
	switch {
	case measured <= 0:
		return start, false
	case floor && start > measured:
		return start, true
	}
	return measured, true
}

// enrichStep estimates osm_enrich: the first enrichment of an area rewrites
// its ways and grows the tables; a later one replaces rows of a reimport,
// whose peak the import step books.
func (b *stepBuilder) enrichStep(a Area, sourceBytes int64) {
	st := PlanStep{Step: StepOSMEnrich, sizeMeasured: true, dbMeasured: true}
	if a.EnrichedGeneration == 0 {
		f := b.r.dbEnrichPerByte
		if f <= 0 {
			f, st.dbMeasured = startDBEnrichPerSourceByte, false
		}
		st.DatabasePersistent = int64(f * float64(sourceBytes))
	}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMEnrich, sourceBytes)
	b.add(st)
}

// removalStep estimates osm_remove and source_remove: the source files no
// other area with osm_data lists are freed, each once per preview. others
// are the areas that remain (without those being deleted). An area without
// osm_data (map only) lists sources it never downloads; like the removal
// step itself (sourceRemove), it does not keep a file.
func (b *stepBuilder) removalStep(step StepID, a Area, in areaInputs, others []Area) []PlanWarning {
	st := PlanStep{Step: step, sizeMeasured: true, dbMeasured: true, removal: true}
	if step != StepSourceRemove {
		b.add(st)
		return nil
	}
	var warns []PlanWarning
	for _, id := range a.SourceIDs {
		var users []string
		for _, o := range others {
			if o.ID != a.ID && o.HasFeature(FeatureOSMData) && slices.Contains(o.SourceIDs, id) {
				users = append(users, o.ID)
			}
		}
		if len(users) > 0 {
			warns = append(warns, PlanWarning{Code: WarnSourceShared,
				Params: map[string]any{"area": a.ID, "source": id, "areas": users}})
			continue
		}
		if b.freed[id] {
			continue
		}
		if src, ok := in.sources[id]; ok && src.State == SourcePresent && src.SizeBytes != nil {
			st.FreedBytes += *src.SizeBytes
			if b.freed != nil {
				b.freed[id] = true
			}
		}
	}
	// A rectangle's own extract is never shared.
	if a.Kind == AreaKindBBox {
		st.FreedBytes += in.extract.present
	}
	b.add(st)
	return warns
}

// finish computes the area's duration estimate: the sum of the steps when
// every step has a measured figure. Otherwise, when the plan has an OSM step,
// the larger of the measured sum and the start value per megabyte of the
// area's source files (§ time limit; startSecondsPerSourceMB); without an OSM step the sources
// are not read, so the grid steps' start values per cell stand in for the
// steps without a measured figure.
func (b *stepBuilder) finish(a Area, in areaInputs) AreaPlan {
	p := b.plan
	if p.Steps == nil {
		p.Steps = []PlanStep{}
	}
	var measured, withStart float64
	all, osmStep := true, false
	for _, s := range p.Steps {
		if s.removal {
			continue
		}
		switch s.Step {
		case StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich:
			osmStep = true
		}
		withStart += s.Seconds
		if s.secondsMeasured {
			measured += s.Seconds
		} else {
			all = false
		}
	}
	p.Seconds, p.Basis = measured, BasisMeasured
	if all {
		return p
	}
	p.Basis = BasisDefault
	if !osmStep {
		p.Seconds = withStart
		return p
	}
	// The work after the import scales with what it reads; a rectangle's
	// download and extract read its sources whole.
	start := startSecondsPerSourceMB(p) * float64(in.importBytes(a)) / mb
	if a.Kind == AreaKindBBox && (p.HasStep(StepSourceFetch) || p.HasStep(StepOSMExtract)) {
		start += StartSecondsPerSourceMBMapOnly * float64(in.sourceBytes(a)) / mb
	}
	p.Seconds = max(measured, start)
	return p
}

// startSecondsPerSourceMB returns the start value per source megabyte of a
// plan with an OSM step: the lower one when the plan's work is the map data
// alone.
func startSecondsPerSourceMB(p AreaPlan) float64 {
	for _, s := range p.Steps {
		if _, ok := cellStepKind[s.Step]; ok {
			return StartSecondsPerSourceMB
		}
	}
	return StartSecondsPerSourceMBMapOnly
}

// ---------------------------------------------------------------------------
// Entry points
// ---------------------------------------------------------------------------

// PlanArea returns the steps the apply run would execute for the area as it
// is stored, with their estimates. A continued attempt leaves out the steps
// it has done. The apply run checks DiskNeed() of the result before the area
// and TimeLimit uses its duration.
func PlanArea(ctx context.Context, env PlanEnv, a Area) (AreaPlan, error) {
	env = env.withProbeBudget()
	env.Versions = env.Versions.Snapshot()
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return AreaPlan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return AreaPlan{}, err
	}
	in, _, err := env.loadInputs(ctx, a, areas)
	if err != nil {
		return AreaPlan{}, err
	}
	p, _ := planSteps(a, in, r, remainingAreas(areas, nil, nil))
	return p, nil
}

// remainingAreas returns the areas as they would be after the changes of a
// preview (hypo, with the new areas in order), without the areas being
// deleted: the areas that still use sources and cells afterwards.
func remainingAreas(stored []Area, hypo map[string]Area, order []string) []Area {
	var out []Area
	seen := map[string]bool{}
	for _, a := range stored {
		seen[a.ID] = true
		if h, ok := hypo[a.ID]; ok {
			a = h
		}
		if !a.HasOp(OpDelete) {
			out = append(out, a)
		}
	}
	for _, id := range order {
		if a := hypo[id]; !seen[id] && !a.HasOp(OpDelete) {
			out = append(out, a)
		}
	}
	return out
}

// sharedCellSteps are the builds that may rewrite the cells of a neighbour
// (inclusive builders), with the kind and the feature of their cells.
var sharedCellSteps = []struct {
	step    StepID
	kind    CellKind
	feature Feature
}{
	{StepCoverageBuild, KindCoverageTile, FeatureCoverage},
	{StepRoutingTiles, KindRoutingTile, FeatureRoutingBadRouter},
}

// sharedCellWarnings warns, per build step of the area's plan, when other
// remaining areas with the same feature share a cell of its kind.
func sharedCellWarnings(a Area, ap AreaPlan, others []Area) []PlanWarning {
	var warns []PlanWarning
	for _, sc := range sharedCellSteps {
		if !ap.HasStep(sc.step) {
			continue
		}
		mine := CellIDsFor(sc.kind, a.BBox)
		var users []string
		for _, o := range others {
			if o.ID == a.ID || !o.HasFeature(sc.feature) {
				continue
			}
			if slices.ContainsFunc(CellIDsFor(sc.kind, o.BBox), func(c string) bool { return slices.Contains(mine, c) }) {
				users = append(users, o.ID)
			}
		}
		if len(users) > 0 {
			warns = append(warns, PlanWarning{Code: WarnSharedCells,
				Params: map[string]any{"area": a.ID, "kind": string(sc.kind), "areas": users}})
		}
	}
	return warns
}

// previewRunArea mirrors EditArea's ActionEffect. An offline-only patch
// starts no reconcile run, even if an earlier refresh is still pending.
// Keep the original hypothetical area intact for the independent tile plan.
func previewRunArea(before, after Area, changes []PlanChange) Area {
	if before.ID == "" || before.DesiredRev != after.DesiredRev {
		return after
	}
	if changed, _ := offlineChanged(&before, after); !changed {
		return after
	}
	for _, c := range changes {
		if c.ID == after.ID && c.Op != ChangeUpdate {
			return after
		}
	}
	after.AppliedRev = after.DesiredRev
	after.RefreshRequestedAt = nil
	return after
}

// BuildPlan returns, for hypothetical changes, the steps per changed area
// that the apply run would execute, with estimates, totals per file system,
// the disk check result and warnings. Outbound probes are bounded to
// maxPlanProbes requests within maxPlanProbeTime; beyond that the
// catalogue's estimates stand in. Nothing is changed except remembered
// remote sizes on existing source rows that are not on disk (no row is
// created).
func BuildPlan(ctx context.Context, env PlanEnv, changes []PlanChange) (Plan, error) {
	env = env.withProbeBudget()
	// One reading of the builder files for every area of the preview.
	env.Versions = env.Versions.Snapshot()
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return Plan{}, err
	}
	rules, err := loadPlanRules(ctx, env.DB, areas, changes)
	if err != nil {
		return Plan{}, err
	}
	rules.buildsSegments = env.policy().BuildsSegments()
	var rectWarns []PlanWarning
	if rules.rects, rectWarns, err = env.rectangleAdds(ctx, changes); err != nil {
		return Plan{}, err
	}
	hypo, order, err := applyChanges(areas, changes, env.now(), rules)
	if err != nil {
		return Plan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return Plan{}, err
	}
	others := remainingAreas(areas, hypo, order)
	stored := map[string]Area{}
	for _, a := range areas {
		stored[a.ID] = a
	}
	var offline *offlinePlanner
	if slices.ContainsFunc(order, func(id string) bool {
		s, ok := stored[id]
		return hypo[id].HasFeature(FeatureOfflineMap) || (ok && s.HasFeature(FeatureOfflineMap))
	}) {
		if offline, err = newOfflinePlanner(ctx, env.DB, env.Offline, others, env.now()); err != nil {
			return Plan{}, err
		}
	}
	freed := map[string]bool{}
	claimed := claimedCells{}
	plan := Plan{Areas: []AreaPlan{}, Warnings: rectWarns}
	if plan.Warnings == nil {
		plan.Warnings = []PlanWarning{}
	}
	for _, i := range slices.Sorted(maps.Keys(rules.rects)) {
		a := rules.rects[i]
		warns, err := insideAreaWarnings(ctx, env.DB, a.BBox, a.ID, others)
		if err != nil {
			return Plan{}, err
		}
		plan.Warnings = append(plan.Warnings, warns...)
	}
	var need tasks.DiskNeed
	for _, id := range order {
		a := hypo[id]
		run := previewRunArea(stored[id], a, changes)
		in, warns, err := env.loadInputs(ctx, run, others)
		if err != nil {
			return Plan{}, err
		}
		plan.Warnings = append(plan.Warnings, warns...)
		ap, warns := planStepsIn(run, in, r, others, freed, claimed)
		plan.Warnings = append(plan.Warnings, warns...)
		if a.Kind == AreaKindBBox || a.HasFeature(FeatureOSMData) {
			ap.Sources = planSources(run, in, ap.HasStep(StepSourceFetch))
		}
		plan.Warnings = append(plan.Warnings, sharedCellWarnings(a, ap, others)...)
		if ap.HasStep(StepOSMImport) && CategoriesUnknown(a.Categories) {
			plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnCategoriesUnknown,
				Params: map[string]any{"area": a.ID}})
		}
		if ap.Seconds > LongRunThreshold.Seconds() {
			plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnLongRun,
				Params: map[string]any{"area": a.ID, "seconds": int64(ap.Seconds)}})
		}
		if offline != nil {
			var before *Area
			if s, ok := stored[id]; ok {
				before = &s
			}
			op, warns, vn := offline.plan(ctx, before, a)
			ap.Offline = op
			plan.Warnings = append(plan.Warnings, warns...)
			if op != nil {
				plan.Totals.DownloadBytes += op.DownloadBytes
			}
			// Only a process that knows the offline map directory can
			// check it; elsewhere the run checks each cell itself.
			if vn != nil && env.Volumes.Dirs.OfflineMap != "" {
				need.Volumes = append(need.Volumes, *vn)
			}
		}
		plan.Areas = append(plan.Areas, ap)
		an := ap.DiskNeed()
		need.Volumes = append(need.Volumes, an.Volumes...)
		need.DatabasePersistent += an.DatabasePersistent
		need.DatabaseTransient = max(need.DatabaseTransient, an.DatabaseTransient)
		for _, s := range ap.Steps {
			plan.Totals.DownloadBytes += s.DownloadBytes
		}
	}
	need.DatabaseMeasured = true
	for _, ap := range plan.Areas {
		if n := ap.DiskNeed(); (n.DatabasePersistent > 0 || n.DatabaseTransient > 0) && !n.DatabaseMeasured {
			need.DatabaseMeasured = false
		}
	}
	plan.Totals.DatabaseBytes = need.DatabasePersistent + need.DatabaseTransient
	check := env.checkDisk(ctx, need)
	plan.OK = check.OK
	if check.DatabaseUnchecked > 0 {
		plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnDatabaseUnchecked,
			Params: map[string]any{"bytes": check.DatabaseUnchecked}})
	}
	if len(check.Errors) > 0 {
		plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnDiskCheckFailed,
			Params: map[string]any{"errors": check.Errors}})
	}
	plan.Totals.FileSystems = planFileSystems(env.Volumes.FileSystems(), need, check)
	return plan, nil
}

// planFileSystems sums the need per file system; a file system is ok when
// the disk check reports nothing missing for any of its volumes, and its
// missing bytes are those of the shortfalls on its volumes.
func planFileSystems(fss []FileSystem, need tasks.DiskNeed, check tasks.DiskCheck) []PlanFileSystem {
	out := []PlanFileSystem{}
	for _, fs := range fss {
		p := PlanFileSystem{Volumes: fs.Volumes, FreeBytes: fs.FreeBytes, OK: true}
		var persistent, transient int64
		for _, v := range need.Volumes {
			if slices.Contains(fs.Volumes, v.Volume) {
				persistent += max(v.Persistent, 0)
				transient = max(transient, v.Transient)
			}
		}
		if slices.Contains(fs.Volumes, tasks.DatabaseVolumeLabel) {
			persistent += need.DatabasePersistent
			transient = max(transient, need.DatabaseTransient)
		}
		p.NeedBytes = persistent + transient
		for _, m := range check.Missing {
			if slices.ContainsFunc(m.Volumes, func(v string) bool { return slices.Contains(fs.Volumes, v) }) {
				p.OK = false
				p.MissingBytes += max(m.Bytes, 0)
			}
		}
		out = append(out, p)
	}
	return out
}

// planRules is what the admin actions read from the database besides the
// area row, for the stored areas a preview changes.
type planRules struct {
	running   map[string]*Attempt // attempt of the run applying the area
	ownSource map[string]bool     // a source file of its own is on disk
	// rects are the hypothetical rectangle areas of the preview's adds, by
	// index of their change (rectangleAdds).
	rects map[int]Area
	// buildsSegments is the segment mode of the policy (the rebuild rule
	// and the features an add or an edit may have, CheckSegmentMode).
	buildsSegments bool
}

// segmentMode returns the segment mode of the policy.
func (r planRules) segmentMode() string {
	if r.buildsSegments {
		return BRouterModeBuild
	}
	return BRouterModeDownload
}

// rectangleAdds validates the rectangle adds of a preview and chooses their
// sources. It returns the hypothetical areas by change index, with ids
// new-<n> (n counts the rectangle adds from 1), and the warnings of the
// source choice with param area. Errors: *AreaError CodeBBoxInvalid or
// CodeNoSource, ErrInvalidArea for the label, the feature and category
// errors.
func (e PlanEnv) rectangleAdds(ctx context.Context, changes []PlanChange) (map[int]Area, []PlanWarning, error) {
	out := map[int]Area{}
	var warns []PlanWarning
	n := 0
	for i, c := range changes {
		if c.Op != ChangeAdd || c.Area == nil || c.Area.Kind != AreaKindBBox {
			continue
		}
		n++
		id := fmt.Sprintf("new-%d", n)
		if c.Area.BBox == nil {
			return nil, nil, &AreaError{Code: CodeBBoxInvalid,
				Params:  map[string]any{"rule": RectangleRuleRange, "max_sq_deg": e.maxBBoxSqDeg()},
				Message: "rectangle: bbox is required"}
		}
		b := *c.Area.BBox
		if err := b.ValidateRectangle(e.maxBBoxSqDeg()); err != nil {
			return nil, nil, err
		}
		if err := validLabel(c.Area.Label); err != nil {
			return nil, nil, err
		}
		fs, cats, err := parseAreaInput(c.Area)
		if err != nil {
			return nil, nil, err
		}
		choice, err := ChooseSources(ctx, e.DB, b)
		if err != nil {
			return nil, nil, err
		}
		warns = append(warns, warningsOfArea(id, choice.Warnings)...)
		a := Area{
			ID: id, Kind: AreaKindBBox, Label: c.Area.Label, BBox: b, Features: fs, Categories: cats,
			SourceIDs: choice.Sources, AutoUpdate: true, DesiredRev: 1,
		}
		if err := setNewAreaDetail(&a, c.Area.OfflineDetail); err != nil {
			return nil, nil, err
		}
		out[i] = a
	}
	return out, warns, nil
}

// warningsOfArea returns copies of the warnings with param area set to id.
func warningsOfArea(id string, ws []PlanWarning) []PlanWarning {
	out := make([]PlanWarning, 0, len(ws))
	for _, w := range ws {
		params := maps.Clone(w.Params)
		if params == nil {
			params = map[string]any{}
		}
		params["area"] = id
		out = append(out, PlanWarning{Code: w.Code, Params: params})
	}
	return out
}

func (e PlanEnv) maxBBoxSqDeg() float64 {
	if e.MaxBBoxSqDeg > 0 {
		return e.MaxBBoxSqDeg
	}
	return DefaultMaxBBoxSqDeg
}

// planSources includes the currently installed date even for a planned update.
func planSources(a Area, in areaInputs, fetch bool) []PlanSource {
	out := make([]PlanSource, 0, len(a.SourceIDs))
	for _, id := range a.SourceIDs {
		ps := PlanSource{ID: id, Label: id, State: SourceKnown}
		if r, ok := osm.RegionByID(id); ok {
			ps.Label = r.Label
		}
		if s, ok := in.sources[id]; ok {
			ps.State = s.State
			if s.State == SourcePresent {
				ps.SourceTimestamp = s.SourceTimestamp
			}
		}
		if fetch {
			ps.Fetch = sourceFetchKind(a, in, id)
			if ps.Fetch == FetchDownload {
				ps.DownloadBytes = in.sizes[id].downloadBytes()
			}
		}
		out = append(out, ps)
	}
	return out
}

// loadPlanRules reads the rules for the stored areas named by changes.
func loadPlanRules(ctx context.Context, q Querier, areas []Area, changes []PlanChange) (planRules, error) {
	r := planRules{running: map[string]*Attempt{}, ownSource: map[string]bool{}}
	for _, a := range areas {
		if !slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Op != ChangeAdd && c.ID == a.ID }) {
			continue
		}
		running, err := runningAttempt(ctx, q, a)
		if err != nil {
			return planRules{}, err
		}
		if running != nil {
			r.running[a.ID] = running
		}
		if r.ownSource[a.ID], err = ownSourcePresent(ctx, q, a); err != nil {
			return planRules{}, err
		}
	}
	return r, nil
}

// applyChanges returns the areas as they would be after the changes, keyed
// by id, and the ids of the changed areas in the order of their first change.
func applyChanges(areas []Area, changes []PlanChange, now time.Time, rules planRules) (map[string]Area, []string, error) {
	byID := map[string]Area{}
	for _, a := range areas {
		byID[a.ID] = a
	}
	out := map[string]Area{}
	var order []string
	get := func(id string) (Area, error) {
		if a, ok := out[id]; ok {
			return a, nil
		}
		a, ok := byID[id]
		if !ok {
			return Area{}, ErrNotFound
		}
		return cloneArea(a), nil
	}
	for i, c := range changes {
		id := c.ID
		rect, isRect := rules.rects[i]
		if c.Op == ChangeAdd {
			if c.Area == nil {
				return nil, nil, fmt.Errorf("%w: add without area", ErrInvalidArea)
			}
			id = c.Area.RegionID
			if isRect {
				id = rect.ID
			}
		}
		var (
			a   Area
			err error
		)
		if c.Op == ChangeAdd {
			if _, ok := byID[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if _, ok := out[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if isRect {
				a = rect
			} else {
				a, err = hypotheticalNewArea(c.Area)
			}
			if err == nil {
				// As CreateArea refuses it.
				err = CheckSegmentMode(a.Features, rules.segmentMode())
			}
		} else {
			a, err = get(id)
			if err == nil {
				err = applyChange(&a, c, now, rules)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if _, ok := out[id]; !ok {
			order = append(order, id)
		}
		out[id] = a
	}
	return out, order, nil
}

func cloneArea(a Area) Area {
	a.Features = slices.Clone(a.Features)
	a.Categories = slices.Clone(a.Categories)
	a.SourceIDs = slices.Clone(a.SourceIDs)
	a.RequestedOps = slices.Clone(a.RequestedOps)
	return a
}

func hypotheticalNewArea(in *PlanAreaInput) (Area, error) {
	if in.Kind != "" && in.Kind != AreaKindCatalog {
		return Area{}, fmt.Errorf("%w: kind %q", ErrInvalidArea, in.Kind)
	}
	r, ok := osm.RegionByID(in.RegionID)
	if !ok || !ValidID(in.RegionID) {
		return Area{}, fmt.Errorf("%w: %q", ErrUnknownRegion, in.RegionID)
	}
	fs, cats, err := parseAreaInput(in)
	if err != nil {
		return Area{}, err
	}
	a := Area{
		ID: r.ID, Kind: AreaKindCatalog, Label: r.Label, BBox: RegionBBox(r), Features: fs, Categories: cats,
		SourceIDs: []string{r.ID}, AutoUpdate: true, DesiredRev: 1,
	}
	if err := setNewAreaDetail(&a, in.OfflineDetail); err != nil {
		return Area{}, err
	}
	return a, nil
}

// setNewAreaDetail sets the offline detail of a hypothetical new area as
// CreateArea does, and a map-only area applied at once (CreateArea inserts
// it so: geodata.reconcile has nothing to do for it).
func setNewAreaDetail(a *Area, requested *int) error {
	if err := checkOfflineDetail(requested); err != nil {
		return err
	}
	detail, err := offlineDetail(a.Features, requested, nil)
	if err != nil {
		return err
	}
	a.OfflineMaxZoom = detail
	if err := checkOfflineCells(*a); err != nil {
		return err
	}
	if IsMapOnly(a.Features) {
		a.AppliedRev = a.DesiredRev
	}
	return nil
}

// parseAreaInput returns the features and the normalized categories of an
// add.
func parseAreaInput(in *PlanAreaInput) ([]Feature, []string, error) {
	fs, err := ParseFeatures(in.Features)
	if err != nil {
		return nil, nil, err
	}
	if len(fs) == 0 {
		return nil, nil, &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(fs); err != nil {
		return nil, nil, err
	}
	cats := []string{}
	if in.Categories != nil {
		if cats, err = NormalizeCategories(*in.Categories); err != nil {
			return nil, nil, err
		}
	}
	return fs, cats, nil
}

// applyChange applies one change to a hypothetical area by the rules of the
// admin actions (store.go).
func applyChange(a *Area, c PlanChange, now time.Time, rules planRules) error {
	if a.HasOp(OpDelete) && c.Op != ChangeRemove && c.Op != ChangeRetry {
		return ErrAreaDeleting
	}
	running := rules.running[a.ID]
	addOp := func(op Op) { a.RequestedOps = SortOps(append(a.RequestedOps, op)) }
	switch c.Op {
	case ChangeUpdate:
		if c.Area == nil {
			return nil
		}
		next := a.Features
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			next = fs
		}
		if err := checkOfflineDetail(c.Area.OfflineDetail); err != nil {
			return err
		}
		detail, err := offlineDetail(next, c.Area.OfflineDetail, a.OfflineMaxZoom)
		if err != nil {
			return err
		}
		hadOffline, oldDetail := a.HasFeature(FeatureOfflineMap), a.OfflineMaxZoom
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			if len(fs) == 0 {
				return &FeatureError{Code: CodeNoFeature}
			}
			if err := CheckRequirements(fs); err != nil {
				return err
			}
			if !SameFeatures(a.Features, fs) {
				// As PatchArea refuses it.
				if err := CheckSegmentMode(fs, rules.segmentMode()); err != nil {
					return err
				}
				had, wants := a.HasFeature(FeatureOSMData), slices.Contains(fs, FeatureOSMData)
				if had && !wants && removeOSMNeeded(*a, running != nil, rules.ownSource[a.ID]) {
					addOp(OpRemoveOSM)
				}
				if wants && !had {
					if reRequested(running, OpRemoveOSM, false) {
						return ErrAreaWorking
					}
					a.RequestedOps = slices.DeleteFunc(a.RequestedOps, func(op Op) bool { return op == OpRemoveOSM })
				}
				// As EditArea: offline_map is built by geodata.offline_map,
				// a change of it alone leaves the area run nothing to do.
				if !SameFeatures(withoutOfflineMap(a.Features), withoutOfflineMap(fs)) {
					a.DesiredRev++
				}
				a.Features = SortFeatures(fs)
			}
		}
		a.OfflineMaxZoom = detail
		if offlineCellsChange(hadOffline, oldDetail, a.Features, detail) {
			// As PatchArea refuses it.
			if err := checkOfflineCells(*a); err != nil {
				return err
			}
		}
		if c.Area.Categories != nil {
			cats, err := NormalizeCategories(*c.Area.Categories)
			if err != nil {
				return err
			}
			if !SameCategories(a.Categories, cats) {
				a.DesiredRev++
			}
			a.Categories = cats
		}
	case ChangeRemove:
		if !a.HasOp(OpDelete) {
			addOp(OpDelete)
			a.DesiredRev++
		}
	case ChangeRefresh:
		// As RequestRefresh: split per feature.
		osmData, offline := a.HasFeature(FeatureOSMData), a.HasFeature(FeatureOfflineMap)
		if !osmData && !offline {
			return ErrNoOSMData
		}
		t := now
		if osmData {
			if reRequested(running, OpRedownload, true) {
				return ErrAreaWorking
			}
			a.RefreshRequestedAt = &t
		}
		if offline {
			a.OfflineRefreshRequestedAt = &t
		}
	case ChangeRedownload:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpRedownload, false) {
			return ErrAreaWorking
		}
		t := now
		a.RefreshRequestedAt = &t
		addOp(OpRedownload)
	case ChangeRebuild:
		if !HasDerivedData(*a, rules.buildsSegments) {
			return ErrNothingToBuild
		}
		if reRequested(running, OpRebuild, false) {
			return ErrAreaWorking
		}
		addOp(OpRebuild)
		a.DesiredRev++
	case ChangeReimport:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpReimport, false) {
			return ErrAreaWorking
		}
		addOp(OpReimport)
		a.DesiredRev++
	case ChangeRetry:
		if !a.Pending() {
			return ErrNothingPending
		}
	default:
		return fmt.Errorf("%w: change %q", ErrInvalidArea, c.Op)
	}
	return nil
}
