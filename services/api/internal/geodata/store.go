package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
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
	// OSMChanged records that a step of this attempt added, replaced or
	// removed rows of the OSM tables (StepResult.OSMChanged). It stays with
	// the attempt until the area is applied, so that the run that applies
	// it reports the change (EventChanged) also when an earlier run made it
	// and left the area to a later run.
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

// ---------------------------------------------------------------------------
// Areas: reading
// ---------------------------------------------------------------------------

const areaCols = `a.id, a.kind, a.label, a.min_lon, a.min_lat, a.max_lon, a.max_lat, a.features, a.categories,
	a.source_ids, a.auto_update, a.desired_rev, a.applied_rev, a.refresh_requested_at, a.requested_ops,
	a.manual_requested_at, a.manual_ignore_disk, a.attempt, a.osm_generation, a.enriched_generation,
	a.osm_source_timestamp, a.osm_imported_sources, a.derived_generation, a.working_job_id::text,
	a.working_step, a.next_attempt_at, a.last_error, a.last_run_stats, a.offline_max_zoom,
	a.offline_refresh_requested_at, a.created_at, a.updated_at`

func scanArea(row pgx.Row) (Area, error) {
	var (
		a                                          Area
		features, ops                              []string
		attempt, imported, derived, lastErr, stats []byte
	)
	err := row.Scan(&a.ID, &a.Kind, &a.Label, &a.BBox.MinLon, &a.BBox.MinLat, &a.BBox.MaxLon, &a.BBox.MaxLat,
		&features, &a.Categories, &a.SourceIDs, &a.AutoUpdate, &a.DesiredRev, &a.AppliedRev,
		&a.RefreshRequestedAt, &ops, &a.ManualRequestedAt, &a.ManualIgnoreDisk, &attempt,
		&a.OSMGeneration, &a.EnrichedGeneration, &a.OSMSourceTimestamp, &imported, &derived,
		&a.WorkingJobID, &a.WorkingStep, &a.NextAttemptAt, &lastErr, &stats, &a.OfflineMaxZoom,
		&a.OfflineRefreshRequestedAt, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Area{}, ErrNotFound
	}
	if err != nil {
		return Area{}, err
	}
	for _, f := range features {
		a.Features = append(a.Features, Feature(f))
	}
	for _, op := range ops {
		a.RequestedOps = append(a.RequestedOps, Op(op))
	}
	if err := unmarshalJSON(attempt, &a.Attempt); err != nil {
		return Area{}, fmt.Errorf("area %s attempt: %w", a.ID, err)
	}
	if err := unmarshalJSON(imported, &a.OSMImportedSources); err != nil {
		return Area{}, fmt.Errorf("area %s osm_imported_sources: %w", a.ID, err)
	}
	if err := unmarshalJSON(derived, &a.DerivedGeneration); err != nil {
		return Area{}, fmt.Errorf("area %s derived_generation: %w", a.ID, err)
	}
	if len(lastErr) > 0 && string(lastErr) != "null" {
		a.LastError = &ErrorInfo{}
		if err := json.Unmarshal(lastErr, a.LastError); err != nil {
			return Area{}, fmt.Errorf("area %s last_error: %w", a.ID, err)
		}
	}
	if err := unmarshalJSON(stats, &a.LastRunStats); err != nil {
		return Area{}, fmt.Errorf("area %s last_run_stats: %w", a.ID, err)
	}
	if a.Categories == nil {
		a.Categories = []string{}
	}
	if a.SourceIDs == nil {
		a.SourceIDs = []string{}
	}
	return a, nil
}

func unmarshalJSON(raw []byte, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// GetArea returns one area; ErrNotFound when it does not exist.
func GetArea(ctx context.Context, q Querier, id string) (Area, error) {
	return scanArea(q.QueryRow(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = $1`, id))
}

// GetAreaForUpdate returns one area and locks its row until the end of the
// transaction q belongs to.
func GetAreaForUpdate(ctx context.Context, q Querier, id string) (Area, error) {
	return scanArea(q.QueryRow(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = $1 FOR UPDATE`, id))
}

// ListAreas returns every area ordered by id.
func ListAreas(ctx context.Context, q Querier) ([]Area, error) {
	rows, err := q.Query(ctx, `SELECT `+areaCols+` FROM geo_areas a ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("list areas: %w", err)
	}
	defer rows.Close()
	var out []Area
	for rows.Next() {
		a, err := scanArea(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AreaWorking reports whether a running job is applying the area
// (working_job_id names a background job that is still running).
func AreaWorking(ctx context.Context, q Querier, a Area) (bool, error) {
	if a.WorkingJobID == nil {
		return false, nil
	}
	var running bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM background_jobs WHERE id = $1::uuid AND status = 'running')`,
		*a.WorkingJobID).Scan(&running)
	if err != nil {
		return false, fmt.Errorf("check working job of area %s: %w", a.ID, err)
	}
	return running, nil
}

// ---------------------------------------------------------------------------
// Areas: writing
// ---------------------------------------------------------------------------

func marshalJSON(v any, empty string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if string(b) == "null" {
		return []byte(empty), nil
	}
	return b, nil
}

func opStrings(ops []Op) []string {
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = string(op)
	}
	return out
}

// InsertAreaRow inserts a complete area row as given (adoption and tests).
// It validates the id, kind, label, bbox, features and the offline detail
// (set exactly with offline_map); it does not set the manual marker or touch
// geo_sources. CreatedAt and UpdatedAt are set by the database.
// ErrAreaExists when the id is taken.
func InsertAreaRow(ctx context.Context, q Querier, a Area) error {
	if !ValidID(a.ID) {
		return fmt.Errorf("%w: id %q", ErrInvalidArea, a.ID)
	}
	if a.Kind != AreaKindCatalog && a.Kind != AreaKindBBox {
		return fmt.Errorf("%w: kind %q", ErrInvalidArea, a.Kind)
	}
	// Rectangle ids and catalogue ids are disjoint (their files share the
	// OSM data directory and the name pattern).
	if (a.Kind == AreaKindBBox) != strings.HasPrefix(a.ID, RectangleIDPrefix) {
		return fmt.Errorf("%w: id %q does not fit kind %s", ErrInvalidArea, a.ID, a.Kind)
	}
	if err := validLabel(a.Label); err != nil {
		return err
	}
	if err := a.BBox.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArea, err)
	}
	if err := CheckRequirements(a.Features); err != nil {
		return err
	}
	if err := checkOfflineDetail(a.OfflineMaxZoom); err != nil {
		return err
	}
	if a.HasFeature(FeatureOfflineMap) != (a.OfflineMaxZoom != nil) {
		if a.OfflineMaxZoom != nil {
			return errOfflineDetailWithoutFeature()
		}
		return fmt.Errorf("%w: area %s has offline_map without a detail", ErrInvalidArea, a.ID)
	}
	attempt, err := marshalJSON(a.Attempt, "{}")
	if err != nil {
		return err
	}
	imported, err := marshalJSON(a.OSMImportedSources, "{}")
	if err != nil {
		return err
	}
	derived, err := marshalJSON(a.DerivedGeneration, "{}")
	if err != nil {
		return err
	}
	stats, err := marshalJSON(a.LastRunStats, "{}")
	if err != nil {
		return err
	}
	var lastErr []byte
	if a.LastError != nil {
		if lastErr, err = json.Marshal(a.LastError); err != nil {
			return err
		}
	}
	categories := a.Categories
	if categories == nil {
		categories = []string{}
	}
	sourceIDs := a.SourceIDs
	if sourceIDs == nil {
		sourceIDs = []string{}
	}
	tag, err := q.Exec(ctx, `
		INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, categories,
		                       source_ids, auto_update, desired_rev, applied_rev, refresh_requested_at,
		                       requested_ops, manual_requested_at, manual_ignore_disk, attempt,
		                       osm_generation, enriched_generation, osm_source_timestamp,
		                       osm_imported_sources, derived_generation, working_job_id, working_step,
		                       next_attempt_at, last_error, last_run_stats, offline_max_zoom,
		                       offline_refresh_requested_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		        $19, $20, $21, $22, $23, $24::uuid, $25, $26, $27, $28, $29, $30)
		ON CONFLICT (id) DO NOTHING`,
		a.ID, a.Kind, strings.TrimSpace(a.Label), a.BBox.MinLon, a.BBox.MinLat, a.BBox.MaxLon, a.BBox.MaxLat,
		FeatureStrings(SortFeatures(a.Features)), categories, sourceIDs, a.AutoUpdate, a.DesiredRev, a.AppliedRev,
		a.RefreshRequestedAt, opStrings(SortOps(a.RequestedOps)), a.ManualRequestedAt, a.ManualIgnoreDisk, attempt,
		a.OSMGeneration, a.EnrichedGeneration, a.OSMSourceTimestamp, imported, derived, a.WorkingJobID,
		a.WorkingStep, a.NextAttemptAt, lastErr, stats, a.OfflineMaxZoom, a.OfflineRefreshRequestedAt)
	if err != nil {
		return fmt.Errorf("insert area %s: %w", a.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAreaExists
	}
	return nil
}

// ActionOptions are the options of an action on an area.
type ActionOptions struct {
	// IgnoreDisk is the request's ignore_disk_check: stored as
	// manual_ignore_disk when the action sets the manual marker.
	IgnoreDisk bool
	// BuildsSegments is the server's segment mode (Policy.BuildsSegments):
	// in build mode the rebuild also has work for an area with BRouter
	// routing only.
	BuildsSegments bool
	// Automatic marks an action no admin waits for (a planned change): it
	// never sets the manual marker, so its work waits for the maintenance
	// window and the disk rules like any automatic work. A marker an admin
	// set before stays.
	Automatic bool
	// CreatedAt, when set, binds the action to the area created at this
	// instant: an area stored under the same id but created at another time
	// (deleted and added again) counts as missing (ErrNotFound).
	CreatedAt *time.Time
	// Offline is the state an area that gains offline_map is checked against
	// (checkOfflineGain: CodeOfflineUnavailable,
	// CodeOfflineLegacyConfirmRequired). nil skips both checks: callers that
	// cannot tell (adoption, tests). The API and planned changes pass it.
	Offline *OfflineGate
	// Effect, when set, receives the work the action left for the tasks
	// (ActionEffect). It is written only when the action succeeds; a caller
	// that runs the action inside its own transaction requests the runs
	// after that transaction committed.
	Effect *ActionEffect
}

// NewArea is an area an admin adds.
type NewArea struct {
	ID         string
	Kind       string // AreaKindCatalog or AreaKindBBox (NewRectangleID, CreateRectangleArea)
	Label      string
	BBox       BBox
	Features   []Feature // validated by the caller (ValidateFeatures with the server's capabilities)
	Categories []string  // requested list; normalized here (empty = all)
	AutoUpdate bool
	// Sources are the source files of the area; a catalogue area has one,
	// itself. A missing geo_sources row is created in state 'known'.
	Sources []NewSource
	// OfflineMaxZoom is the detail level of offline_map; nil takes
	// DefaultOfflineDetail. Refused without offline_map.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace is the admin's confirmation that the managed
	// offline map replaces the manually placed archive (checkOfflineGain).
	ConfirmLegacyReplace bool
	// Approve, when set, approves a pending area request with the new area
	// in the same transaction (approveLocked); a request that is not
	// pending fails the add with ErrRequestNotPending and nothing is
	// created.
	Approve *RequestApproval
}

// NewSource names a source file and where it is downloaded from.
type NewSource struct {
	ID     string
	PBFURL string
}

// CreateArea adds an area: desired_rev 1, nothing applied, and the manual
// marker (adding is an admin action that leaves work pending). A map-only
// area (IsMapOnly) leaves geodata.reconcile nothing to do: it is inserted
// applied (applied_rev = desired_rev) and without the manual marker. Missing
// geo_sources rows are created; a map-only area keeps its sources too. The
// sources must fit the kind (ValidateAreaSources, every source an offered
// catalogue entry; else an *AreaError CodeSourcesInvalid), and the features
// must fit the stored segment mode (CheckSegmentMode: in build mode
// routing_brouter needs osm_data; else a *FeatureError
// CodeRequirementMissing). With offline_map the detail is checked
// (CodeOfflineDetailInvalid; CodeOfflineDetailWithoutFeature without the
// feature) and the area must be allowed to gain the feature
// (checkOfflineGain with opts.Offline, in the transaction that inserts the
// area, which also clears the errors of the area's cells:
// clearOfflineErrorsOf); an area whose geometry has no cells is refused
// (CodeOfflineNoCells). ErrAreaExists when the id is taken. With n.Approve the request is
// approved with the area (ErrRequestNotFound, ErrRequestNotPending,
// *AreaError CodeRequestNoteTooLong for its note).
func CreateArea(ctx context.Context, db DB, n NewArea, opts ActionOptions) (Area, error) {
	cats, err := NormalizeCategories(n.Categories)
	if err != nil {
		return Area{}, err
	}
	var approval RequestApproval
	if n.Approve != nil {
		approval = *n.Approve
		if approval.Note, err = requestNote(approval.Note); err != nil {
			return Area{}, err
		}
	}
	if len(n.Features) == 0 {
		return Area{}, &FeatureError{Code: CodeNoFeature}
	}
	if err := checkOfflineDetail(n.OfflineMaxZoom); err != nil {
		return Area{}, err
	}
	detail, err := offlineDetail(n.Features, n.OfflineMaxZoom, nil)
	if err != nil {
		return Area{}, err
	}
	if err := checkOfflineCells(Area{ID: n.ID, Kind: n.Kind, BBox: n.BBox, Features: n.Features,
		OfflineMaxZoom: detail}); err != nil {
		return Area{}, err
	}
	sourceIDs := make([]string, 0, len(n.Sources))
	for _, s := range n.Sources {
		if !ValidID(s.ID) || s.PBFURL == "" {
			return Area{}, fmt.Errorf("%w: source %q", ErrInvalidArea, s.ID)
		}
		if !slices.Contains(sourceIDs, s.ID) {
			sourceIDs = append(sourceIDs, s.ID)
		}
	}
	if err := validateNewAreaSources(n, sourceIDs); err != nil {
		return Area{}, err
	}
	var out Area
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if n.Approve != nil {
			if err := lockPendingRequest(ctx, tx, approval.RequestID); err != nil {
				return err
			}
		}
		mode, err := lockedSegmentMode(ctx, tx)
		if err != nil {
			return err
		}
		if err := CheckSegmentMode(n.Features, mode); err != nil {
			return err
		}
		if detail != nil {
			if err := checkOfflineGain(ctx, tx, opts.Offline, n.ConfirmLegacyReplace); err != nil {
				return err
			}
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		a := Area{
			ID: n.ID, Kind: n.Kind, Label: n.Label, BBox: n.BBox, Features: n.Features, Categories: cats,
			SourceIDs: sourceIDs, AutoUpdate: n.AutoUpdate, DesiredRev: 1, AppliedRev: 0,
			ManualRequestedAt: &now, ManualIgnoreDisk: opts.IgnoreDisk, OfflineMaxZoom: detail,
		}
		if IsMapOnly(SortFeatures(n.Features)) {
			// Nothing for geodata.reconcile: the offline map is built by its
			// own task.
			a.AppliedRev, a.ManualRequestedAt, a.ManualIgnoreDisk = a.DesiredRev, nil, false
		}
		if err := InsertAreaRow(ctx, tx, a); err != nil {
			return err
		}
		if detail != nil {
			if err := clearOfflineErrorsOf(ctx, tx, a); err != nil {
				return err
			}
		}
		// The new area may need cells an admin asked to delete.
		if _, err := ClearDesiredCleanupRequests(ctx, tx); err != nil {
			return err
		}
		for _, s := range n.Sources {
			if err := EnsureSource(ctx, tx, s.ID, s.PBFURL); err != nil {
				return err
			}
		}
		out, err = GetArea(ctx, tx, n.ID)
		if err != nil || n.Approve == nil {
			return err
		}
		_, err = approveLocked(ctx, tx, approval.RequestID, approval.AdminID, approval.Note, out)
		return err
	})
	if err == nil && opts.Effect != nil {
		*opts.Effect = ActionEffect{Reconcile: out.Pending(), Offline: out.HasFeature(FeatureOfflineMap)}
	}
	return out, err
}

// NewRectangle is a rectangle area an admin adds.
type NewRectangle struct {
	Label      string
	BBox       BBox
	Features   []Feature // validated by the caller (ValidateFeatures with the server's capabilities)
	Categories []string  // requested list; normalized by CreateArea (empty = all)
	AutoUpdate bool
	// OfflineMaxZoom and ConfirmLegacyReplace as in NewArea.
	OfflineMaxZoom       *int
	ConfirmLegacyReplace bool
	// Approve approves a pending area request with the new area
	// (NewArea.Approve).
	Approve *RequestApproval
}

// rectangleIDAttempts bounds the retries of CreateRectangleArea when a
// random id is taken.
const rectangleIDAttempts = 5

// CreateRectangleArea adds a rectangle area: it validates the rectangle
// (ValidateRectangle with maxSqDeg, the setting geodata.max_bbox_sq_deg) and
// the label, chooses the sources (ChooseSources) and creates the area under
// a new rectangle id (CreateArea). It returns the area and the warnings the
// change preview shows for the rectangle, with param area set to the new id:
// those of the source choice, then WarnInsideArea against the stored areas
// not being deleted. Errors: *AreaError with CodeBBoxInvalid or
// CodeNoSource, ErrInvalidArea for the label, the errors of CreateArea.
func CreateRectangleArea(ctx context.Context, db DB, n NewRectangle, maxSqDeg float64, opts ActionOptions) (Area, []PlanWarning, error) {
	if err := n.BBox.ValidateRectangle(maxSqDeg); err != nil {
		return Area{}, nil, err
	}
	if err := validLabel(n.Label); err != nil {
		return Area{}, nil, err
	}
	choice, err := ChooseSources(ctx, db, n.BBox)
	if err != nil {
		return Area{}, nil, err
	}
	stored, err := ListAreas(ctx, db)
	if err != nil {
		return Area{}, nil, err
	}
	stored = slices.DeleteFunc(stored, func(a Area) bool { return a.HasOp(OpDelete) })
	// Decided before the area exists, so it never counts itself.
	inside, err := insideAreaWarnings(ctx, db, n.BBox, "", stored)
	if err != nil {
		return Area{}, nil, err
	}
	sources := make([]NewSource, 0, len(choice.Sources))
	for _, id := range choice.Sources {
		r, _ := osm.RegionByID(id)
		sources = append(sources, NewSource{ID: id, PBFURL: r.URL})
	}
	for range rectangleIDAttempts {
		a, err := CreateArea(ctx, db, NewArea{
			ID: NewRectangleID(), Kind: AreaKindBBox, Label: n.Label, BBox: n.BBox, Features: n.Features,
			Categories: n.Categories, AutoUpdate: n.AutoUpdate, Sources: sources,
			OfflineMaxZoom: n.OfflineMaxZoom, ConfirmLegacyReplace: n.ConfirmLegacyReplace,
			Approve: n.Approve,
		}, opts)
		if errors.Is(err, ErrAreaExists) {
			continue
		}
		if err != nil {
			return Area{}, nil, err
		}
		return a, warningsOfArea(a.ID, append(slices.Clone(choice.Warnings), inside...)), nil
	}
	return Area{}, nil, ErrAreaExists
}

// AreaPatch is an admin edit of an area; nil fields stay unchanged.
type AreaPatch struct {
	Features   []Feature // nil = unchanged; validated by the caller
	Categories *[]string // requested list; empty = all
	AutoUpdate *bool
	Label      *string
	// ConfirmRemoveOSM confirms that removing osm_data deletes the area's
	// map data; without it such a patch fails with ErrConfirmRequired.
	ConfirmRemoveOSM bool
	// OfflineMaxZoom is the new detail level of offline_map; nil keeps the
	// stored one (DefaultOfflineDetail when the area gains the feature).
	// Refused when the area has not and does not gain offline_map.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace confirms that the managed offline map replaces
	// the manually placed archive when the area gains offline_map
	// (checkOfflineGain).
	ConfirmLegacyReplace bool
}

// actionResult is the change an admin action makes to a locked area.
type actionResult struct {
	bump       bool // desired_rev + 1
	addOps     []Op
	removeOps  []Op
	refresh    bool // refresh_requested_at = now()
	clearError bool // last_error = NULL, next_attempt_at = NULL
	// work marks an action that asks for work (everything except label and
	// auto_update): only such an action sets the manual marker, and only
	// when work is pending afterwards.
	work bool
	// offline marks a change that gives geodata.offline_map work
	// (ActionEffect.Offline); offlineRefresh sets
	// offline_refresh_requested_at = now().
	offline, offlineRefresh bool
}

// applyAction locks the area, lets fn decide the change, writes it and
// returns the area as stored.
func applyAction(ctx context.Context, db DB, id string, opts ActionOptions,
	fn func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error)) (Area, error) {
	var (
		out    Area
		effect ActionEffect
	)
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		a, err := GetAreaForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if opts.CreatedAt != nil && !a.CreatedAt.Equal(*opts.CreatedAt) {
			return ErrNotFound
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		res, err := fn(ctx, tx, &a)
		if err != nil {
			return err
		}
		if res.bump {
			a.DesiredRev++
		}
		ops := slices.Clone(a.RequestedOps)
		ops = append(ops, res.addOps...)
		ops = slices.DeleteFunc(ops, func(op Op) bool { return slices.Contains(res.removeOps, op) })
		a.RequestedOps = SortOps(ops)
		if res.refresh {
			a.RefreshRequestedAt = &now
		}
		if res.offlineRefresh {
			a.OfflineRefreshRequestedAt = &now
		}
		if res.clearError {
			a.LastError = nil
			a.NextAttemptAt = nil
		}
		if res.work && a.Pending() && !opts.Automatic {
			a.ManualRequestedAt = &now
			a.ManualIgnoreDisk = opts.IgnoreDisk
		}
		var lastErr []byte
		if a.LastError != nil {
			if lastErr, err = json.Marshal(a.LastError); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE geo_areas
			   SET label = $2, features = $3, categories = $4, auto_update = $5, desired_rev = $6,
			       refresh_requested_at = $7, requested_ops = $8, manual_requested_at = $9,
			       manual_ignore_disk = $10, last_error = $11, next_attempt_at = $12, offline_max_zoom = $13,
			       offline_refresh_requested_at = $14, updated_at = now()
			 WHERE id = $1`,
			a.ID, a.Label, FeatureStrings(SortFeatures(a.Features)), a.Categories, a.AutoUpdate, a.DesiredRev,
			a.RefreshRequestedAt, opStrings(a.RequestedOps), a.ManualRequestedAt, a.ManualIgnoreDisk,
			lastErr, a.NextAttemptAt, a.OfflineMaxZoom, a.OfflineRefreshRequestedAt); err != nil {
			return fmt.Errorf("update area %s: %w", a.ID, err)
		}
		if res.bump {
			// A change of features can make cells desired again: their
			// cleanup requests are taken back.
			if _, err := ClearDesiredCleanupRequests(ctx, tx); err != nil {
				return err
			}
		}
		out, err = GetArea(ctx, tx, id)
		if err == nil {
			effect = ActionEffect{Reconcile: res.work && out.Pending(), Offline: res.offline}
		}
		return err
	})
	if err == nil && opts.Effect != nil {
		*opts.Effect = effect
	}
	return out, err
}

// notDeleting refuses actions on an area that waits for its removal.
func notDeleting(a *Area) error {
	if a.HasOp(OpDelete) {
		return ErrAreaDeleting
	}
	return nil
}

// reRequested reports whether an admin request asks again for work that the
// running attempt has already captured: the op, or (refresh) the refresh.
// The run serves it, and its successful end would drop the request with
// the captured one, so such a request is refused with ErrAreaWorking.
func reRequested(running *Attempt, op Op, refresh bool) bool {
	if running == nil {
		return false
	}
	if refresh {
		return running.RefreshAt != nil
	}
	return slices.Contains(running.Ops, op)
}

// removeOSMNeeded reports whether taking osm_data away from an area has
// anything to delete: map data imported (or an import running), or a source
// file on disk that no other area lists.
func removeOSMNeeded(a Area, working, ownSourcePresent bool) bool {
	return a.OSMGeneration > 0 || working || ownSourcePresent
}

// refuseReRequest returns ErrAreaWorking when a run applying the area has
// captured op (or, with refresh, a refresh) already (reRequested).
func refuseReRequest(ctx context.Context, q Querier, a *Area, op Op, refresh bool) error {
	if a.WorkingJobID == nil {
		return nil
	}
	running, err := runningAttempt(ctx, q, *a)
	if err != nil {
		return err
	}
	if reRequested(running, op, refresh) {
		return ErrAreaWorking
	}
	return nil
}

// runningAttempt returns the attempt of the run applying the area, nil when
// no running job applies it.
func runningAttempt(ctx context.Context, q Querier, a Area) (*Attempt, error) {
	working, err := AreaWorking(ctx, q, a)
	if err != nil || !working {
		return nil, err
	}
	at := a.Attempt
	return &at, nil
}

// ownSourcePresent reports whether one of the area's sources is on disk and
// listed by no other area with osm_data (the source removal would delete its
// file). Areas without osm_data (a map-only area, for example) list sources
// but never use their files.
func ownSourcePresent(ctx context.Context, q Querier, a Area) (bool, error) {
	if len(a.SourceIDs) == 0 {
		return false, nil
	}
	var ok bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1 FROM geo_sources s
		     WHERE s.id = ANY($2::text[]) AND s.state = 'present'
		       AND NOT EXISTS (SELECT 1 FROM geo_areas o
			                    WHERE o.id <> $1 AND s.id = ANY(o.source_ids) AND $3 = ANY(o.features)))`,
		a.ID, a.SourceIDs, string(FeatureOSMData)).Scan(&ok); err != nil {
		return false, fmt.Errorf("sources of area %s: %w", a.ID, err)
	}
	return ok, nil
}

// PatchArea edits an area. A change of features or of the effective
// categories bumps the revision; removing osm_data also adds remove_osm
// (and needs ConfirmRemoveOSM) unless there is nothing to delete (never
// imported, no run applying the area, no source file of its own on disk);
// selecting osm_data again takes a waiting remove_osm back, and is refused
// with ErrAreaWorking while a running attempt already removes the data.
// Changed features must fit the stored segment mode (CheckSegmentMode).
// Label and auto_update never bump and never set the manual marker. Adding
// or removing offline_map, or changing its detail, does not bump either when
// it is the only change; it gives geodata.offline_map work (ActionEffect)
// and, when the area gains the feature, is checked with opts.Offline
// (checkOfflineGain). Gaining the feature or changing its detail is refused
// for an area whose geometry has no cells (CodeOfflineNoCells) and clears
// the errors of the area's cells (clearOfflineErrorsOf).
// Low-level: it does not check whether added features are offered; the API
// and planned changes edit areas through EditArea.
func PatchArea(ctx context.Context, db DB, id string, p AreaPatch, opts ActionOptions) (Area, error) {
	cats, err := checkPatch(p)
	if err != nil {
		return Area{}, err
	}
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		return patchLocked(ctx, tx, a, p, cats, opts.Offline)
	})
}

// checkPatch validates the parts of a patch that do not depend on the
// stored area and returns the normalized categories (nil when unchanged).
func checkPatch(p AreaPatch) ([]string, error) {
	var cats []string
	if p.Categories != nil {
		var err error
		if cats, err = NormalizeCategories(*p.Categories); err != nil {
			return nil, err
		}
	}
	if p.Label != nil {
		if err := validLabel(*p.Label); err != nil {
			return nil, err
		}
	}
	if p.Features != nil {
		if len(p.Features) == 0 {
			return nil, &FeatureError{Code: CodeNoFeature}
		}
		if err := CheckRequirements(p.Features); err != nil {
			return nil, err
		}
	}
	if err := checkOfflineDetail(p.OfflineMaxZoom); err != nil {
		return nil, err
	}
	return cats, nil
}

// patchLocked applies p (checked by checkPatch, cats its normalized
// categories) to the locked area a and returns the change for applyAction.
// gate is ActionOptions.Offline.
func patchLocked(ctx context.Context, tx pgx.Tx, a *Area, p AreaPatch, cats []string, gate *OfflineGate) (actionResult, error) {
	var res actionResult
	next := a.Features
	if p.Features != nil {
		next = p.Features
	}
	detail, err := offlineDetail(next, p.OfflineMaxZoom, a.OfflineMaxZoom)
	if err != nil {
		return actionResult{}, err
	}
	if p.Label != nil {
		a.Label = strings.TrimSpace(*p.Label)
	}
	if p.AutoUpdate != nil {
		a.AutoUpdate = *p.AutoUpdate
	}
	if p.Features != nil && !SameFeatures(a.Features, p.Features) {
		mode, err := lockedSegmentMode(ctx, tx)
		if err != nil {
			return actionResult{}, err
		}
		if err := CheckSegmentMode(p.Features, mode); err != nil {
			return actionResult{}, err
		}
		had, wants := a.HasFeature(FeatureOSMData), slices.Contains(p.Features, FeatureOSMData)
		if had != wants {
			running, err := runningAttempt(ctx, tx, *a)
			if err != nil {
				return actionResult{}, err
			}
			if had {
				own, err := ownSourcePresent(ctx, tx, *a)
				if err != nil {
					return actionResult{}, err
				}
				if removeOSMNeeded(*a, running != nil, own) {
					if !p.ConfirmRemoveOSM {
						return actionResult{}, ErrConfirmRequired
					}
					res.addOps = append(res.addOps, OpRemoveOSM)
				}
			} else {
				if reRequested(running, OpRemoveOSM, false) {
					return actionResult{}, ErrAreaWorking
				}
				res.removeOps = append(res.removeOps, OpRemoveOSM)
			}
		}
		hadOffline, wantsOffline := a.HasFeature(FeatureOfflineMap), slices.Contains(p.Features, FeatureOfflineMap)
		if wantsOffline && !hadOffline {
			if err := checkOfflineGain(ctx, tx, gate, p.ConfirmLegacyReplace); err != nil {
				return actionResult{}, err
			}
		}
		// offline_map is built by geodata.offline_map: a change of it alone
		// leaves geodata.reconcile nothing to do.
		if !SameFeatures(withoutOfflineMap(a.Features), withoutOfflineMap(p.Features)) {
			res.bump, res.work = true, true
		}
		res.offline = hadOffline != wantsOffline
		a.Features = SortFeatures(p.Features)
	}
	if !sameDetail(a.OfflineMaxZoom, detail) {
		res.offline = true
		a.OfflineMaxZoom = detail
	}
	if p.Categories != nil {
		if !SameCategories(a.Categories, cats) {
			res.bump, res.work = true, true
		}
		a.Categories = cats
	}
	if res.offline && a.HasFeature(FeatureOfflineMap) {
		// Gained or detail changed: its cells are to be built for it.
		if err := checkOfflineCells(*a); err != nil {
			return actionResult{}, err
		}
		if err := clearOfflineErrorsOf(ctx, tx, *a); err != nil {
			return actionResult{}, err
		}
	}
	return res, nil
}

// EditRequest is an edit of an area as the API and planned changes ask for
// it; nil fields stay unchanged. The features are given either as the new
// set (Features) or as a change of the stored set (AddFeatures,
// RemoveFeatures), never both.
type EditRequest struct {
	// Features is the new feature set (feature keys); nil = unchanged.
	Features []string
	// AddFeatures and RemoveFeatures change the stored set: the new set is
	// (stored ∪ AddFeatures) \ RemoveFeatures, computed on the locked row.
	// A feature the area has already, or lacks already, is no change.
	AddFeatures    []string
	RemoveFeatures []string
	Categories     *[]string // requested list; empty = all
	AutoUpdate     *bool
	Label          *string
	// ConfirmRemoveOSM confirms that removing osm_data deletes the area's
	// map data (AreaPatch.ConfirmRemoveOSM).
	ConfirmRemoveOSM bool
	// OfflineMaxZoom is the new detail level of offline_map
	// (AreaPatch.OfflineMaxZoom); given alone it changes the detail of an
	// area that has the feature.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace is AreaPatch.ConfirmLegacyReplace.
	ConfirmLegacyReplace bool
}

// featureChange reports whether the request asks for a change of features.
func (r EditRequest) featureChange() bool {
	return r.Features != nil || len(r.AddFeatures) > 0 || len(r.RemoveFeatures) > 0
}

// ChangesFeatures reports whether the request touches the features or the
// categories, so that work may be pending after it (label and auto_update
// alone never leave work).
func (r EditRequest) ChangesFeatures() bool { return r.featureChange() || r.Categories != nil }

// EditArea is the one path that edits an area for the API (PATCH) and for a
// planned change. It parses the feature keys and, on the locked row,
// computes the new feature set, checks that every feature the area gains is
// offered by this server (configured is capabilities' Configured lookup;
// nil skips the check), that the set is not empty and its requirements are
// complete, and then applies the edit as PatchArea does: the desired_rev and
// requested_ops rules, the confirmation for removing osm_data, the segment
// mode, the offline detail and the checks of an area gaining offline_map
// (opts.Offline). Features the area keeps are accepted although no longer
// offered. Errors: ErrNotFound, ErrAreaDeleting, ErrAreaWorking,
// ErrConfirmRequired, *FeatureError, *CategoryError, *AreaError (the
// offline codes), ErrInvalidArea (label; both a set and a change of
// features).
func EditArea(ctx context.Context, db DB, id string, r EditRequest, configured func(capability string) bool,
	opts ActionOptions) (Area, error) {
	var set, add, remove []Feature
	var err error
	if r.Features != nil {
		if len(r.AddFeatures) > 0 || len(r.RemoveFeatures) > 0 {
			return Area{}, fmt.Errorf("%w: features given both as a set and as a change", ErrInvalidArea)
		}
		if set, err = ParseFeatures(r.Features); err != nil {
			return Area{}, err
		}
	}
	if add, err = ParseFeatures(r.AddFeatures); err != nil {
		return Area{}, err
	}
	if remove, err = ParseFeatures(r.RemoveFeatures); err != nil {
		return Area{}, err
	}
	for _, f := range add {
		if slices.Contains(remove, f) {
			return Area{}, &FeatureError{Code: CodeDuplicateFeature, Feature: f}
		}
	}
	// The stored set is not known yet: a given set is checked here as
	// PatchArea checks it, a change after the row is locked.
	p := AreaPatch{Features: set, Categories: r.Categories, AutoUpdate: r.AutoUpdate, Label: r.Label,
		ConfirmRemoveOSM: r.ConfirmRemoveOSM, OfflineMaxZoom: r.OfflineMaxZoom,
		ConfirmLegacyReplace: r.ConfirmLegacyReplace}
	cats, err := checkPatch(p)
	if err != nil {
		return Area{}, err
	}
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if len(add) > 0 || len(remove) > 0 {
			next := slices.DeleteFunc(append(slices.Clone(a.Features), add...),
				func(f Feature) bool { return slices.Contains(remove, f) })
			p.Features = SortFeatures(next)
			if len(p.Features) == 0 {
				return actionResult{}, &FeatureError{Code: CodeNoFeature}
			}
			if err := CheckRequirements(p.Features); err != nil {
				return actionResult{}, err
			}
		}
		if p.Features != nil && configured != nil {
			var gained []Feature
			for _, f := range p.Features {
				if !a.HasFeature(f) {
					gained = append(gained, f)
				}
			}
			if err := CheckOffered(gained, configured); err != nil {
				return actionResult{}, err
			}
		}
		return patchLocked(ctx, tx, a, p, cats, opts.Offline)
	})
}

// RequestRefresh is the row action "Aktualisieren", split per feature:
//   - osm_data: it flags the area for a refresh now, whatever auto_update
//     says, and sets the manual marker; ErrAreaWorking while a running
//     attempt serves a refresh already, which refuses the whole action;
//   - offline_map: it sets offline_refresh_requested_at = now(), so that
//     geodata.offline_map rebuilds the area's cells from the newest served
//     build (ActionEffect.Offline); no reconcile flag, no manual marker.
//
// An area with both gets both. ErrNoOSMData for an area with neither.
func RequestRefresh(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		osmData, offline := a.HasFeature(FeatureOSMData), a.HasFeature(FeatureOfflineMap)
		if !osmData && !offline {
			return actionResult{}, ErrNoOSMData
		}
		var res actionResult
		if osmData {
			if err := refuseReRequest(ctx, tx, a, "", true); err != nil {
				return actionResult{}, err
			}
			res.refresh, res.work = true, true
		}
		if offline {
			res.offline, res.offlineRefresh = true, true
		}
		return res, nil
	})
}

// RequestRedownload is "Neu laden": it adds redownload and flags a refresh.
// ErrAreaWorking while a running attempt holds redownload already.
func RequestRedownload(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !a.HasFeature(FeatureOSMData) {
			return actionResult{}, ErrNoOSMData
		}
		if err := refuseReRequest(ctx, tx, a, OpRedownload, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpRedownload}, refresh: true, work: true}, nil
	})
}

// RequestRebuild is "Abgeleitete Daten neu bauen": it adds rebuild and
// bumps the revision. ErrNothingToBuild for an area without derived data
// (HasDerivedData); ErrAreaWorking while a running attempt holds rebuild.
// In download mode the rebuild downloads the area's segments again.
func RequestRebuild(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !HasDerivedData(*a, opts.BuildsSegments) {
			return actionResult{}, ErrNothingToBuild
		}
		if err := refuseReRequest(ctx, tx, a, OpRebuild, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpRebuild}, bump: true, work: true}, nil
	})
}

// HasDerivedData reports whether the area has data this server derives from
// map data, which the admin's rebuild builds again: coverage, routing tiles,
// or BRouter segments when they are built here (buildsSegments).
func HasDerivedData(a Area, buildsSegments bool) bool {
	return a.HasFeature(FeatureCoverage) || a.HasFeature(FeatureRoutingBadRouter) ||
		(buildsSegments && a.HasFeature(FeatureRoutingBRouter))
}

// RequestReimport is "Neu importieren": it adds reimport and bumps the
// revision. ErrAreaWorking while a running attempt holds reimport.
func RequestReimport(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !a.HasFeature(FeatureOSMData) {
			return actionResult{}, ErrNoOSMData
		}
		if err := refuseReRequest(ctx, tx, a, OpReimport, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpReimport}, bump: true, work: true}, nil
	})
}

// RequestDelete asks for the removal of the area: it adds delete and bumps
// the revision. ErrAreaWorking while a run is applying the area. Asked again
// while the removal waits, an admin's request renews the manual marker; an
// automatic one has nothing to do and gets ErrAreaDeleting. An area with
// offline_map leaves the offline map at once (its cells shrink or go before
// geodata.reconcile removes the row), so the removal gives
// geodata.offline_map work (ActionEffect.Offline).
func RequestDelete(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if a.HasOp(OpDelete) && opts.Automatic {
			return actionResult{}, ErrAreaDeleting
		}
		working, err := AreaWorking(ctx, tx, *a)
		if err != nil {
			return actionResult{}, err
		}
		if working {
			return actionResult{}, ErrAreaWorking
		}
		offline := a.HasFeature(FeatureOfflineMap)
		if a.HasOp(OpDelete) {
			// Asked again: only the marker is renewed.
			return actionResult{work: true, offline: offline}, nil
		}
		return actionResult{addOps: []Op{OpDelete}, bump: true, work: true, offline: offline}, nil
	})
}

// Retry is "Erneut versuchen", offered only while work is pending: it
// clears last_error and next_attempt_at, keeps the attempt (which is
// continued) and sets the manual marker. ErrNothingPending otherwise.
func Retry(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(_ context.Context, _ pgx.Tx, a *Area) (actionResult, error) {
		if !a.Pending() {
			return actionResult{}, ErrNothingPending
		}
		return actionResult{clearError: true, work: true}, nil
	})
}

// BumpRevision increments desired_rev of an area and returns the new
// value. Low-level: callers that act for an admin use the Request*
// functions, which also set the manual marker.
func BumpRevision(ctx context.Context, q Querier, id string) (int64, error) {
	var rev int64
	err := q.QueryRow(ctx, `UPDATE geo_areas SET desired_rev = desired_rev + 1, updated_at = now()
		WHERE id = $1 RETURNING desired_rev`, id).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("bump revision of area %s: %w", id, err)
	}
	return rev, nil
}

// AddOps adds ops to requested_ops (kept sorted, without repeats) without
// touching the revision or the manual marker. Low-level, see BumpRevision.
func AddOps(ctx context.Context, q Querier, id string, ops ...Op) error {
	for _, op := range ops {
		if !slices.Contains(AllOps, op) {
			return fmt.Errorf("%w: op %q", ErrInvalidArea, op)
		}
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_areas a
		   SET requested_ops = ARRAY(SELECT o FROM unnest($2::text[]) WITH ORDINALITY AS t(o, n)
		                              WHERE o = ANY(a.requested_ops || $3::text[]) ORDER BY n),
		       updated_at = now()
		 WHERE a.id = $1`, id, opStrings(AllOps), opStrings(ops))
	if err != nil {
		return fmt.Errorf("add ops to area %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------------------
// Sources
// ---------------------------------------------------------------------------

const sourceCols = `s.id, s.pbf_url, s.replication_url, s.state, s.size_bytes, s.size_checked_at, s.sequence,
	s.source_timestamp, s.fetched_at, s.patched_at, s.download_validator, s.error, s.updated_at`

func scanSource(row pgx.Row) (Source, error) {
	var (
		s      Source
		errRaw []byte
	)
	err := row.Scan(&s.ID, &s.PBFURL, &s.ReplicationURL, &s.State, &s.SizeBytes, &s.SizeCheckedAt, &s.Sequence,
		&s.SourceTimestamp, &s.FetchedAt, &s.PatchedAt, &s.DownloadValidator, &errRaw, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Source{}, ErrNotFound
	}
	if err != nil {
		return Source{}, err
	}
	if len(errRaw) > 0 && string(errRaw) != "null" {
		s.Error = &ErrorInfo{}
		if err := json.Unmarshal(errRaw, s.Error); err != nil {
			return Source{}, fmt.Errorf("source %s error: %w", s.ID, err)
		}
	}
	return s, nil
}

// GetSource returns one source; ErrNotFound when it does not exist.
func GetSource(ctx context.Context, q Querier, id string) (Source, error) {
	return scanSource(q.QueryRow(ctx, `SELECT `+sourceCols+` FROM geo_sources s WHERE s.id = $1`, id))
}

// ListSources returns the sources with the given ids (all sources for nil),
// ordered by id.
func ListSources(ctx context.Context, q Querier, ids []string) ([]Source, error) {
	rows, err := q.Query(ctx, `SELECT `+sourceCols+` FROM geo_sources s
		WHERE $1::text[] IS NULL OR s.id = ANY($1) ORDER BY s.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// EnsureSource creates a source row in state 'known' unless one exists.
func EnsureSource(ctx context.Context, q Querier, id, pbfURL string) error {
	if !ValidID(id) {
		return fmt.Errorf("%w: source %q", ErrInvalidArea, id)
	}
	if _, err := q.Exec(ctx, `INSERT INTO geo_sources (id, pbf_url, state) VALUES ($1, $2, 'known')
		ON CONFLICT (id) DO NOTHING`, id, pbfURL); err != nil {
		return fmt.Errorf("ensure source %s: %w", id, err)
	}
	return nil
}

// RefreshSourceURLs brings the download and replication URLs of the stored
// sources in line with the catalogue: for every geo_sources row whose id is
// a catalogue entry, pbf_url becomes the catalogue URL and replication_url
// the catalogue's updates URL when they differ (an entry without updates URL
// keeps the stored one). Renamed or moved upstream entries thereby stay
// downloadable and patchable. When the replication URL names another feed
// (sameFeed), the stored sequence is cleared: it counts in the old feed, so
// the next patch treats the file as too old (a new download, or
// source_too_old, as redownload_if_too_old says). A mere change of the path
// scheme keeps it. It returns the number of rows changed. The reconcile run
// calls it at its start; adoption writes the same values.
func RefreshSourceURLs(ctx context.Context, q Querier) (int, error) {
	srcs, err := ListSources(ctx, q, nil)
	if err != nil {
		return 0, err
	}
	var (
		ids, urls, repls []string
		resets           []bool
	)
	for _, s := range srcs {
		r, ok := osm.RegionByID(s.ID)
		if !ok || r.URL == "" {
			continue
		}
		stored := ""
		if s.ReplicationURL != nil {
			stored = *s.ReplicationURL
		}
		repl := stored
		if r.UpdatesURL != "" {
			repl = r.UpdatesURL
		}
		if s.PBFURL == r.URL && stored == repl {
			continue
		}
		ids, urls, repls = append(ids, s.ID), append(urls, r.URL), append(repls, repl)
		resets = append(resets, s.Sequence != nil && !sameFeed(stored, repl))
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_sources s SET pbf_url = u.url, replication_url = NULLIF(u.repl, ''),
		       sequence = CASE WHEN u.reset THEN NULL ELSE s.sequence END, updated_at = now()
		  FROM unnest($1::text[], $2::text[], $3::text[], $4::bool[]) AS u(id, url, repl, reset)
		 WHERE s.id = u.id`, ids, urls, repls, resets)
	if err != nil {
		return 0, fmt.Errorf("refresh source URLs: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// sameFeed reports whether two replication URLs name the same feed: equal
// after dropping the scheme and a trailing slash, with the catalogue host's
// older path scheme "<path>-updates" read as "<path>/updates" (the old path
// of an entry that still exists redirects to the new one; file headers carry
// the old form). An empty URL names no feed and matches none.
func sameFeed(a, b string) bool {
	norm := func(u string) string {
		u = strings.TrimSuffix(u, "/")
		if i := strings.Index(u, "://"); i >= 0 {
			u = u[i+3:]
		}
		if base, ok := strings.CutSuffix(u, "-updates"); ok {
			u = base + "/updates"
		}
		return u
	}
	if a == "" || b == "" {
		return false
	}
	return norm(a) == norm(b)
}

// UpsertSource writes every column of a source row (UpdatedAt is set by the
// database).
func UpsertSource(ctx context.Context, q Querier, s Source) error {
	if !ValidID(s.ID) {
		return fmt.Errorf("%w: source %q", ErrInvalidArea, s.ID)
	}
	var errRaw []byte
	if s.Error != nil {
		var err error
		if errRaw, err = json.Marshal(s.Error); err != nil {
			return err
		}
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_sources (id, pbf_url, replication_url, state, size_bytes, size_checked_at, sequence,
		                         source_timestamp, fetched_at, patched_at, download_validator, error, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())
		ON CONFLICT (id) DO UPDATE SET
		    pbf_url = EXCLUDED.pbf_url, replication_url = EXCLUDED.replication_url, state = EXCLUDED.state,
		    size_bytes = EXCLUDED.size_bytes, size_checked_at = EXCLUDED.size_checked_at,
		    sequence = EXCLUDED.sequence, source_timestamp = EXCLUDED.source_timestamp,
		    fetched_at = EXCLUDED.fetched_at, patched_at = EXCLUDED.patched_at,
		    download_validator = EXCLUDED.download_validator, error = EXCLUDED.error, updated_at = now()`,
		s.ID, s.PBFURL, s.ReplicationURL, s.State, s.SizeBytes, s.SizeCheckedAt, s.Sequence,
		s.SourceTimestamp, s.FetchedAt, s.PatchedAt, s.DownloadValidator, errRaw); err != nil {
		return fmt.Errorf("upsert source %s: %w", s.ID, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Artifacts
// ---------------------------------------------------------------------------

const artifactCols = `t.kind, t.cell, t.state, t.origin, t.input_version, t.built_at, t.size_bytes, t.error, t.updated_at, t.cleanup_requested_at`

func scanArtifact(row pgx.Row) (Artifact, error) {
	var (
		t      Artifact
		kind   string
		errRaw []byte
	)
	if err := row.Scan(&kind, &t.Cell, &t.State, &t.Origin, &t.InputVersion, &t.BuiltAt, &t.SizeBytes, &errRaw, &t.UpdatedAt, &t.CleanupRequestedAt); err != nil {
		return Artifact{}, err
	}
	t.Kind = CellKind(kind)
	if len(errRaw) > 0 && string(errRaw) != "null" {
		t.Error = &ErrorInfo{}
		if err := json.Unmarshal(errRaw, t.Error); err != nil {
			return Artifact{}, fmt.Errorf("artifact %s/%s error: %w", kind, t.Cell, err)
		}
	}
	return t, nil
}

// ListArtifacts returns the rows of kind for the given cell ids (every row
// of the kind for nil), keyed by cell id.
func ListArtifacts(ctx context.Context, q Querier, kind CellKind, cells []string) (map[string]Artifact, error) {
	rows, err := q.Query(ctx, `SELECT `+artifactCols+` FROM geo_artifacts t
		WHERE t.kind = $1 AND ($2::text[] IS NULL OR t.cell = ANY($2))`, string(kind), cells)
	if err != nil {
		return nil, fmt.Errorf("list %s artifacts: %w", kind, err)
	}
	defer rows.Close()
	out := map[string]Artifact{}
	for rows.Next() {
		t, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out[t.Cell] = t
	}
	return out, rows.Err()
}

// ListAllArtifacts returns every geo_artifacts row, ordered by kind and cell.
func ListAllArtifacts(ctx context.Context, q Querier) ([]Artifact, error) {
	rows, err := q.Query(ctx, `SELECT `+artifactCols+` FROM geo_artifacts t ORDER BY t.kind, t.cell`)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		t, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// checkCells validates cell ids against kind's pattern.
func checkCells(kind CellKind, cells []string) error {
	for _, c := range cells {
		if _, err := ParseCell(kind, c); err != nil {
			return err
		}
	}
	return nil
}

// RequestCleanup sets cleanup_requested_at on the rows of kind for cells
// (an existing request keeps its time) and returns how many rows it marked.
// It checks only the ids; whether a cell may be deleted is the caller's
// decision, and the cleanup phase checks it again.
func RequestCleanup(ctx context.Context, q Querier, kind CellKind, cells []string) (int, error) {
	if len(cells) == 0 {
		return 0, nil
	}
	if err := checkCells(kind, cells); err != nil {
		return 0, err
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_artifacts SET cleanup_requested_at = COALESCE(cleanup_requested_at, now()), updated_at = now()
		 WHERE kind = $1 AND cell = ANY($2::text[])`, string(kind), cells)
	if err != nil {
		return 0, fmt.Errorf("request cleanup of %s cells: %w", kind, err)
	}
	return int(tag.RowsAffected()), nil
}

// ClearCleanupRequest takes back the cleanup request of the rows of kind for
// cells (a cell that became desired again is kept).
func ClearCleanupRequest(ctx context.Context, q Querier, kind CellKind, cells []string) error {
	if len(cells) == 0 {
		return nil
	}
	if err := checkCells(kind, cells); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		UPDATE geo_artifacts SET cleanup_requested_at = NULL, updated_at = now()
		 WHERE kind = $1 AND cell = ANY($2::text[]) AND cleanup_requested_at IS NOT NULL`,
		string(kind), cells); err != nil {
		return fmt.Errorf("clear cleanup request of %s cells: %w", kind, err)
	}
	return nil
}

// DeleteArtifactRow removes the row of one cell (after its files were
// deleted). A missing row is not an error; the result says whether a row
// was removed.
func DeleteArtifactRow(ctx context.Context, q Querier, kind CellKind, cell string) (bool, error) {
	if _, err := ParseCell(kind, cell); err != nil {
		return false, err
	}
	tag, err := q.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind = $1 AND cell = $2`, string(kind), cell)
	if err != nil {
		return false, fmt.Errorf("delete artifact %s/%s: %w", kind, cell, err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetInputVersions stores the input version of each cell of kind (cell id →
// version) on its existing row, after the step that built or downloaded the
// cell wrote the row. A cell without a row or an empty version is an error:
// the version describes a file (or a confirmed empty cell) that exists.
func SetInputVersions(ctx context.Context, q Querier, kind CellKind, versions map[string]string) error {
	if len(versions) == 0 {
		return nil
	}
	cells := make([]string, 0, len(versions))
	for c := range versions {
		cells = append(cells, c)
	}
	slices.Sort(cells)
	vals := make([]string, len(cells))
	for i, c := range cells {
		if _, err := ParseCell(kind, c); err != nil {
			return err
		}
		if versions[c] == "" {
			return fmt.Errorf("artifact %s/%s: empty input version", kind, c)
		}
		vals[i] = versions[c]
	}
	rows, err := q.Query(ctx, `
		UPDATE geo_artifacts t SET input_version = u.v, updated_at = now()
		  FROM unnest($2::text[], $3::text[]) AS u(c, v)
		 WHERE t.kind = $1 AND t.cell = u.c
		RETURNING t.cell`, string(kind), cells, vals)
	if err != nil {
		return fmt.Errorf("set %s input versions: %w", kind, err)
	}
	defer rows.Close()
	seen := make(map[string]bool, len(cells))
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return fmt.Errorf("set %s input versions: %w", kind, err)
		}
		seen[c] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("set %s input versions: %w", kind, err)
	}
	var missing []string
	for _, c := range cells {
		if !seen[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("set %s input versions: no row for %s", kind, strings.Join(missing, ", "))
	}
	return nil
}

// UpsertArtifacts writes artifact rows (UpdatedAt is set by the database).
// Every cell id is checked against its kind's pattern. A written row loses
// its cleanup request: a step wrote the cell because an area needs it.
func UpsertArtifacts(ctx context.Context, q Querier, arts []Artifact) error {
	if len(arts) == 0 {
		return nil
	}
	kinds := make([]string, len(arts))
	cells := make([]string, len(arts))
	states := make([]string, len(arts))
	origins := make([]*string, len(arts))
	inputs := make([]*string, len(arts))
	built := make([]*time.Time, len(arts))
	sizes := make([]*int64, len(arts))
	errs := make([]*string, len(arts))
	for i, t := range arts {
		if _, err := ParseCell(t.Kind, t.Cell); err != nil {
			return err
		}
		switch t.State {
		case ArtifactPresent, ArtifactEmpty, ArtifactFailed:
		default:
			return fmt.Errorf("artifact %s/%s: unknown state %q", t.Kind, t.Cell, t.State)
		}
		kinds[i], cells[i], states[i] = string(t.Kind), t.Cell, t.State
		origins[i], inputs[i], built[i], sizes[i] = t.Origin, t.InputVersion, t.BuiltAt, t.SizeBytes
		if t.Error != nil {
			b, err := json.Marshal(t.Error)
			if err != nil {
				return err
			}
			s := string(b)
			errs[i] = &s
		}
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_artifacts (kind, cell, state, origin, input_version, built_at, size_bytes, error, updated_at)
		SELECT k, c, s, o, iv, b, sz, e::jsonb, now()
		  FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::bigint[], $8::text[])
		       AS u(k, c, s, o, iv, b, sz, e)
		ON CONFLICT (kind, cell) DO UPDATE SET
		    state = EXCLUDED.state, origin = EXCLUDED.origin, input_version = EXCLUDED.input_version,
		    built_at = EXCLUDED.built_at, size_bytes = EXCLUDED.size_bytes, error = EXCLUDED.error,
		    cleanup_requested_at = NULL, updated_at = now()`,
		kinds, cells, states, origins, inputs, built, sizes, errs); err != nil {
		return fmt.Errorf("upsert artifacts: %w", err)
	}
	return nil
}

// CellCounts are the states of the desired cells of one kind.
type CellCounts struct {
	Present int `json:"cells_present"`
	Empty   int `json:"cells_empty"`
	Failed  int `json:"cells_failed"`
	Total   int `json:"cells_total"`
}

// CountCells counts the states of cells (ids of one kind); cells without a
// row count only towards Total.
func CountCells(ctx context.Context, q Querier, kind CellKind, cells []string) (CellCounts, error) {
	c := CellCounts{Total: len(cells)}
	if len(cells) == 0 {
		return c, nil
	}
	err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE state = 'present'), count(*) FILTER (WHERE state = 'empty'),
		       count(*) FILTER (WHERE state = 'failed')
		  FROM geo_artifacts WHERE kind = $1 AND cell = ANY($2)`, string(kind), cells).
		Scan(&c.Present, &c.Empty, &c.Failed)
	if err != nil {
		return CellCounts{}, fmt.Errorf("count %s cells: %w", kind, err)
	}
	return c, nil
}
