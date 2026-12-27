package osm

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

// osm2pgsql 2.x progress pattern: "Processing: Node(12345k 1500.0/s) Way(0k 0.00/s) Relation(0 0.00/s)"
var osmProgressNodeRe = regexp.MustCompile(`Node\((\d+)k`)
var osmProgressWayRe = regexp.MustCompile(`Way\((\d+)k`)

// Environment variables for the Lua script (one category can set several flags).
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

// runStagingImport runs the import subprocess and returns its original start time.
// The caller owns the staging schema and source/Lua file lifetimes.
func (p *Pipeline) runStagingImport(ctx context.Context, regionID string, config PipelineConfig,
	stagingSchema, importPBF, luaPath string, reporter ProgressReporter) (time.Time, bool) {
	plan := p.importSettings(ctx, importPBF)
	return p.runStagingPlan(ctx, regionID, config, stagingSchema, importPBF, luaPath, plan, reporter)
}

func (p *Pipeline) runStagingPlan(ctx context.Context, regionID string, config PipelineConfig,
	stagingSchema, importPBF, luaPath string, plan importMemory, reporter ProgressReporter) (time.Time, bool) {
	start := time.Now()
	if config.MemoryInterrupted {
		plan.useDatabase(ReadInterrupted)
	} else if plan.dataLimit > 0 && !canLimitData() {
		slog.Warn("osm import: data limit unavailable, using database storage")
		plan.useDatabase(ReadLimitUnavailable)
	}
	for {
		slog.Info("osm import: starting osm2pgsql", "region", regionID,
			"data_limit_bytes", plan.dataLimit, "slim_cache_mb", plan.cacheMB)
		env := p.importEnvironment(config, plan.pg)
		result, recordErr := p.recordedAttempt(ctx, config, stagingSchema, importPBF, luaPath, env, plan, reporter)
		if recordErr != nil {
			reportPipelineFailure(reporter, "osm.import.failed", nil, recordErr.Error())
			return start, false
		}
		if result.err == nil && ctx.Err() == nil {
			slog.Info("osm import: osm2pgsql completed", "region", regionID, "duration", time.Since(start).Round(time.Second))
			return start, true
		}
		if ctx.Err() != nil {
			result.err = context.Cause(ctx)
		} else if plan.dataLimit > 0 && result.retryable() {
			slog.Warn("osm import: retrying with database storage", "region", regionID,
				"data_limit", plan.dataLimit, "error", result.err, "last_output", result.tail())
			if !p.prepareStaging(ctx, regionID, stagingSchema, reporter) {
				return start, false
			}
			reporter.SetProgress(0)
			plan = p.importSettings(ctx, importPBF)
			plan.useDatabase(result.retryReason())
			continue
		}
		result.reportFailure(regionID, stagingSchema, reporter)
		return start, false
	}
}

func (result importResult) retryReason() string {
	if result.limitFailed {
		return ReadLimitUnavailable
	}
	if result.memoryFailure {
		return ReadMemoryRetry
	}
	return ReadProcessRetry
}

func (plan *importMemory) useDatabase(reason string) {
	plan.dataLimit = 0
	plan.read = ImportRead{Reason: reason}
}

// Persist the decision before launch and close the memory window as soon
// as Wait returns, even if a progress update is still in flight.
func (p *Pipeline) recordedAttempt(ctx context.Context, config PipelineConfig, schema, file, lua string,
	env []string, plan importMemory, reporter PhaseReporter) (importResult, error) {
	var recordErr error
	var ended func()
	if config.RecordRead != nil {
		if err := config.RecordRead(plan.read, plan.dataLimit > 0); err != nil {
			return importResult{}, err
		}
		if plan.dataLimit > 0 {
			ended = func() { recordErr = config.RecordRead(plan.read, false) }
		}
	}
	result := p.importAttempt(ctx, schema, file, lua, env, plan, reporter, ended)
	return result, recordErr
}

// prlimit applies both limits before exec. A kernel configured to ignore
// RLIMIT_DATA would still report the requested values in /proc/self/limits.
func canLimitData() bool {
	ignored, err := os.ReadFile("/sys/module/kernel/parameters/ignore_rlimit_data")
	if err != nil || strings.TrimSpace(string(ignored)) != "N" {
		return false
	}
	_, err = exec.LookPath("prlimit")
	return err == nil
}

func (p *Pipeline) importEnvironment(config PipelineConfig, pg pgTuningInput) []string {
	// Environment variables for the Lua script.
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
		maintWorkMemMB, maxParallelMaintWorkers := computeOSMImportPGTuning(pg)
		pgOptions := buildOSM2PGSQLPGOptions(getEnvVar(envVars, "PGOPTIONS"), maintWorkMemMB, maxParallelMaintWorkers)
		envVars = setEnvVar(envVars, "PGOPTIONS", pgOptions)
		slog.Info("osm import: PGOPTIONS configured for osm2pgsql",
			"maintenance_work_mem_mb", maintWorkMemMB,
			"max_parallel_maintenance_workers", maxParallelMaintWorkers)
	}

	return envVars
}

func (p *Pipeline) importAttempt(ctx context.Context, stagingSchema, importPBF, luaPath string,
	envVars []string, plan importMemory, reporter PhaseReporter, ended func()) importResult {
	var flatNodesPath string
	if plan.dataLimit == 0 && plan.cacheMB == 0 {
		// Each invocation owns its scratch, even when regions share DataDir.
		// Clean it after Wait on all normal returns, including failed imports.
		// A hard-killed API may leave its directory behind; other jobs must not
		// guess whether it is stale and delete files they do not own.
		flatDir, err := os.MkdirTemp(p.DataDir, ".osm-import-*")
		if err != nil {
			return importResult{err: err, startFailed: true}
		}
		defer func() {
			// After a pipe deadline a surviving descendant can still hold an
			// unlinked file open; its disk space is released when it closes it.
			if err := os.RemoveAll(flatDir); err != nil {
				slog.Warn("osm import: removing flat-node workspace failed", "path", flatDir, "error", err)
			}
		}()
		flatNodesPath = filepath.Join(flatDir, "flat-nodes.bin")
	}
	args := osm2pgsqlArgs(p.DBURL, luaPath, stagingSchema, importPBF, flatNodesPath, plan)
	tool := "osm2pgsql"
	if plan.dataLimit > 0 {
		tool = "prlimit"
		limit := strconv.FormatInt(plan.dataLimit, 10)
		args = append([]string{"--data=" + limit + ":" + limit, "--", "osm2pgsql"}, args...)
	}
	cmd := extproc.Command(ctx, tool, args...)
	cmd.Env = envVars

	return runImporter(cmd, reporter, ended)
}

func runImporter(cmd *extproc.Cmd, reporter PhaseReporter, ended func()) importResult {
	// exec owns the child pipe so WaitDelay still bounds inherited descriptors.
	output, writer := io.Pipe()
	defer output.Close()
	defer writer.Close()
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := cmd.Start(); err != nil {
		if ended != nil {
			ended()
		}
		return importResult{err: err, startFailed: true}
	}

	// Progress persistence can exceed WaitDelay. Keep it off the stderr drain
	// path, coalescing pending updates instead of blocking the child or exec's
	// pipe copier. A single worker preserves order and delivers the final value.
	progress := make(chan int64, 1)
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		for current := range progress {
			reporter.SetProgress(current)
		}
	}()
	reportProgress := func(current int64) {
		select {
		case progress <- current:
		default:
			select {
			case <-progress:
			default: // The worker already took the pending value.
			}
			// The scanner is the only sender, so this slot stays available.
			progress <- current
		}
	}

	var result importResult
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		defer close(progress)
		result.readOutput(output, reportProgress)
	}()
	err := cmd.Wait()
	writer.Close()
	if ended != nil {
		ended()
	}
	<-drained
	<-progressDone // No callback can overwrite a later phase or failure.
	result.err = err
	return result
}

// osm2pgsqlArgs builds the ordered arguments for one staging import.
func osm2pgsqlArgs(dbURL, luaPath, stagingSchema, importPBF, flatNodesPath string, plan importMemory) []string {
	args := []string{
		"--database", dbURL,
		"--output=flex",
		"--style", luaPath,
		"--schema=" + stagingSchema,
	}
	if plan.dataLimit > 0 {
		return append(args, importPBF)
	}
	args = append(args, "--middle-schema="+stagingSchema, "--slim", "--drop")
	if plan.cacheMB > 0 {
		args = append(args, "--cache", strconv.Itoa(plan.cacheMB))
	} else {
		args = append(args, "--flat-nodes", flatNodesPath, "--cache", "0")
	}

	args = append(args, importPBF)

	return args
}
