package geodata

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Row types (geo_areas, geo_sources, geo_artifacts)
// ---------------------------------------------------------------------------

// Area kinds (geo_areas.kind).
const (
	AreaKindCatalog = "catalog" // a catalogue region; id = region id, one source: itself
	AreaKindBBox    = "bbox"    // a rectangle (stage 1c)
)

// Op is a requested operation on an area (geo_areas.requested_ops).
type Op string

const (
	OpReimport           Op = "reimport"              // import again although nothing changed
	OpRebuild            Op = "rebuild"               // rebuild coverage and routing tiles
	OpRebuildOutdated    Op = "rebuild_outdated"      // rebuild only the cells whose inputs changed
	OpRedownload         Op = "redownload"            // download the source files again
	OpRedownloadIfTooOld Op = "redownload_if_too_old" // download when the source is too old to patch
	OpDelete             Op = "delete"                // remove the area (§ removal)
	OpRemoveOSM          Op = "remove_osm"            // remove the area's OSM data, keep the area
)

// AllOps lists every op in a stable order (the order stored lists use).
var AllOps = []Op{OpReimport, OpRebuild, OpRebuildOutdated, OpRedownload, OpRedownloadIfTooOld, OpDelete, OpRemoveOSM}

// Error and status codes stored in last_error.code (and geo_sources.error,
// geo_artifacts.error) that more than one part of the package reads.
const (
	CodeInterrupted          = "interrupted"            // the worker went away while it applied the area
	CodeCancelled            = "cancelled"              // an admin cancelled the run
	CodeTimeout              = "timeout"                // the area exceeded its time limit
	CodeDiskLow              = "disk_low"               // the disk guard stopped the run
	CodeInsufficientDisk     = "insufficient_disk"      // the plan did not fit before the area started
	CodeSourceTooOld         = "source_too_old"         // the source is too old to patch
	CodeSourceMissing        = "source_missing"         // the import found no local source file
	CodeNoData               = "no_data"                // an import that produced no rows (state attention)
	CodeFailedBeforeAdoption = "failed_before_adoption" // adopted region whose last import had failed
)

// CodeSourceGone: a download or patch is due for a source the catalogue marks
// source_missing (the entry no longer exists upstream); params {area,
// source}. The present file is kept; the area waits for an admin, who
// recreates it from sources that exist.
const CodeSourceGone = "source_gone"

// NeedsDecision reports whether an area with this last_error code waits for
// an admin action instead of being retried automatically.
func NeedsDecision(code string) bool { return slices.Contains(decisionCodes, code) }

// ErrorInfo is a structured error: {code, params, message, step, at}.
type ErrorInfo struct {
	Code    string         `json:"code"`
	Params  map[string]any `json:"params,omitempty"`
	Message string         `json:"message,omitempty"`
	Step    string         `json:"step,omitempty"`
	At      *time.Time     `json:"at,omitempty"`
}

// ImportedSource is what the last import of an area read from one source.
type ImportedSource struct {
	Sequence        *int64     `json:"sequence"`
	SourceTimestamp *time.Time `json:"source_timestamp"`
}

// StepStats are the figures of one executed step: its duration, the bytes it
// added per volume and to the OSM tables, the sampled database peak, and the
// size of its input (source bytes for the OSM steps, cells for the grid
// steps) so that plans can derive per-megabyte and per-cell rates.
type StepStats struct {
	Seconds     float64          `json:"seconds"`
	VolumeBytes map[string]int64 `json:"volume_bytes,omitempty"`
	DBBytes     int64            `json:"db_bytes,omitempty"`
	DBPeakBytes int64            `json:"db_peak_bytes,omitempty"`
	SourceBytes int64            `json:"source_bytes,omitempty"`
	// FilteredBytes is the size of the filtered copy of the sources that
	// osm_import keeps on the osm volume (written or reused).
	FilteredBytes int64 `json:"filtered_bytes,omitempty"`
	Cells         int   `json:"cells,omitempty"`
	// RunAt marks the attempt the figures come from: the time its finalize
	// recorded them. last_run_stats keeps the figures of earlier runs for
	// the steps a later run did not execute (the preview learns its rates
	// from them); LastRun picks the steps of the last run.
	RunAt *time.Time `json:"run_at,omitempty"`
	// Fetch is how source_fetch got every source of the step: FetchDownload
	// or FetchPatch; empty when the sources were handled differently, so
	// that the rate of each kind is learned only from runs of that kind.
	Fetch string `json:"fetch,omitempty"`
}

// LastRun returns the figures of the last successful run among stats: the
// steps that carry the latest RunAt. Figures written before the marker
// existed carry none; while no step carries one, all of them stand.
func LastRun(stats map[string]StepStats) map[string]StepStats {
	var latest *time.Time
	for _, st := range stats {
		if st.RunAt != nil && (latest == nil || st.RunAt.After(*latest)) {
			latest = st.RunAt
		}
	}
	if latest == nil {
		return stats
	}
	out := make(map[string]StepStats, len(stats))
	for k, st := range stats {
		if st.RunAt != nil && st.RunAt.Equal(*latest) {
			out[k] = st
		}
	}
	return out
}

// The kinds of a source_fetch run (StepStats.Fetch).
const (
	FetchDownload = "download"
	FetchPatch    = "patch"
)

// Attempt records how far one piece of work on an area has come. It is
// bound to the revision, refresh flag and ops captured when the area
// started; it is continued only while all three are unchanged.
type Attempt struct {
	Rev         int64                `json:"rev,omitempty"`
	RefreshAt   *time.Time           `json:"refresh_at,omitempty"`
	Ops         []Op                 `json:"ops,omitempty"`
	Done        []string             `json:"done,omitempty"`
	StepStarted map[string]time.Time `json:"step_started,omitempty"`
	DEMAdded    bool                 `json:"dem_added,omitempty"`
	// NoData records that the import of this attempt produced no rows, so
	// that the successful finalize keeps last_error no_data also when a
	// later step failed in between.
	NoData bool `json:"no_data,omitempty"`
	// OSMChanged records that a step of this attempt added or replaced rows
	// of the OSM tables (StepResult.OSMChanged). It stays with the attempt
	// until the area is applied, so that the run that applies it reports the
	// change (EventChanged) also when an earlier run made it and left the
	// area to a later run. The removal of the area's map data clears it.
	OSMChanged bool                 `json:"osm_changed,omitempty"`
	Stats      map[string]StepStats `json:"stats,omitempty"`
}

// Begun reports whether the attempt holds work in progress.
func (a Attempt) Begun() bool { return a.Rev != 0 }

// Matches reports whether the attempt belongs to the work named by rev,
// refreshAt and ops (ops compared as sets, times as instants).
func (a Attempt) Matches(rev int64, refreshAt *time.Time, ops []Op) bool {
	if !a.Begun() || a.Rev != rev {
		return false
	}
	if (a.RefreshAt == nil) != (refreshAt == nil) {
		return false
	}
	if a.RefreshAt != nil && !a.RefreshAt.Equal(*refreshAt) {
		return false
	}
	return slices.Equal(SortOps(a.Ops), SortOps(ops))
}

// IsDone reports whether step executed successfully in this attempt.
func (a Attempt) IsDone(step string) bool { return slices.Contains(a.Done, step) }

// Area is a geo_areas row.
type Area struct {
	ID                 string
	Kind               string
	Label              string
	BBox               BBox
	Features           []Feature
	Categories         []string // stored list; empty = all (EffectiveCategories)
	SourceIDs          []string
	AutoUpdate         bool
	DesiredRev         int64
	AppliedRev         int64
	RefreshRequestedAt *time.Time
	RequestedOps       []Op
	ManualRequestedAt  *time.Time
	ManualIgnoreDisk   bool
	Attempt            Attempt
	Import             ImportState
	OSMGeneration      int64
	EnrichedGeneration int64
	OSMSourceTimestamp *time.Time
	OSMImportedSources map[string]ImportedSource
	DerivedGeneration  map[Feature]int64
	WorkingJobID       *string
	WorkingStep        *string
	NextAttemptAt      *time.Time
	LastError          *ErrorInfo
	LastRunStats       map[string]StepStats
	// OfflineMaxZoom is the area's detail level in the offline map, set
	// exactly when the area has offline_map (MinOfflineDetail to
	// MaxOfflineDetail).
	OfflineMaxZoom *int
	// OfflineRefreshRequestedAt is the last "Aktualisieren" of the area's
	// offline cells: a cell counts as refreshed once it was built at or
	// after it. Never cleared.
	OfflineRefreshRequestedAt *time.Time
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
}

// Pending reports whether work is waiting for the area.
func (a Area) Pending() bool { return a.DesiredRev > a.AppliedRev || a.RefreshRequestedAt != nil }

// HasFeature reports whether the area wants f.
func (a Area) HasFeature(f Feature) bool { return slices.Contains(a.Features, f) }

// HasOp reports whether op is requested.
func (a Area) HasOp(op Op) bool { return slices.Contains(a.RequestedOps, op) }

// EffectiveCategories returns the expanded category list of the area.
func (a Area) EffectiveCategories() []string { return EffectiveCategories(a.Categories) }

// SortOps returns the distinct known ops of ops in the order of AllOps.
func SortOps(ops []Op) []Op {
	out := make([]Op, 0, len(ops))
	for _, op := range AllOps {
		if slices.Contains(ops, op) {
			out = append(out, op)
		}
	}
	return out
}

// Source states (geo_sources.state).
const (
	SourceKnown   = "known"   // not on disk; size remembered for plans
	SourcePresent = "present" // on disk at the recorded sequence and timestamp
	SourceFailed  = "failed"
)

// Source is a geo_sources row: one catalogue source file.
type Source struct {
	ID                string
	PBFURL            string
	ReplicationURL    *string
	State             string
	SizeBytes         *int64
	SizeCheckedAt     *time.Time
	Sequence          *int64
	SourceTimestamp   *time.Time
	FetchedAt         *time.Time
	PatchedAt         *time.Time
	DownloadValidator *string
	Error             *ErrorInfo
	UpdatedAt         time.Time
}

// Artifact states and origins (geo_artifacts).
const (
	ArtifactPresent = "present"
	ArtifactEmpty   = "empty" // confirmed to have no output; never inferred from a missing file
	ArtifactFailed  = "failed"

	OriginDownload = "download"
	OriginBuild    = "build"
	OriginAdopted  = "adopted"
)

// Artifact is a geo_artifacts row: the state of one cell of a grid.
type Artifact struct {
	Kind         CellKind
	Cell         string
	State        string
	Origin       *string
	InputVersion *string
	BuiltAt      *time.Time
	SizeBytes    *int64
	Error        *ErrorInfo
	UpdatedAt    time.Time
	// CleanupRequestedAt is set when an admin asked to delete the cell; the
	// reconcile run deletes it or clears the flag.
	CleanupRequestedAt *time.Time
}

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

var (
	ErrNotFound        = errors.New("geodata: area not found")
	ErrAreaExists      = errors.New("geodata: area exists")
	ErrAreaWorking     = errors.New("geodata: a run is applying the area")
	ErrAreaDeleting    = errors.New("geodata: the area is being deleted")
	ErrConfirmRequired = errors.New("geodata: removing the map data needs confirmation")
	ErrNothingPending  = errors.New("geodata: no work is pending for the area")
	ErrNoOSMData       = errors.New("geodata: the area has no map data feature")
	ErrNothingToBuild  = errors.New("geodata: the area has no derived data feature")
	ErrInvalidArea     = errors.New("geodata: invalid area")
)

// AreaIDPattern is the pattern of area and source ids; ids are single path
// segments.
var AreaIDPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// maxIDLen and maxLabelLen bound stored ids and labels.
const (
	maxIDLen    = 100
	maxLabelLen = 200
)

// ValidID reports whether id is a valid area or source id.
func ValidID(id string) bool { return len(id) <= maxIDLen && AreaIDPattern.MatchString(id) }

func validLabel(l string) error {
	l = strings.TrimSpace(l)
	if l == "" || len(l) > maxLabelLen {
		return fmt.Errorf("%w: label must have 1 to %d characters", ErrInvalidArea, maxLabelLen)
	}
	return nil
}
