package geodata

import (
	"errors"
	"slices"
	"time"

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
