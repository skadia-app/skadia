package geodata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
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
)

// Step names the plan reports, as the apply run names its steps.
const (
	planStepSourceFetch     = "source_fetch"
	planStepOSMImport       = "osm_import"
	planStepOSMEnrich       = "osm_enrich"
	planStepDEMDownload     = "dem_download"
	planStepBRouterSegments = "brouter_segments"
	planStepCoverageBuild   = "coverage_build"
	planStepRoutingTiles    = "routing_tiles"
	planStepOSMRemove       = "osm_remove"
	planStepSourceRemove    = "source_remove"
)

// PlanVolume is the space one step needs on one volume.
type PlanVolume struct {
	Name       string `json:"name"`
	Persistent int64  `json:"persistent"`
	Transient  int64  `json:"transient"`
}

// PlanStep is one step the apply run would execute for an area.
type PlanStep struct {
	Step               string       `json:"step"`
	Cells              int          `json:"cells,omitempty"`
	DownloadBytes      int64        `json:"download_bytes,omitempty"`
	Volumes            []PlanVolume `json:"volumes"`
	DatabasePersistent int64        `json:"database_persistent,omitempty"`
	DatabaseTransient  int64        `json:"database_transient,omitempty"`
	// FreedBytes is the space a removal step gives back (source files).
	FreedBytes int64   `json:"freed_bytes,omitempty"`
	Seconds    float64 `json:"seconds,omitempty"`
	// Basis is measured only when every figure of the step is.
	Basis string `json:"basis"`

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
			Volume: v.Name, Persistent: max(v.Persistent, 0), Transient: v.Transient, Measured: s.sizeMeasured,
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
	// larger of the measured sum and StartSecondsPerSourceMB per megabyte of
	// the area's source files.
	Seconds float64 `json:"seconds"`
	Basis   string  `json:"basis"`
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
func (p AreaPlan) HasStep(step string) bool {
	return slices.ContainsFunc(p.Steps, func(s PlanStep) bool { return s.Step == step })
}

// Step returns the planned step id.
func (p AreaPlan) Step(id StepID) (PlanStep, bool) {
	i := slices.IndexFunc(p.Steps, func(s PlanStep) bool { return s.Step == string(id) })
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
	OK        bool     `json:"ok"`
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
)

// PlanChange is one hypothetical change.
type PlanChange struct {
	Op   ChangeOp       `json:"op"`
	ID   string         `json:"id,omitempty"`   // every op but add
	Area *PlanAreaInput `json:"area,omitempty"` // add, update
}

// PlanAreaInput is the area part of an add or update change.
type PlanAreaInput struct {
	Kind       string    `json:"kind,omitempty"`      // add: "catalog"
	RegionID   string    `json:"region_id,omitempty"` // add: catalogue region id
	Features   []string  `json:"features,omitempty"`  // add: required; update: nil = unchanged
	Categories *[]string `json:"categories,omitempty"`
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
	startDBPerSourceByte       = 5 // OSM tables per source byte (first import; transient for any import)
)

// sourceRefreshAfter is the age after which a remembered remote size is asked
// again.
const sourceRefreshAfter = 7 * 24 * time.Hour

// maxPatchDiffs is the largest gap a patch closes with daily diffs; a source
// further behind is downloaded again.
const maxPatchDiffs = 90

// rates are this installation's medians.
type rates struct {
	secPerMB      map[string]float64 // source_fetch, osm_import, osm_enrich
	secPerCell    map[string]float64 // the four cell steps
	bytesPerCell  map[CellKind]float64
	dbPerByte     float64 // first-import database growth per source byte
	dbPeakPerByte float64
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

var cellStepKind = map[string]CellKind{
	planStepDEMDownload: KindDEMCell, planStepBRouterSegments: KindBRouterSegment,
	planStepCoverageBuild: KindCoverageTile, planStepRoutingTiles: KindRoutingTile,
}

func loadRates(ctx context.Context, q Querier, areas []Area) (rates, error) {
	r := rates{secPerMB: map[string]float64{}, secPerCell: map[string]float64{}, bytesPerCell: map[CellKind]float64{}}
	perMB := map[string][]float64{}
	perCell := map[string][]float64{}
	var dbF, peakF []float64
	for _, a := range areas {
		for step, st := range a.LastRunStats {
			if _, ok := cellStepKind[step]; ok {
				if st.Cells > 0 {
					perCell[step] = append(perCell[step], st.Seconds/float64(st.Cells))
				}
				continue
			}
			if st.SourceBytes <= 0 {
				continue
			}
			perMB[step] = append(perMB[step], st.Seconds/(float64(st.SourceBytes)/mb))
			if step == planStepOSMImport {
				if st.DBBytes > 0 {
					dbF = append(dbF, float64(st.DBBytes)/float64(st.SourceBytes))
				}
				if st.DBPeakBytes > 0 {
					peakF = append(peakF, float64(st.DBPeakBytes)/float64(st.SourceBytes))
				}
			}
		}
	}
	for step, v := range perMB {
		r.secPerMB[step], _ = median(v)
	}
	for step, v := range perCell {
		r.secPerCell[step], _ = median(v)
	}
	r.dbPerByte, _ = median(dbF)
	r.dbPeakPerByte, _ = median(peakF)

	// Before the first run of this version the import duration recorded by
	// the pipeline, scaled by the source size, stands for the import step.
	if _, ok := r.secPerMB[planStepOSMImport]; !ok {
		var v float64
		err := q.QueryRow(ctx, `
			SELECT COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY import_duration_s / (pbf_size_bytes / 1048576.0)), 0)
			  FROM osm_import_regions
			 WHERE status = 'imported' AND import_duration_s > 0 AND pbf_size_bytes > 0`).Scan(&v)
		if err != nil {
			return rates{}, fmt.Errorf("plan: import durations: %w", err)
		}
		if v > 0 {
			r.secPerMB[planStepOSMImport] = v
		}
	}
	rows, err := q.Query(ctx, `
		SELECT kind, percentile_cont(0.5) WITHIN GROUP (ORDER BY size_bytes)
		  FROM geo_artifacts WHERE state = 'present' AND size_bytes > 0 GROUP BY kind`)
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
	tooOld       map[string]bool // source id → too old to patch
}

type planSize struct {
	bytes    int64
	measured bool // exact (file or server), not the catalogue's estimate
}

func (e PlanEnv) loadInputs(ctx context.Context, a Area) (areaInputs, []PlanWarning, error) {
	in := areaInputs{sources: map[string]Source{}, sizes: map[string]planSize{}, tooOld: map[string]bool{},
		cells: map[CellKind]CellCounts{}}
	var warns []PlanWarning
	srcs, err := ListSources(ctx, e.DB, a.SourceIDs)
	if err != nil {
		return areaInputs{}, nil, err
	}
	for _, s := range srcs {
		in.sources[s.ID] = s
	}
	for _, id := range a.SourceIDs {
		s, ok := in.sources[id]
		size, err := e.sourceSize(ctx, id, s, ok)
		if err != nil {
			return areaInputs{}, nil, err
		}
		if size.bytes <= 0 {
			warns = append(warns, PlanWarning{Code: WarnSizeUnknown, Params: map[string]any{"source": id}})
		}
		in.sizes[id] = size
		if ok && s.State == SourcePresent && a.RefreshRequestedAt != nil {
			in.tooOld[id] = e.tooOldToPatch(ctx, s)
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
	return in, warns, nil
}

// sourceSize returns the size a download of the source would have: the file
// size of a present source, else the remembered remote size while it is
// younger than a week, else one HEAD request (stored with state known), else
// the catalogue's estimate.
func (e PlanEnv) sourceSize(ctx context.Context, id string, s Source, exists bool) (planSize, error) {
	if exists && s.State == SourcePresent && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	now := e.now()
	if exists && s.SizeBytes != nil && s.SizeCheckedAt != nil && now.Sub(*s.SizeCheckedAt) < sourceRefreshAfter {
		return planSize{bytes: *s.SizeBytes, measured: true}, nil
	}
	url := s.PBFURL
	cat, inCat := osm.RegionByID(id)
	if url == "" && inCat {
		url = cat.URL
	}
	if e.Sizes != nil && url != "" {
		if n, err := e.Sizes.ContentLength(ctx, url); err == nil && n > 0 {
			if err := storeKnownSize(ctx, e.DB, id, url, n, now); err != nil {
				return planSize{}, err
			}
			return planSize{bytes: n, measured: true}, nil
		}
	}
	if exists && s.SizeBytes != nil {
		return planSize{bytes: *s.SizeBytes, measured: s.SizeCheckedAt != nil}, nil
	}
	if inCat && cat.SizeMB > 0 {
		return planSize{bytes: int64(cat.SizeMB) * mb}, nil
	}
	return planSize{}, nil
}

// storeKnownSize remembers a probed remote size. A present source keeps its
// file size; only rows that are not on disk take the remote figure.
func storeKnownSize(ctx context.Context, q Querier, id, url string, n int64, at time.Time) error {
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_sources (id, pbf_url, state, size_bytes, size_checked_at, updated_at)
		VALUES ($1, $2, 'known', $3, $4, now())
		ON CONFLICT (id) DO UPDATE SET size_bytes = EXCLUDED.size_bytes, size_checked_at = EXCLUDED.size_checked_at,
		       updated_at = now()
		 WHERE geo_sources.state <> 'present'`, id, url, n, at); err != nil {
		return fmt.Errorf("plan: store size of %s: %w", id, err)
	}
	return nil
}

// tooOldToPatch reports whether a refresh of the source would need a new
// download: more than maxPatchDiffs behind the replication server, or, when
// that cannot be asked, data older than maxPatchDiffs days.
func (e PlanEnv) tooOldToPatch(ctx context.Context, s Source) bool {
	if e.Replication != nil && s.ReplicationURL != nil && *s.ReplicationURL != "" && s.Sequence != nil {
		if cur, err := e.Replication.CurrentSequence(ctx, *s.ReplicationURL); err == nil {
			return cur-*s.Sequence > maxPatchDiffs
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
}

func (b *stepBuilder) add(s PlanStep) {
	s.Basis = BasisDefault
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
func (b *stepBuilder) sourceSeconds(step string, bytes int64) (float64, bool) {
	rate, ok := b.r.secPerMB[step]
	if !ok {
		return 0, false
	}
	return rate * float64(bytes) / mb, true
}

func (b *stepBuilder) cellStep(step string, kind CellKind, cells, newCells int, persistentStart, transientStart int64) {
	if cells <= 0 {
		return
	}
	per, measured := b.r.bytesPerCell[kind]
	if !measured {
		per = float64(persistentStart)
	}
	transient := transientStart
	if transient == 0 {
		transient = int64(per)
	}
	s := PlanStep{
		Step: step, Cells: cells, sizeMeasured: measured, dbMeasured: true,
		Volumes: []PlanVolume{{Name: kindVolume(kind), Persistent: int64(per * float64(newCells)), Transient: transient}},
	}
	if rate, ok := b.r.secPerCell[step]; ok {
		s.Seconds, s.secondsMeasured = rate*float64(cells), true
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

// planSteps decides the steps the apply run would execute for a, by the
// rules of the run: a step that found no work is left out, a step done in an
// attempt that is continued is not repeated, and an area without a pending
// revision (a refresh only) runs the OSM steps alone.
func planSteps(a Area, in areaInputs, r rates, others []Area) (AreaPlan, []PlanWarning) {
	b := &stepBuilder{r: r, plan: AreaPlan{ID: a.ID}}
	var warns []PlanWarning
	if !a.Pending() {
		return b.finish(a, in), nil
	}
	cont := a.Attempt.Matches(a.DesiredRev, a.RefreshRequestedAt, a.RequestedOps)
	done := func(step string) bool { return cont && a.Attempt.IsDone(step) }

	if a.HasOp(OpDelete) || a.HasOp(OpRemoveOSM) {
		warns = append(warns, b.removalSteps(a, in, others)...)
		if a.HasOp(OpDelete) {
			return b.finish(a, in), warns
		}
	}

	wantOSM := a.HasFeature(FeatureOSMData)
	var sourceBytes int64
	for _, id := range a.SourceIDs {
		sourceBytes += in.sizes[id].bytes
	}

	// 1 source_fetch
	fetchRuns := false
	if wantOSM && !done(planStepSourceFetch) {
		s := PlanStep{Step: planStepSourceFetch, sizeMeasured: true, dbMeasured: true}
		var vol PlanVolume
		secMeasured := true
		for _, id := range a.SourceIDs {
			src, ok := in.sources[id]
			size := in.sizes[id]
			present := ok && src.State == SourcePresent
			var download, patch bool
			switch {
			case !present:
				download = true
			case a.RefreshRequestedAt == nil:
			case a.HasOp(OpRedownload):
				download = true
			case in.tooOld[id]:
				download = true
				if !a.HasOp(OpRedownloadIfTooOld) {
					warns = append(warns, PlanWarning{Code: WarnRedownloadNeeded,
						Params: map[string]any{"area": a.ID, "source": id, "download_bytes": size.bytes}})
				}
			default:
				patch = true
			}
			if !download && !patch {
				continue
			}
			fetchRuns = true
			if !size.measured {
				s.sizeMeasured = false
			}
			if download {
				s.DownloadBytes += size.bytes
				if present && src.SizeBytes != nil {
					// The new file replaces the present one: the growth stays,
					// the new file exists beside the old one until the rename.
					vol.Persistent += size.bytes - *src.SizeBytes
					vol.Transient = max(vol.Transient, size.bytes)
				} else {
					vol.Persistent += size.bytes
				}
			} else {
				vol.Transient = max(vol.Transient, size.bytes) // patch output
			}
			if sec, ok := b.sourceSeconds(planStepSourceFetch, size.bytes); ok {
				s.Seconds += sec
			} else {
				secMeasured = false
			}
		}
		if fetchRuns {
			vol.Name = tasks.VolumeOSM
			s.Volumes = []PlanVolume{vol}
			s.secondsMeasured = secMeasured
			b.add(s)
		}
	}

	// 2 osm_import
	gen := a.OSMGeneration
	if wantOSM && !done(planStepOSMImport) {
		runs := a.OSMGeneration == 0 || fetchRuns || a.HasOp(OpReimport) || planSourcesChanged(a, in) ||
			(a.DesiredRev > a.AppliedRev && (in.importedCats == nil ||
				!SameCategories(a.EffectiveCategories(), in.importedCats)))
		if runs {
			gen++
			s := PlanStep{Step: planStepOSMImport, sizeMeasured: true,
				Volumes: []PlanVolume{{Name: tasks.VolumeOSM, Transient: sourceBytes}}} // filtered copy
			for _, id := range a.SourceIDs {
				if !in.sizes[id].measured {
					s.sizeMeasured = false
				}
			}
			persistentF, peakF := float64(startDBPerSourceByte), float64(startDBPerSourceByte)
			s.dbMeasured = r.dbPerByte > 0 && r.dbPeakPerByte > 0
			if s.dbMeasured {
				persistentF, peakF = r.dbPerByte, r.dbPeakPerByte
			}
			if a.OSMGeneration == 0 {
				s.DatabasePersistent = int64(persistentF * float64(sourceBytes))
			}
			s.DatabaseTransient = int64(peakF * float64(sourceBytes))
			s.Seconds, s.secondsMeasured = b.sourceSeconds(planStepOSMImport, sourceBytes)
			b.add(s)
		}
	}

	// 3 osm_enrich
	if !done(planStepOSMEnrich) && a.EnrichedGeneration < gen {
		s := PlanStep{Step: planStepOSMEnrich, sizeMeasured: true, dbMeasured: true}
		s.Seconds, s.secondsMeasured = b.sourceSeconds(planStepOSMEnrich, sourceBytes)
		b.add(s)
	}

	// A refresh without a pending revision runs the OSM steps only.
	if a.DesiredRev <= a.AppliedRev {
		return b.finish(a, in), warns
	}

	missing := func(kind CellKind) int {
		c := in.cells[kind]
		return max(c.Total-c.Present-c.Empty, 0)
	}
	notPresent := func(kind CellKind) int { return max(in.cells[kind].Total-in.cells[kind].Present, 0) }

	// 4 dem_download
	demAdds := false
	if a.HasFeature(FeatureElevation) && !done(planStepDEMDownload) && missing(KindDEMCell) > 0 {
		n := missing(KindDEMCell)
		b.cellStep(planStepDEMDownload, KindDEMCell, n, n, startDEMCellBytes, startDEMCellTransientBytes)
		demAdds = true
	}
	// 5 brouter_segments
	if a.HasFeature(FeatureRoutingBRouter) && !done(planStepBRouterSegments) && missing(KindBRouterSegment) > 0 {
		n := missing(KindBRouterSegment)
		b.cellStep(planStepBRouterSegments, KindBRouterSegment, n, n, startSegmentBytes, 0)
	}
	// 6 coverage_build
	if a.HasFeature(FeatureCoverage) && !done(planStepCoverageBuild) &&
		(a.DerivedGeneration[FeatureCoverage] < gen || a.HasOp(OpRebuild)) {
		b.cellStep(planStepCoverageBuild, KindCoverageTile, in.cells[KindCoverageTile].Total,
			notPresent(KindCoverageTile), startCoverageCellBytes, 0)
	}
	// 7 routing_tiles
	if a.HasFeature(FeatureRoutingBadRouter) && !done(planStepRoutingTiles) &&
		(a.DerivedGeneration[FeatureRoutingBadRouter] < gen || demAdds || (cont && a.Attempt.DEMAdded) ||
			a.HasOp(OpRebuild)) {
		b.cellStep(planStepRoutingTiles, KindRoutingTile, in.cells[KindRoutingTile].Total,
			notPresent(KindRoutingTile), startRoutingTileBytes, 0)
	}
	return b.finish(a, in), warns
}

// planSourcesChanged reports whether a source's sequence or timestamp
// differs from what the area's last import read.
func planSourcesChanged(a Area, in areaInputs) bool {
	for _, id := range a.SourceIDs {
		s, ok := in.sources[id]
		if !ok {
			continue
		}
		imp, ok := a.OSMImportedSources[id]
		if !ok || !eqInt64(imp.Sequence, s.Sequence) || !eqTime(imp.SourceTimestamp, s.SourceTimestamp) {
			return true
		}
	}
	return false
}

func eqInt64(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func eqTime(a, b *time.Time) bool { return (a == nil) == (b == nil) && (a == nil || a.Equal(*b)) }

// removalSteps plans osm_remove and source_remove: the source files no
// other area lists are freed.
func (b *stepBuilder) removalSteps(a Area, in areaInputs, others []Area) []PlanWarning {
	var warns []PlanWarning
	b.add(PlanStep{Step: planStepOSMRemove, sizeMeasured: true, dbMeasured: true, removal: true})
	s := PlanStep{Step: planStepSourceRemove, sizeMeasured: true, dbMeasured: true, removal: true}
	for _, id := range a.SourceIDs {
		var users []string
		for _, o := range others {
			if o.ID != a.ID && slices.Contains(o.SourceIDs, id) {
				users = append(users, o.ID)
			}
		}
		if len(users) > 0 {
			warns = append(warns, PlanWarning{Code: WarnSourceShared,
				Params: map[string]any{"area": a.ID, "source": id, "areas": users}})
			continue
		}
		if src, ok := in.sources[id]; ok && src.State == SourcePresent && src.SizeBytes != nil {
			s.FreedBytes += *src.SizeBytes
		}
	}
	b.add(s)
	return warns
}

// finish computes the area's duration estimate.
func (b *stepBuilder) finish(a Area, in areaInputs) AreaPlan {
	p := b.plan
	if p.Steps == nil {
		p.Steps = []PlanStep{}
	}
	var sum float64
	all := true
	for _, s := range p.Steps {
		if s.removal {
			continue
		}
		if s.secondsMeasured {
			sum += s.Seconds
		} else {
			all = false
		}
	}
	p.Seconds, p.Basis = sum, BasisMeasured
	if !all {
		var bytes int64
		for _, id := range a.SourceIDs {
			bytes += in.sizes[id].bytes
		}
		p.Seconds = max(sum, StartSecondsPerSourceMB*float64(bytes)/mb)
		p.Basis = BasisDefault
	}
	return p
}

// ---------------------------------------------------------------------------
// Entry points
// ---------------------------------------------------------------------------

// PlanArea returns the steps the apply run would execute for the area as it
// is stored, with their estimates. A continued attempt leaves out the steps
// it has done. The apply run checks DiskNeed() of the result before the area
// and TimeLimit uses its duration.
func PlanArea(ctx context.Context, env PlanEnv, a Area) (AreaPlan, error) {
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return AreaPlan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return AreaPlan{}, err
	}
	in, _, err := env.loadInputs(ctx, a)
	if err != nil {
		return AreaPlan{}, err
	}
	p, _ := planSteps(a, in, r, areas)
	return p, nil
}

// BuildPlan returns, for hypothetical changes, the steps per changed area
// that the apply run would execute, with estimates, totals per file system,
// the disk check result and warnings. Nothing is changed except remembered
// remote source sizes (geo_sources rows in state known).
func BuildPlan(ctx context.Context, env PlanEnv, changes []PlanChange) (Plan, error) {
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return Plan{}, err
	}
	hypo, order, err := applyChanges(areas, changes, env.now())
	if err != nil {
		return Plan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return Plan{}, err
	}
	var others []Area
	for _, a := range areas {
		if h, ok := hypo[a.ID]; !ok || !h.HasOp(OpDelete) {
			others = append(others, a)
		}
	}
	plan := Plan{Areas: []AreaPlan{}, Warnings: []PlanWarning{}}
	var need tasks.DiskNeed
	for _, id := range order {
		a := hypo[id]
		in, warns, err := env.loadInputs(ctx, a)
		if err != nil {
			return Plan{}, err
		}
		plan.Warnings = append(plan.Warnings, warns...)
		ap, warns := planSteps(a, in, r, others)
		plan.Warnings = append(plan.Warnings, warns...)
		if ap.Seconds > LongRunThreshold.Seconds() {
			plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnLongRun,
				Params: map[string]any{"area": a.ID, "seconds": int64(ap.Seconds)}})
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
// the disk check reports nothing missing for any of its volumes.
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
			}
		}
		out = append(out, p)
	}
	return out
}

// applyChanges returns the areas as they would be after the changes, keyed
// by id, and the ids of the changed areas in the order of their first change.
func applyChanges(areas []Area, changes []PlanChange, now time.Time) (map[string]Area, []string, error) {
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
	for _, c := range changes {
		id := c.ID
		if c.Op == ChangeAdd {
			if c.Area == nil {
				return nil, nil, fmt.Errorf("%w: add without area", ErrInvalidArea)
			}
			id = c.Area.RegionID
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
			a, err = hypotheticalNewArea(c.Area)
		} else {
			a, err = get(id)
			if err == nil {
				err = applyChange(&a, c, now)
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
	fs, err := ParseFeatures(in.Features)
	if err != nil {
		return Area{}, err
	}
	if len(fs) == 0 {
		return Area{}, &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(fs); err != nil {
		return Area{}, err
	}
	var cats []string
	if in.Categories != nil {
		if cats, err = NormalizeCategories(*in.Categories); err != nil {
			return Area{}, err
		}
	} else {
		cats = []string{}
	}
	return Area{
		ID: r.ID, Kind: AreaKindCatalog, Label: r.Label, BBox: RegionBBox(r), Features: fs, Categories: cats,
		SourceIDs: []string{r.ID}, AutoUpdate: true, DesiredRev: 1,
	}, nil
}

// applyChange applies one change to a hypothetical area by the rules of the
// admin actions (store.go).
func applyChange(a *Area, c PlanChange, now time.Time) error {
	if a.HasOp(OpDelete) && c.Op != ChangeRemove {
		return ErrAreaDeleting
	}
	addOp := func(op Op) { a.RequestedOps = SortOps(append(a.RequestedOps, op)) }
	switch c.Op {
	case ChangeUpdate:
		if c.Area == nil {
			return nil
		}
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
				had, wants := a.HasFeature(FeatureOSMData), slices.Contains(fs, FeatureOSMData)
				if had && !wants {
					addOp(OpRemoveOSM)
				}
				if wants && !had {
					a.RequestedOps = slices.DeleteFunc(a.RequestedOps, func(op Op) bool { return op == OpRemoveOSM })
				}
				a.Features = fs
				a.DesiredRev++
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
	case ChangeRefresh, ChangeRedownload:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		t := now
		a.RefreshRequestedAt = &t
		if c.Op == ChangeRedownload {
			addOp(OpRedownload)
		}
	case ChangeRebuild:
		if !a.HasFeature(FeatureCoverage) && !a.HasFeature(FeatureRoutingBadRouter) {
			return ErrNothingToBuild
		}
		addOp(OpRebuild)
		a.DesiredRev++
	case ChangeReimport:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		addOp(OpReimport)
		a.DesiredRev++
	default:
		return fmt.Errorf("%w: change %q", ErrInvalidArea, c.Op)
	}
	return nil
}
