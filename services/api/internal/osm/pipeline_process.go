package osm

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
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
	var pbfBytes int64
	if info, err := os.Stat(importPBF); err == nil {
		pbfBytes = info.Size()
	}
	return p.runStagingImportWithCache(ctx, regionID, config, stagingSchema, importPBF, luaPath, computeCacheMB(pbfBytes), reporter)
}

// runStagingImportWithCache executes an import with its chosen memory budget.
func (p *Pipeline) runStagingImportWithCache(ctx context.Context, regionID string, config PipelineConfig,
	stagingSchema, importPBF, luaPath string, cacheMB int, reporter ProgressReporter) (time.Time, bool) {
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
		maintWorkMemMB, maxParallelMaintWorkers := resolveOSMImportPGTuning(ctx, p.Pool)
		pgOptions := buildOSM2PGSQLPGOptions(getEnvVar(envVars, "PGOPTIONS"), maintWorkMemMB, maxParallelMaintWorkers)
		envVars = setEnvVar(envVars, "PGOPTIONS", pgOptions)
		slog.Info("osm import: PGOPTIONS configured for osm2pgsql",
			"region", regionID,
			"maintenance_work_mem_mb", maintWorkMemMB,
			"max_parallel_maintenance_workers", maxParallelMaintWorkers)
	}

	importStart := time.Now()
	var flatNodesPath string
	if cacheMB <= 0 {
		// Each invocation owns its scratch, even when regions share DataDir.
		// Clean it after Wait on all normal returns, including failed imports.
		// A hard-killed API may leave its directory behind; other jobs must not
		// guess whether it is stale and delete files they do not own.
		flatDir, err := os.MkdirTemp(p.DataDir, ".osm-import-*")
		if err != nil {
			slog.Error("osm import: creating flat-node workspace failed", "error", err)
			reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
				"region_id": regionID,
				"error":     err.Error(),
			}, "osm2pgsql konnte nicht gestartet werden: "+err.Error())
			return importStart, false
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
	args := osm2pgsqlArgs(p.DBURL, luaPath, stagingSchema, importPBF, flatNodesPath, cacheMB)

	cmd := extproc.Command(ctx, "osm2pgsql", args...)
	cmd.Env = envVars

	// Let exec own the child-side pipe so Wait drains stderr and still applies
	// WaitDelay when a descendant keeps the descriptor open. The scanner owns
	// this in-process pipe until the writer closes after Wait.
	stderr, stderrWriter := io.Pipe()
	defer stderr.Close()
	defer stderrWriter.Close()
	cmd.Stderr = stderrWriter
	if err := cmd.Start(); err != nil {
		slog.Error("osm import: osm2pgsql start failed", "error", err)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "osm2pgsql konnte nicht gestartet werden: "+err.Error())
		return importStart, false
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

	var lastLines []string
	stderrDone := make(chan struct{})

	go func() {
		defer close(stderrDone)
		defer close(progress)
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			slog.Info("osm2pgsql", "line", line)

			lastLines = append(lastLines, line)
			if len(lastLines) > 5 {
				lastLines = lastLines[len(lastLines)-5:]
			}

			if m := osmProgressNodeRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reportProgress(int64(n) * 1000)
				}
			}
			if m := osmProgressWayRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reportProgress(int64(n) * 1000)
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

	err := cmd.Wait()
	stderrWriter.Close()
	<-stderrDone   // Includes the last partial line and diagnostic tail.
	<-progressDone // No callback can overwrite a later phase or failure.
	if err != nil {
		errDetail := strings.Join(lastLines, "\n")
		slog.Error("osm import: osm2pgsql failed", "error", err, "last_output", errDetail)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_failed", map[string]any{
			"region_id":      regionID,
			"error":          err.Error(),
			"last_output":    errDetail,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("osm2pgsql fehlgeschlagen: %s\n%s", err.Error(), errDetail))
		return importStart, false
	}
	slog.Info("osm import: osm2pgsql completed", "region", regionID,
		"duration", time.Since(importStart).Round(time.Second))

	return importStart, true
}

// osm2pgsqlArgs builds the ordered arguments for one staging import.
func osm2pgsqlArgs(dbURL, luaPath, stagingSchema, importPBF, flatNodesPath string, cacheMB int) []string {
	args := []string{
		"--database", dbURL,
		"--output=flex",
		"--style", luaPath,
		"--schema=" + stagingSchema,
		"--middle-schema=" + stagingSchema,
		"--slim", "--drop",
	}

	if cacheMB > 0 {
		args = append(args, "--cache", strconv.Itoa(cacheMB))
	} else {
		args = append(args, "--flat-nodes", flatNodesPath, "--cache", "0")
	}

	args = append(args, importPBF)

	return args
}
