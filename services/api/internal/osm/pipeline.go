package osm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

// Pipeline orchestrates OSM data import.
type Pipeline struct {
	Pool    *pgxpool.Pool
	DataDir string
	DBURL   string
}

// PipelineConfig holds per-run import settings.
type PipelineConfig struct {
	Categories   []string
	BuildBRouter bool
	// LocalPBFOnly imports the source file that is already on disk and never
	// downloads: the 7-day cache rule and the free-space check are skipped,
	// and a missing file fails with CodeSourceMissing. Used when a scheduled
	// job fetched the file itself.
	LocalPBFOnly bool
	// SkipDiskCheck skips the free-space check before a download (the
	// caller checked the space already, or the admin chose to start anyway).
	SkipDiskCheck bool
	// SourcePath overrides the source file path; "" means
	// <DataDir>/<region id>-latest.osm.pbf.
	SourcePath string
}

// CodeSourceMissing is the failure code of RunPerRegion with LocalPBFOnly
// when the source file does not exist.
const CodeSourceMissing = "osm.import.source_missing"

// PhaseReporter is the progress part of ProgressReporter. Functions that
// return their outcome as an error take it instead of a ProgressReporter.
type PhaseReporter interface {
	SetPhase(phase string)
	SetProgress(current int64)
	SetTotal(total int64)
}

// PipelineError is a pipeline failure with its structured code (the codes
// reportPipelineFailure sends, e.g. "osm.import.osm2pgsql_failed") and
// parameters.
type PipelineError struct {
	Code   string
	Params map[string]any
	// Message is the legacy free-text message.
	Message string
	Err     error
}

func (e *PipelineError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code
}

func (e *PipelineError) Unwrap() error { return e.Err }

// capturingReporter adapts a PhaseReporter to ProgressReporter and records
// the failure instead of reporting it.
type capturingReporter struct {
	PhaseReporter
	failed  bool
	code    string
	params  map[string]any
	message string
}

func (r *capturingReporter) Fail(msg string) { r.failed = true; r.message = msg }
func (r *capturingReporter) Complete()       {}
func (r *capturingReporter) SetMessageCode(code string, params map[string]any) {
	r.code = code
	r.params = params
}

func (r *capturingReporter) err(ctx context.Context) error {
	if !r.failed {
		return nil
	}
	pe := &PipelineError{Code: r.code, Params: r.params, Message: r.message}
	if ctx.Err() != nil {
		pe.Err = context.Cause(ctx)
	}
	return pe
}

// RunPerRegionErr runs RunPerRegion and returns its outcome: nil on success,
// a *PipelineError on failure. When ctx was cancelled, the error also wraps
// the context's cause, so errors.Is(err, context.Canceled) and the stop
// causes of the scheduler work. It never calls Complete or Fail.
func (p *Pipeline) RunPerRegionErr(ctx context.Context, reg Region, config PipelineConfig, reporter PhaseReporter) error {
	cr := &capturingReporter{PhaseReporter: reporter}
	if ok := p.RunPerRegion(ctx, reg, config, cr); ok {
		return nil
	}
	if err := cr.err(ctx); err != nil {
		return err
	}
	return &PipelineError{Code: "osm.import.failed", Message: "osm import failed"}
}

// ProgressReporter abstracts job tracking from pipeline logic.
type ProgressReporter interface {
	SetPhase(phase string)
	SetProgress(current int64)
	SetTotal(total int64)
	Fail(errMsg string)
	Complete()
}

type structuredProgressReporter interface {
	SetMessageCode(code string, params map[string]any)
}

func reportPipelineFailure(reporter ProgressReporter, code string, params map[string]any, legacyMessage string) {
	if structured, ok := reporter.(structuredProgressReporter); ok {
		structured.SetMessageCode(code, params)
	}
	reporter.Fail(legacyMessage)
}

// osm2pgsql 2.x Fortschritts-Pattern: "Processing: Node(12345k 1500.0/s) Way(0k 0.00/s) Relation(0 0.00/s)"
var osmProgressNodeRe = regexp.MustCompile(`Node\((\d+)k`)
var osmProgressWayRe = regexp.MustCompile(`Way\((\d+)k`)

// Env-Vars für Lua-Script (eine Kategorie kann mehrere Lua-Flags setzen)
var categoryEnvVars = map[string][]string{
	"summits":        {"SKADIA_IMPORT_PEAKS"},
	"passes":         {"SKADIA_IMPORT_PASSES"},
	"lifts":          {"SKADIA_IMPORT_LIFTS"},
	"settlements":    {"SKADIA_IMPORT_SETTLEMENTS"},
	"gastronomy":     {"SKADIA_IMPORT_GASTRONOMY"},
	"accommodation":  {"SKADIA_IMPORT_ACCOMMODATION"},
	"infrastructure": {"SKADIA_IMPORT_INFRASTRUCTURE"},
	"transport":      {"SKADIA_IMPORT_TRANSPORT"},
	"viewpoints":     {"SKADIA_IMPORT_VIEWPOINTS"},
	"shops":          {"SKADIA_IMPORT_SHOPS"},
	"sport":          {"SKADIA_IMPORT_SPORT"},
	"camping":        {"SKADIA_IMPORT_CAMPING"},
	"information":    {"SKADIA_IMPORT_INFORMATION"},
	"landmarks":      {"SKADIA_IMPORT_LANDMARKS"},
	"religion":       {"SKADIA_IMPORT_RELIGION"},
	"ways":           {"SKADIA_IMPORT_WAYS"},
	"waterways":      {"SKADIA_IMPORT_WATERWAYS"},
	"forests":        {"SKADIA_IMPORT_FORESTS"},
	"glaciers":       {"SKADIA_IMPORT_GLACIERS"},
	"wetlands":       {"SKADIA_IMPORT_WETLANDS"},
	"boundaries":     {"SKADIA_IMPORT_BOUNDARIES"},
	"pistes":         {"SKADIA_IMPORT_PISTES"},
	"ferries":        {"SKADIA_IMPORT_FERRIES"},
	"climbing":       {"SKADIA_IMPORT_CLIMBING"},
	"routes":         {"SKADIA_IMPORT_ROUTES"},
	"landuse":        {"SKADIA_IMPORT_LANDUSE"},
	"railways":       {"SKADIA_IMPORT_RAILWAYS"},
	"wind_turbines":  {"SKADIA_IMPORT_WIND_TURBINES"},
}

// RunEnrichmentAndSplitting führt Spatial Enrichment + Intersection Splitting aus.
// Kann als separater Background-Job nach dem Import laufen.
func (p *Pipeline) RunEnrichmentAndSplitting(ctx context.Context,
	regionFilter string, reporter ProgressReporter) {
	if err := p.RunEnrichmentAndSplittingErr(ctx, regionFilter, EnrichmentOptions{}, reporter); err != nil {
		if pe, ok := errors.AsType[*PipelineError](err); ok {
			reportPipelineFailure(reporter, pe.Code, pe.Params, pe.Message)
		} else {
			reporter.Fail(err.Error())
		}
		return
	}
	reporter.Complete()
}

// EnrichmentOptions tunes RunEnrichmentAndSplittingErr.
type EnrichmentOptions struct {
	// NoGlobalFallback: a region filter that selects no ways is an error
	// (code "osm.enrichment.empty_extent"), never an enrichment of all ways.
	NoGlobalFallback bool
	// Extent, when set, replaces the expanded extent of the region's ways
	// (SpatialEnrichmentOptions.Extent).
	Extent *ExtractBBox
}

// RunEnrichmentAndSplittingErr runs the spatial enrichment for regionFilter
// and returns its outcome (*PipelineError on failure) instead of calling
// reporter.Complete or Fail.
func (p *Pipeline) RunEnrichmentAndSplittingErr(ctx context.Context, regionFilter string,
	opts EnrichmentOptions, reporter PhaseReporter) error {
	reporter.SetPhase("enrichment")
	reporter.SetProgress(0)
	slog.Info("osm enrichment: starting spatial enrichment")

	// Coverage Layer: subdivided polygon tables no longer needed — Go in-memory rasterization
	// replaces SQL-based polygon joins (forest, landuse, water, protected, urbanization, river, noise).

	if err := RunSpatialEnrichmentOpts(ctx, p.Pool, regionFilter,
		SpatialEnrichmentOptions(opts), func(current, total int64) {
			if current == 0 && total > 0 {
				reporter.SetTotal(total)
			}
			reporter.SetProgress(current)
		}); err != nil {
		slog.Error("osm enrichment: spatial enrichment failed", "error", err)
		code := "osm.enrichment.spatial_failed"
		if errors.Is(err, ErrEmptyEnrichmentExtent) {
			code = "osm.enrichment.empty_extent"
		}
		return &PipelineError{
			Code:    code,
			Params:  map[string]any{"error": err.Error()},
			Message: "Spatial Enrichment fehlgeschlagen: " + err.Error(),
			Err:     err,
		}
	}

	// SplitAtIntersections removed: osm_ways_noded is no longer consumed.
	// The Go-side topology builder (routing/graph/topology.go: BuildTopology)
	// reads osm_ways directly and creates per-vertex-pair edges with
	// coordinate-hashing for intersection detection. pgr_createTopology
	// was already non-fatal (removed in pgRouting 4.0+).

	slog.Info("osm enrichment: completed")
	return nil
}

// RunTopologyOnly was removed: pgr_createTopology was removed in pgRouting 4.0.1,
// and BadRouter's CSR graph builder (routing/graph/topology.go) computes topology
// directly from osm_ways coordinates. No SQL-based topology needed.

// downloadWithProgress lädt eine Datei herunter und ruft progress(downloaded, total) auf.
func downloadWithProgress(ctx context.Context, url, destPath string, progress func(downloaded, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()

	var downloaded int64
	var lastProgressAt time.Time
	buf := make([]byte, 256*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			downloaded += int64(n)
			if time.Since(lastProgressAt) >= 2*time.Second {
				progress(downloaded, total)
				lastProgressAt = time.Now()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", destPath, err)
	}
	progress(downloaded, total) // Final update
	return nil
}

// computeCacheMB calculates the optimal osm2pgsql --cache value in MB.
// Reads available RAM from /proc/meminfo (Linux). Returns 0 if RAM is insufficient
// (caller should fall back to --flat-nodes).
// Scales dynamically: uses 40% of available RAM, capped at 2x PBF size.
func computeCacheMB(totalPBFBytes int64) int {
	availMB := availableRAMMB()
	pbfMB := max(totalPBFBytes/(1024*1024), 1)

	// Mindestens 1 GB RAM frei → Cache verwenden
	if availMB < 1024 {
		slog.Warn("osm import: insufficient RAM for cache, using --flat-nodes",
			"available_mb", availMB)
		return 0
	}

	// 40% of available RAM
	cacheMB := availMB * 40 / 100
	// Cap at 2x PBF size (more is wasteful) — but only if maxCache > 256
	if maxCache := pbfMB * 2; cacheMB > maxCache && maxCache > 256 {
		cacheMB = maxCache
	}
	// Floor: mindestens 256 MB
	if cacheMB < 256 {
		cacheMB = 256
	}

	slog.Info("osm import: cache calculation",
		"available_ram_mb", availMB, "pbf_total_mb", pbfMB, "cache_mb", cacheMB)
	return int(cacheMB)
}

// availableRAMMB reads MemAvailable from /proc/meminfo.
// Returns a conservative fallback (2048 MB) if detection fails.
func availableRAMMB() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 2048
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return kb / 1024
				}
			}
		}
	}
	return 2048
}

// sanitizeStagingSchema validates a staging schema name contains only safe characters.
// [I5] SQL injection defense — only alphanumeric + underscore allowed.
var validSchemaRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// stagingSchemaPrefix starts the name of every staging schema an import
// creates.
const stagingSchemaPrefix = "staging_"

// StagingSchema returns the name of the staging schema the import of
// regionID writes to. The error reports a name that would not be a plain
// identifier; the name is returned with it for messages only.
func StagingSchema(regionID string) (string, error) {
	name := stagingSchemaPrefix + strings.ReplaceAll(regionID, "-", "_")
	if !validSchemaRe.MatchString(name) {
		return name, fmt.Errorf("invalid staging schema name %q for region %q", name, regionID)
	}
	return name, nil
}

// DropStagingSchema drops the staging schema of regionID, if any. An import
// that was killed leaves its schema (with the slim middle tables) behind;
// the next import of the region replaces it, a removal of the region drops
// it here.
func (p *Pipeline) DropStagingSchema(ctx context.Context, regionID string) error {
	name, err := StagingSchema(regionID)
	if err != nil {
		return err
	}
	if _, err := p.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
		return fmt.Errorf("drop staging schema %s: %w", name, err)
	}
	return nil
}

// DropStagingSchemas drops every staging schema in the database and returns
// their names. The caller guarantees that no import runs: the schemas are
// what killed imports left behind.
func (p *Pipeline) DropStagingSchemas(ctx context.Context) ([]string, error) {
	rows, err := p.Pool.Query(ctx, `SELECT nspname FROM pg_namespace WHERE starts_with(nspname, $1) ORDER BY nspname`,
		stagingSchemaPrefix)
	if err != nil {
		return nil, fmt.Errorf("list staging schemas: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list staging schemas: %w", err)
	}
	var dropped []string
	var errs []error
	for _, name := range names {
		if !validSchemaRe.MatchString(name) {
			continue
		}
		if _, err := p.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
			errs = append(errs, fmt.Errorf("drop staging schema %s: %w", name, err))
			continue
		}
		dropped = append(dropped, name)
	}
	return dropped, errors.Join(errs...)
}

// querier abstracts pgxpool.Pool and pgx.Tx so that ClearRegionData / ImportRegionFromStaging
// can run either standalone or inside a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type pgTuningInput struct {
	AvailRAMMB          int64
	HasSharedBuffers    bool
	PGSharedBuffersMB   int64
	HasMaintWorkMem     bool
	PGMaintWorkMemMB    int64
	HasMaxParallelMaint bool
	PGMaxParallelMaint  int
}

// shouldInjectPGOptions returns false when PGOPTIONS injection is explicitly
// disabled (e.g. PgBouncer / RDS Proxy deployments that reject startup options)
// or when dbURL already supplies an explicit options query parameter.
func shouldInjectPGOptions(dbURL string) bool {
	if os.Getenv("SKADIA_OSM_DISABLE_PGOPTIONS") == "1" {
		return false
	}
	if u, err := url.Parse(dbURL); err == nil {
		if u.Query().Has("options") {
			return false
		}
	}
	return true
}

// resolveOSMImportPGTuning determines safe per-session PostgreSQL tuning values
// for osm2pgsql's libpq connections (passed via PGOPTIONS). When the live server's
// shared_buffers / maintenance_work_mem settings can be inspected, maintenance_work_mem
// is bounded so concurrent osm2pgsql index-build sessions stay within PostgreSQL's
// container memory limit.
func resolveOSMImportPGTuning(ctx context.Context, pool *pgxpool.Pool) (maintWorkMemMB int64, maxParallelMaintWorkers int) {
	in := pgTuningInput{AvailRAMMB: availableRAMMB()}
	if pool == nil {
		return computeOSMImportPGTuning(in)
	}

	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	rows, err := pool.Query(queryCtx, `
		SELECT name, setting, COALESCE(unit, '')
		FROM pg_settings
		WHERE name IN ('shared_buffers', 'maintenance_work_mem', 'max_parallel_maintenance_workers')
	`)
	if err != nil {
		slog.Warn("osm import: failed to inspect pg_settings for tuning (using fallback)", "error", err)
		return computeOSMImportPGTuning(in)
	}
	defer rows.Close()

	for rows.Next() {
		var name, setting, unit string
		if scanErr := rows.Scan(&name, &setting, &unit); scanErr != nil {
			continue
		}
		val, parseErr := strconv.ParseInt(setting, 10, 64)
		if parseErr != nil {
			continue
		}
		switch name {
		case "shared_buffers":
			if mb, ok := pgSettingToMB(val, unit); ok {
				in.HasSharedBuffers = true
				in.PGSharedBuffersMB = mb
			}
		case "maintenance_work_mem":
			if mb, ok := pgSettingToMB(val, unit); ok {
				in.HasMaintWorkMem = true
				in.PGMaintWorkMemMB = mb
			}
		case "max_parallel_maintenance_workers":
			if workers, atoiErr := strconv.Atoi(setting); atoiErr == nil && workers >= 0 && workers <= 1024 {
				in.HasMaxParallelMaint = true
				in.PGMaxParallelMaint = workers
			}
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("osm import: pg_settings iteration error (using fallback)", "error", err)
		return computeOSMImportPGTuning(pgTuningInput{AvailRAMMB: in.AvailRAMMB})
	}
	return computeOSMImportPGTuning(in)
}

func pgSettingToMB(val int64, unit string) (int64, bool) {
	switch unit {
	case "B":
		return val / (1024 * 1024), true
	case "kB":
		return val / 1024, true
	case "8kB":
		return (val * 8) / 1024, true
	case "16kB":
		return (val * 16) / 1024, true
	case "32kB":
		return (val * 32) / 1024, true
	case "MB":
		return val, true
	case "GB":
		return val * 1024, true
	case "TB":
		return val * 1024 * 1024, true
	default:
		return 0, false
	}
}

func computeOSMImportPGTuning(in pgTuningInput) (maintWorkMemMB int64, maxParallelMaintWorkers int) {
	if in.HasSharedBuffers {
		// osm2pgsql opens up to ~4 concurrent connections during Stage 2 index
		// builds. Bound per-session maintenance_work_mem to shared_buffers/6
		// (capped at 1024MB) so 4 concurrent sessions + shared_buffers stay
		// safely below Postgres's container mem_limit (e.g. 4GB shared_buffers +
		// 4*682MB = 6.7GB < 8GB), while never lowering below PostgreSQL's own
		// configured maintenance_work_mem.
		sharedMB := max(in.PGSharedBuffersMB, 1)
		pgCap := max(sharedMB/6, 64)
		target := min(min(in.AvailRAMMB*10/100, 1024), pgCap)
		floor := int64(64)
		if in.HasMaintWorkMem {
			floor = max(in.PGMaintWorkMemMB, 64)
		}
		maintWorkMemMB = max(target, floor)

		// Preserve explicit 0 (operator disabled parallel maintenance workers).
		if in.HasMaxParallelMaint && in.PGMaxParallelMaint == 0 {
			return maintWorkMemMB, 0
		}
		if sharedMB < 1024 {
			if in.HasMaxParallelMaint {
				maxParallelMaintWorkers = min(in.PGMaxParallelMaint, 2)
			} else {
				maxParallelMaintWorkers = 2
			}
		} else {
			maxParallelMaintWorkers = max(in.PGMaxParallelMaint, 4)
		}
		return maintWorkMemMB, maxParallelMaintWorkers
	}

	// Conservative fallback when pg_settings cannot be read.
	maintWorkMemMB = max(min(in.AvailRAMMB*10/100, 512), 128)
	return maintWorkMemMB, 2
}

// buildOSM2PGSQLPGOptions prepends Skadia's computed defaults before any
// operator-supplied PGOPTIONS so operator flags win (PostgreSQL parses -c
// options left-to-right) and a trailing backslash in existing cannot escape
// the separator before Skadia's flags.
func buildOSM2PGSQLPGOptions(existing string, maintWorkMemMB int64, maxParallelMaintWorkers int) string {
	tuning := fmt.Sprintf("-c maintenance_work_mem=%dMB -c max_parallel_maintenance_workers=%d",
		maintWorkMemMB, maxParallelMaintWorkers)
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return tuning
	}
	return tuning + " " + existing
}

func getEnvVar(env []string, key string) string {
	prefix := key + "="
	for _, kv := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(kv, prefix); ok {
			return value
		}
	}
	return ""
}

// withChildApplicationName gives osm2pgsql's own libpq sessions the
// application_name of the pool's sessions (PGAPPNAME). A server process opens
// its pool with the worker's name, so the task engine attributes these
// sessions to the worker; pools of command-line subcommands set none and
// their child processes stay unnamed.
func (p *Pipeline) withChildApplicationName(env []string) []string {
	if p == nil || p.Pool == nil {
		return env
	}
	name := p.Pool.Config().ConnConfig.RuntimeParams["application_name"]
	if name == "" {
		return env
	}
	return setEnvVar(env, "PGAPPNAME", name)
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// ClearRegionData removes all OSM data associated with a specific region.
// Junction tables (osm_way_regions, osm_route_regions) track ownership — orphaned
// ways/routes (no remaining region) are cleaned up afterward.
func (p *Pipeline) ClearRegionData(ctx context.Context, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear region transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := clearRegionData(ctx, tx, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear region transaction: %w", err)
	}
	return nil
}

func clearRegionData(ctx context.Context, q querier, regionID string) error {
	slog.Info("osm import: clearing region data", "region", regionID)

	// Step 1: Collect osm_ids that will be orphaned (region-exclusive ways/routes).
	// Do this BEFORE deleting junction entries, so we know which IDs to target.
	// A way is region-exclusive if it belongs ONLY to this region (no other region owns it).
	// Using TEMP tables to avoid scanning the entire osm_ways/osm_routes tables later.
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_way_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_way_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_way_ids ON COMMIT DROP AS
		SELECT wr.osm_id FROM osm_way_regions wr
		WHERE wr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_way_regions wr2
			WHERE wr2.osm_id = wr.osm_id AND wr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_way_regions: %w", err)
	}
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_route_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_route_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_route_ids ON COMMIT DROP AS
		SELECT rr.osm_id FROM osm_route_regions rr
		WHERE rr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_route_regions rr2
			WHERE rr2.osm_id = rr.osm_id AND rr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_route_regions: %w", err)
	}

	// Step 2: Delete route_way_members for orphaned routes AND orphaned ways.
	// Must happen BEFORE deleting the routes/ways themselves, using the collected IDs.
	// Two targeted deletes using pre-collected temp tables — no full table scan.
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.route_osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.way_osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}

	// Step 3: Junction-Tables: Region-Ownership entfernen
	for _, jt := range []string{"osm_way_regions", "osm_route_regions"} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE region_id = $1", jt), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", jt, err)
		}
	}

	// Step 4: Delete orphaned ways/routes using the pre-collected IDs (not full table scan).
	if _, err := q.Exec(ctx, `DELETE FROM osm_ways w WHERE w.osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_ways: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_routes r WHERE r.osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_routes: %w", err)
	}

	// Step 5: Alle Tabellen mit source_region
	for _, table := range []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE source_region = $1", table), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}

	// Temp tables are dropped on commit (ON COMMIT DROP).
	slog.Info("osm import: region data cleared", "region", regionID)
	return nil
}

// ImportRegionFromStaging copies data from the staging schema into public tables.
// [C1] Column names are read dynamically from information_schema.columns (intersection
// of staging and public schema columns). Hardcoded column lists are forbidden.
// osm_ways/osm_routes: INSERT + junction table registration.
// All others: INSERT with source_region.
func (p *Pipeline) ImportRegionFromStaging(ctx context.Context, stagingSchema, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin staging import transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := importRegionFromStaging(ctx, tx, stagingSchema, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit staging import transaction: %w", err)
	}
	return nil
}

func importRegionFromStaging(ctx context.Context, q querier, stagingSchema, regionID string) error {
	slog.Info("osm import: importing from staging", "region", regionID, "schema", stagingSchema)

	// [I5] Validate staging schema name
	if !validSchemaRe.MatchString(stagingSchema) {
		return fmt.Errorf("invalid staging schema name: %q", stagingSchema)
	}

	// getStagingColumns returns the intersection of columns in both staging and public schemas.
	// Sequence-backed (nextval) and identity columns on public (e.g. public.osm_pois.id,
	// public.osm_ways.way_id) are always excluded so PostgreSQL generates fresh PK/sequence values
	// instead of copying non-unique osm2pgsql staging IDs (e.g. osm_pois type='any' node/way IDs).
	// excludeCols provides explicit defense-in-depth exclusions (e.g. way_id on osm_ways).
	getStagingColumns := func(table string, excludeCols ...string) ([]string, error) {
		rows, err := q.Query(ctx, `
			SELECT s.column_name
			FROM information_schema.columns s
			JOIN information_schema.columns p
			  ON p.table_schema = 'public' AND p.table_name = s.table_name AND p.column_name = s.column_name
			WHERE s.table_schema = $1 AND s.table_name = $2
			  AND ($3::text[] IS NULL OR s.column_name != ALL($3))
			  AND COALESCE(p.column_default, '') NOT LIKE 'nextval(%'
			  AND p.is_identity = 'NO'
			ORDER BY s.ordinal_position`, stagingSchema, table, excludeCols)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var cols []string
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				return nil, err
			}
			cols = append(cols, col)
		}
		return cols, rows.Err()
	}

	// === osm_ways: dynamic columns, ON CONFLICT to enforce unique osm_id ===
	// Migration 000195 added a UNIQUE constraint on osm_id. Border ways from
	// multi-region imports are resolved by keeping the latest import (DO UPDATE).
	// DISTINCT ON (osm_id) ... ORDER BY osm_id, ctid DESC collapses any
	// intra-staging Lua duplicates (e.g. highway+ferry on the same osm_id)
	// before ON CONFLICT DO UPDATE so PostgreSQL never raises SQLSTATE 21000.
	wayCols, err := getStagingColumns("osm_ways", "way_id")
	if err != nil {
		return fmt.Errorf("get way columns: %w", err)
	}
	if len(wayCols) > 0 {
		colList := strings.Join(wayCols, ", ")

		// Build ON CONFLICT update set: all columns except osm_id (conflict key).
		var updateParts []string
		for _, col := range wayCols {
			if col != "osm_id" {
				updateParts = append(updateParts, col+" = EXCLUDED."+col)
			}
		}
		updateParts = append(updateParts, "length_m = EXCLUDED.length_m")
		onConflict := strings.Join(updateParts, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_ways (%s, length_m)
			SELECT DISTINCT ON (osm_id) %s, ST_Length(geom::geography)
			FROM %s.osm_ways
			ORDER BY osm_id, ctid DESC
			ON CONFLICT (osm_id) DO UPDATE SET %s
		`, colList, colList, stagingSchema, onConflict))
		if err != nil {
			return fmt.Errorf("import osm_ways: %w", err)
		}

		// Junction-Table: Region-Ownership registrieren
		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_way_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_ways
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_way_regions: %w", err)
		}
	}

	// === osm_routes: dynamic columns, NO ON CONFLICT ===
	routeCols, err := getStagingColumns("osm_routes")
	if err != nil {
		return fmt.Errorf("get route columns: %w", err)
	}
	if len(routeCols) > 0 {
		routeColList := strings.Join(routeCols, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_routes (%s) SELECT %s FROM %s.osm_routes
		`, routeColList, routeColList, stagingSchema))
		if err != nil {
			return fmt.Errorf("import osm_routes: %w", err)
		}

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_routes
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_route_regions: %w", err)
		}
	}

	// [C2] osm_route_way_members: clean stale memberships for this region's routes,
	// then re-insert current memberships from staging.
	// Routes were just cleared and re-inserted above, so staging contains the authoritative set.
	routeMemberCols, err := getStagingColumns("osm_route_way_members")
	if err != nil {
		return fmt.Errorf("get osm_route_way_members columns: %w", err)
	}
	if len(routeMemberCols) > 0 {
		var deleteSQL string
		if len(routeCols) > 0 {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT osm_id FROM %s.osm_routes
					UNION
					SELECT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema, stagingSchema)
		} else {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT DISTINCT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema)
		}
		if _, err := q.Exec(ctx, deleteSQL); err != nil {
			return fmt.Errorf("clear osm_route_way_members: %w", err)
		}

		// Plain INSERT with DISTINCT — the C2-DELETE above already removed all
		// memberships for routes in this staging set, so no cross-region dedup needed.
		// DISTINCT guards against staging-internal duplicates (osm2pgsql can produce
		// duplicate relation members for forward+backward traversal of the same way).
		// DO NOT use ON CONFLICT — there is no unique constraint (by design: border
		// regions with different data dates produce legitimate duplicate tuples that
		// are resolved by "newest import wins" via the C2-DELETE-then-INSERT pattern).
		// DO NOT use WHERE NOT EXISTS — causes sequential scans on 50M+ row table (9h hang).
		rmColList := strings.Join(routeMemberCols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_way_members (%s)
			SELECT DISTINCT %s FROM %s.osm_route_way_members
		`, rmColList, rmColList, stagingSchema)); err != nil {
			return fmt.Errorf("import osm_route_way_members: %w", err)
		}
	}

	// === All other tables: dynamic columns + source_region ===
	otherTables := []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	}
	for _, table := range otherTables {
		cols, err := getStagingColumns(table)
		if err != nil {
			return fmt.Errorf("get %s columns: %w", table, err)
		}
		if len(cols) == 0 {
			continue
		}
		cl := strings.Join(cols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(
			"INSERT INTO public.%s (%s, source_region) SELECT %s, $1 FROM %s.%s",
			table, cl, cl, stagingSchema, table), regionID); err != nil {
			return fmt.Errorf("import %s: %w", table, err)
		}
	}

	slog.Info("osm import: staging import complete", "region", regionID)
	return nil
}

// RunPerRegion imports a single region via staging schema. This is the preferred
// import method — it supports per-region add/remove/update without affecting other regions.
//
// Concurrency: An advisory lock prevents concurrent imports of the SAME region.
// Parallel imports of DIFFERENT regions are allowed but may experience row-level
// lock waits on border ways (shared osm_ids). For sequential behavior, callers
// should serialize region imports (the geodata job slot does).
//
// Flow:
//  1. Download PBF (with cache)
//  2. osmium tags-filter
//  3. Mark region as 'importing'
//  4. Clear old region data
//  5. Create staging schema + osm2pgsql --create --schema=staging
//  6. Import staging -> public
//  7. Drop staging schema
//  8. ANALYZE affected tables
//  9. Update osm_import_regions with replication info
func (p *Pipeline) RunPerRegion(ctx context.Context, reg Region, config PipelineConfig,
	reporter ProgressReporter) bool {

	regionID := reg.ID

	// Acquire advisory lock to prevent concurrent imports of the same region.
	// Uses FNV-1a hash of regionID for a stable int64 lock key.
	// IMPORTANT: The lock connection must be pinned (Acquire) because advisory locks
	// are session-level — if we used Pool.QueryRow, pgx would return the connection
	// to the pool immediately and the lock would be held on an arbitrary connection.
	lockKey := regionImportLockKey(regionID)

	lockConn, err := p.Pool.Acquire(ctx)
	if err != nil {
		reportPipelineFailure(reporter, "osm.import.lock_connection_unavailable", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lock-Connection nicht verfügbar: "+err.Error())
		return false
	}
	defer lockConn.Release()

	var acquired bool
	if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&acquired); err != nil {
		slog.Error("osm import: advisory lock query failed", "region", regionID, "error", err)
		reportPipelineFailure(reporter, "osm.import.advisory_lock_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Advisory Lock fehlgeschlagen: "+err.Error())
		return false
	}
	if !acquired {
		slog.Warn("osm import: region already being imported", "region", regionID)
		reportPipelineFailure(reporter, "osm.import.region_already_running", map[string]any{
			"region_id": regionID,
		}, "Region wird bereits importiert")
		return false
	}
	defer func() {
		if _, err := lockConn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", lockKey); err != nil {
			slog.Warn("osm import: advisory unlock failed", "region", regionID, "error", err)
		}
	}()

	if err := os.MkdirAll(p.DataDir, 0755); err != nil {
		slog.Error("osm import: failed to create data dir", "error", err)
		reportPipelineFailure(reporter, "osm.import.data_dir_create_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Datenverzeichnis konnte nicht erstellt werden: "+err.Error())
		return false
	}

	// Lua-Script in Temp-Datei schreiben
	luaTmp, err := os.CreateTemp("", "skadia-osm-*.lua")
	if err != nil {
		slog.Error("osm import: failed to write lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	defer os.Remove(luaTmp.Name())
	if _, err := luaTmp.Write(LuaScript); err != nil {
		slog.Error("osm import: failed to write lua content", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	if err := luaTmp.Close(); err != nil {
		slog.Error("osm import: failed to close lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}

	// === Phase 1: Download PBF ===
	reporter.SetPhase("download")
	reporter.SetProgress(0)

	pbfPath := filepath.Join(p.DataDir, reg.ID+"-latest.osm.pbf")
	if config.SourcePath != "" {
		pbfPath = config.SourcePath
	}
	const maxPBFAge = 7 * 24 * time.Hour

	skipDownload := false
	if config.LocalPBFOnly {
		if _, statErr := os.Stat(pbfPath); statErr != nil {
			slog.Error("osm import: source file missing", "region", reg.ID, "path", pbfPath, "error", statErr)
			reportPipelineFailure(reporter, CodeSourceMissing, map[string]any{
				"region_id": reg.ID,
				"file":      filepath.Base(pbfPath),
			}, fmt.Sprintf("Quelldatei fehlt: %s", filepath.Base(pbfPath)))
			return false
		}
		skipDownload = true
	} else if info, statErr := os.Stat(pbfPath); statErr == nil {
		age := time.Since(info.ModTime())
		if age < maxPBFAge {
			slog.Info("osm import: reusing existing PBF",
				"region", reg.ID, "age", age.Round(time.Hour), "size", info.Size())
			skipDownload = true
		}
	}

	if !skipDownload {
		// Disk-Space-Check: mindestens 8x PBF-Größe frei
		var stat syscall.Statfs_t
		if sysErr := syscall.Statfs(p.DataDir, &stat); sysErr == nil && !config.SkipDiskCheck {
			freeBytes := stat.Bavail * uint64(stat.Bsize)
			requiredBytes := uint64(reg.SizeMB) * 1024 * 1024 * 8
			if freeBytes < requiredBytes {
				slog.Error("osm import: insufficient disk space",
					"free_mb", freeBytes/1024/1024,
					"required_mb", requiredBytes/1024/1024,
					"region", reg.ID)
				freeMB := freeBytes / 1024 / 1024
				requiredMB := requiredBytes / 1024 / 1024
				reportPipelineFailure(reporter, "osm.import.insufficient_disk_space", map[string]any{
					"free_mb":     freeMB,
					"required_mb": requiredMB,
					"region_id":   reg.ID,
				}, fmt.Sprintf("Zu wenig Speicherplatz: %d MB frei, ~%d MB benötigt", freeMB, requiredMB))
				return false
			}
		}

		slog.Info("osm import: downloading", "region", reg.ID, "url", reg.URL)
		if err := downloadWithProgress(ctx, reg.URL, pbfPath, func(downloaded, total int64) {
			if total > 0 {
				reporter.SetProgress(downloaded)
			}
		}); err != nil {
			slog.Error("osm import: download failed", "region", reg.ID, "error", err)
			reportPipelineFailure(reporter, "osm.import.download_failed", map[string]any{
				"region_id": reg.ID,
				"label":     reg.Label,
				"error":     err.Error(),
			}, fmt.Sprintf("Download fehlgeschlagen (%s): %s", reg.Label, err.Error()))
			return false
		}
	}

	// === Phase 1.5: osmium tags-filter ===
	filteredPBF, osmErr := OsmiumPreprocess(ctx, p.DataDir, []string{pbfPath}, reporter)
	if osmErr != nil {
		slog.Error("osm import: osmium preprocessing failed", "error", osmErr)
		reportPipelineFailure(reporter, "osm.import.osmium_preprocess_failed", map[string]any{
			"region_id": regionID,
			"error":     osmErr.Error(),
		}, "osmium Preprocessing fehlgeschlagen: "+osmErr.Error())
		return false
	}
	importPBF := pbfPath
	if filteredPBF != "" {
		importPBF = filteredPBF
		defer CleanupMergedPBF(p.DataDir)
	}

	// Mark region as 'importing' (crash recovery: next start detects incomplete imports)
	_, _ = p.Pool.Exec(ctx, `
		INSERT INTO osm_import_regions (region_id, label, continent, categories, status)
		VALUES ($1, $2, $3, $4, 'importing')
		ON CONFLICT (region_id) DO UPDATE SET status = 'importing', imported_at = now()`,
		reg.ID, reg.Label, reg.Continent, config.Categories)

	// === Phase 2: Create staging schema + osm2pgsql import ===
	// NOTE: ClearRegionData is deferred to Phase 4 (atomic clear+merge in a single transaction)
	// to prevent data loss if the process crashes between clear and merge.
	// [C3] Unique schema name per region prevents race conditions
	stagingSchema, schemaErr := StagingSchema(regionID)
	// [I5] Validate schema name
	if schemaErr != nil {
		reportPipelineFailure(reporter, "osm.import.invalid_staging_schema", map[string]any{
			"region_id":      regionID,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("Ungültiger Staging-Schema-Name: %q", stagingSchema))
		return false
	}

	reporter.SetPhase("import")
	reporter.SetProgress(0)

	if _, err := p.Pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+stagingSchema); err != nil {
		reportPipelineFailure(reporter, "osm.import.staging_schema_create_failed", map[string]any{
			"region_id":      regionID,
			"staging_schema": stagingSchema,
			"error":          err.Error(),
		}, "Staging-Schema konnte nicht erstellt werden: "+err.Error())
		return false
	}
	defer func() {
		_, _ = p.Pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+stagingSchema+" CASCADE")
	}()

	// Env-Vars für Lua-Script
	envVars := os.Environ()
	for _, cat := range config.Categories {
		if envVarList, ok := categoryEnvVars[cat]; ok {
			for _, envVar := range envVarList {
				envVars = append(envVars, envVar+"=1")
			}
		}
	}

	envVars = p.withChildApplicationName(envVars)

	// PostgreSQL import tuning passed to osm2pgsql via PGOPTIONS (applies to
	// osm2pgsql's own libpq sessions without pinning an unused pgx pool connection).
	if shouldInjectPGOptions(p.DBURL) {
		maintWorkMemMB, maxParallelMaintWorkers := resolveOSMImportPGTuning(ctx, p.Pool)
		pgOptions := buildOSM2PGSQLPGOptions(getEnvVar(envVars, "PGOPTIONS"), maintWorkMemMB, maxParallelMaintWorkers)
		envVars = setEnvVar(envVars, "PGOPTIONS", pgOptions)
		slog.Info("osm import: PGOPTIONS configured for osm2pgsql",
			"region", regionID,
			"maintenance_work_mem_mb", maintWorkMemMB,
			"max_parallel_maintenance_workers", maxParallelMaintWorkers)
	}

	// Dynamic cache
	var pbfBytes int64
	if info, err := os.Stat(importPBF); err == nil {
		pbfBytes = info.Size()
	}
	cacheMB := computeCacheMB(pbfBytes)

	args := []string{
		"--database", p.DBURL,
		"--output=flex",
		"--style", luaTmp.Name(),
		"--schema=" + stagingSchema,
		"--middle-schema=" + stagingSchema,
		"--slim", "--drop",
	}

	// A flat-nodes file left by a killed import is removed whichever cache
	// mode this import uses; the file is as large as the node id range.
	flatNodesPath := filepath.Join(p.DataDir, "flat-nodes.bin")
	if err := os.Remove(flatNodesPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("osm import: removing a stale flat-nodes file failed", "path", flatNodesPath, "error", err)
	}
	if cacheMB > 0 {
		args = append(args, "--cache", strconv.Itoa(cacheMB))
	} else {
		args = append(args, "--flat-nodes", flatNodesPath, "--cache", "0")
	}

	args = append(args, importPBF)

	cmd := extproc.Command(ctx, "osm2pgsql", args...)
	cmd.Env = envVars

	stderr, _ := cmd.StderrPipe()
	importStart := time.Now()
	if err := cmd.Start(); err != nil {
		slog.Error("osm import: osm2pgsql start failed", "error", err)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "osm2pgsql konnte nicht gestartet werden: "+err.Error())
		return false
	}

	var lastLines []string
	var lastLinesMu sync.Mutex

	go func() {
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			slog.Info("osm2pgsql", "line", line)

			lastLinesMu.Lock()
			lastLines = append(lastLines, line)
			if len(lastLines) > 5 {
				lastLines = lastLines[len(lastLines)-5:]
			}
			lastLinesMu.Unlock()

			if m := osmProgressNodeRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
			if m := osmProgressWayRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
		}
		if err := scanner.Err(); err != nil {
			slog.Warn("osm2pgsql: scanner error, draining stderr", "error", err)
		}
		if _, err := io.Copy(io.Discard, stderr); err != nil {
			slog.Warn("osm2pgsql: draining stderr failed", "error", err)
		}
	}()

	if err := cmd.Wait(); err != nil {
		lastLinesMu.Lock()
		errDetail := strings.Join(lastLines, "\n")
		lastLinesMu.Unlock()
		slog.Error("osm import: osm2pgsql failed", "error", err, "last_output", errDetail)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_failed", map[string]any{
			"region_id":      regionID,
			"error":          err.Error(),
			"last_output":    errDetail,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("osm2pgsql fehlgeschlagen: %s\n%s", err.Error(), errDetail))
		return false
	}
	slog.Info("osm import: osm2pgsql completed", "region", regionID,
		"duration", time.Since(importStart).Round(time.Second))

	// flat-nodes aufräumen
	os.Remove(flatNodesPath)

	// [I1] Schema-Restore auf Staging ENTFÄLLT:
	// Enrichment-Spalten existieren bereits in public.osm_ways (Migration).
	// ImportRegionFromStaging kopiert nur Lua-definierte Spalten.

	// === Phase 3: Atomic Clear + Merge — with auto-repair on corruption ===
	reporter.SetPhase("merge")
	reporter.SetProgress(0)

	// The source file's size and replication fields are read once, before the
	// merge transaction opens: the header is the file's first block, so this
	// is cheap, and nothing slow runs while the transaction holds its locks.
	var pbfSize int64
	if pbfInfo, err := os.Stat(pbfPath); err == nil {
		pbfSize = pbfInfo.Size()
	}
	var replURLArg *string
	var replSeqArg *int
	var dataDate *time.Time
	if hdr, err := ReadPBFHeader(pbfPath); err != nil {
		slog.Warn("osm import: source header unreadable, replication fields not updated",
			"region", regionID, "error", err)
	} else {
		if hdr.ReplicationURL != "" {
			replURLArg = &hdr.ReplicationURL
		}
		if hdr.Sequence != 0 {
			replSeqArg = &hdr.Sequence
		}
		if !hdr.Timestamp.IsZero() {
			dataDate = &hdr.Timestamp
		}
	}

	// attemptMerge runs clearRegionData + importRegionFromStaging in one TX.
	attemptMerge := func() error {
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin transaction: %w", err)
		}
		defer tx.Rollback(context.Background())

		if err := clearRegionData(ctx, tx, regionID); err != nil {
			return err
		}
		if err := importRegionFromStaging(ctx, tx, stagingSchema, regionID); err != nil {
			return err
		}

		// Update osm_import_regions INSIDE the transaction
		durationS := int(time.Since(importStart).Seconds())
		if _, err := tx.Exec(ctx, `
			UPDATE osm_import_regions SET
				status = 'imported', imported_at = now(),
				pbf_size_bytes = $2, pbf_path = $3,
				categories = $4, import_duration_s = $5,
				replication_url = COALESCE($6, replication_url),
				last_sequence_number = COALESCE($7, last_sequence_number),
				data_date = COALESCE($8, now())
			WHERE region_id = $1`,
			regionID, pbfSize, pbfPath, config.Categories, durationS,
			replURLArg, replSeqArg, dataDate); err != nil {
			return fmt.Errorf("status update: %w", err)
		}

		return tx.Commit(ctx)
	}

	const maxMergeAttempts = 2
	var mergeErr error
	for attempt := range maxMergeAttempts {
		mergeErr = attemptMerge()
		if mergeErr == nil {
			break
		}

		if !isCorruptionError(mergeErr) {
			break
		}

		if attempt == maxMergeAttempts-1 {
			break
		}

		schema, table := identifyCorruptedRelation(ctx, p.Pool, mergeErr)
		if table == "" {
			slog.Error("osm import: corruption detected but cannot identify the table, not repaired",
				"region", regionID, "error", mergeErr)
			break
		}
		// Only public tables are repaired. A corrupted staging table (or
		// any other schema) is never mistaken for the public table of the
		// same name; the staging schema is rebuilt by the next import.
		if schema != "public" {
			slog.Error("osm import: corrupted table outside the public schema, not repaired",
				"schema", schema, "table", table, "region", regionID)
			break
		}

		slog.Warn("osm import: corruption detected, attempting auto-repair",
			"table", table, "region", regionID, "attempt", attempt+1)
		before, after, repairErr := repairCorruptedTable(ctx, p.Pool, table)
		if repairErr != nil {
			slog.Error("osm import: auto-repair failed",
				"table", table, "error", repairErr)
			break
		}
		slog.Warn("osm import: table repaired, retrying merge",
			"table", table, "rows_before", before, "rows_after", after,
			"rows_lost", before-after, "region", regionID)
	}

	if mergeErr != nil {
		msg := "Merge fehlgeschlagen: " + mergeErr.Error()
		if isCorruptionError(mergeErr) {
			schema, table := identifyCorruptedRelation(ctx, p.Pool, mergeErr)
			if table == "" {
				table = "(unbekannt)"
			} else {
				table = schema + "." + table
			}
			msg = fmt.Sprintf(
				"Datenbank-Korruption in Tabelle %s (Region: %s). "+
					"Auto-Repair fehlgeschlagen oder Retry gescheitert. "+
					"Manuelle Reparatur nötig. Detail: %s",
				table, regionID, mergeErr.Error())
		}
		slog.Error("osm import: merge failed", "region", regionID, "error", mergeErr)
		reportPipelineFailure(reporter, "osm.import.merge_failed", map[string]any{
			"region_id": regionID,
			"error":     mergeErr.Error(),
		}, msg)
		return false
	}

	durationS := int(time.Since(importStart).Seconds())

	// === Phase 5: ANALYZE affected tables ===
	// [I4] Without ANALYZE the query planner uses stale statistics -> bad query plans
	reporter.SetPhase("analyze")
	reporter.SetProgress(0)
	analyzeTables := []string{
		"osm_ways", "osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
		"osm_routes", "osm_way_regions", "osm_route_regions", "osm_route_way_members",
	}
	for i, table := range analyzeTables {
		if _, err := p.Pool.Exec(ctx, "ANALYZE "+table); err != nil {
			slog.Warn("osm import: analyze failed", "table", table, "error", err)
		}
		reporter.SetProgress(int64(i + 1))
	}

	// === Phase 5.5: Validate polygon geometries (einmalig, statt bei jedem Enrichment-Join) ===
	slog.Info("osm import: validating polygon geometries")
	for _, table := range []string{"osm_forests", "osm_boundaries", "osm_landuse", "osm_waters", "osm_wetlands", "osm_glaciers", "osm_piste_areas"} {
		_, err := p.Pool.Exec(ctx, fmt.Sprintf(
			"UPDATE %s SET geom = ST_MakeValid(geom) WHERE NOT ST_IsValid(geom) AND source_region = $1", table), regionID)
		if err != nil {
			slog.Warn("osm import: ST_MakeValid failed (non-fatal)", "table", table, "error", err)
		}
	}

	// The merge and the geometry validation rewrote osm_boundaries rows of
	// this region; index them (only rows without a current index row).
	p.refreshCountryBoundaryIndex(ctx, regionID)

	// NOTE: reporter.Complete() is NOT called here — the caller manages job completion
	// because multiple regions share one reporter in sequential mode.
	slog.Info("osm import: per-region import completed", "region", regionID,
		"duration_s", durationS)
	return true
}

// isCorruptionError returns true if the error indicates PostgreSQL data corruption
// (SQLSTATE class XX — Internal Error, e.g. XX001 "data_corrupted").
func isCorruptionError(err error) bool {
	if err == nil {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pgErr.Code, "XX")
	}
	return false
}

// corruptedRelationFileRe matches the data file a PostgreSQL corruption
// error names ("invalid page in block 7 of relation base/16384/24576").
var corruptedRelationFileRe = regexp.MustCompile(`relation (?:base/\d+|pg_tblspc/(\d+)/[^/\s]+/\d+)/(\d+)`)

// relationFile is a data file named by a corruption error: the filenode in
// a tablespace (0 is the database's default tablespace).
type relationFile struct{ tablespace, filenode uint32 }

// extractCorruptedRelation reads from a corruption error what it can about
// the corrupted table without asking the database: the schema and table of
// the error fields, else the filenode of the named data file, else the
// table of a clearRegionData step ("clear <table>: ..."), which only touches
// public tables. Steps of importRegionFromStaging ("import <table>: ...")
// read the staging table and write the public one, so they do not identify
// the corrupted table.
func extractCorruptedRelation(err error) (schema, table string, file relationFile) {
	if err == nil {
		return "", "", file
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.TableName != "" && pgErr.SchemaName != "" {
		return pgErr.SchemaName, pgErr.TableName, file
	}
	msg := err.Error()
	if m := corruptedRelationFileRe.FindStringSubmatch(msg); m != nil {
		n, convErr := strconv.ParseUint(m[2], 10, 32)
		var tbs uint64
		if m[1] != "" && convErr == nil {
			tbs, convErr = strconv.ParseUint(m[1], 10, 32)
		}
		if convErr == nil {
			return "", "", relationFile{tablespace: uint32(tbs), filenode: uint32(n)}
		}
	}
	if rest, ok := strings.CutPrefix(msg, "clear "); ok {
		if idx := strings.Index(rest, ":"); idx > 0 && validSchemaRe.MatchString(rest[:idx]) {
			return "public", rest[:idx], file
		}
	}
	return "", "", file
}

// identifyCorruptedRelation returns the schema and table a corruption error
// is about, or empty strings when it cannot tell. A data file is resolved
// through the catalog; a corrupted index stands for its table.
func identifyCorruptedRelation(ctx context.Context, pool *pgxpool.Pool, err error) (schema, table string) {
	schema, table, file := extractCorruptedRelation(err)
	if file.filenode == 0 {
		return schema, table
	}
	if qErr := pool.QueryRow(ctx, `
		SELECT n.nspname, t.relname
		FROM pg_class c
		LEFT JOIN pg_index i ON i.indexrelid = c.oid
		JOIN pg_class t ON t.oid = COALESCE(i.indrelid, c.oid)
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE c.oid = pg_filenode_relation($1::oid, $2::oid)`, file.tablespace, file.filenode).Scan(&schema, &table); qErr != nil {
		slog.Warn("osm import: corrupted data file not resolved", "tablespace", file.tablespace, "filenode", file.filenode, "error", qErr)
		return "", ""
	}
	return schema, table
}
