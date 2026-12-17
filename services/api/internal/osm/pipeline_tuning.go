package osm

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// computeCacheMB calculates the optimal osm2pgsql --cache value in MB.
// Reads available RAM from /proc/meminfo (Linux). Returns 0 if RAM is insufficient
// (caller should fall back to --flat-nodes).
// Scales dynamically: uses 40% of available RAM, capped at 2x PBF size.
func computeCacheMB(totalPBFBytes int64) int {
	availMB := availableRAMMB()
	pbfMB := max(totalPBFBytes/(1024*1024), 1)

	// Use the cache with at least 1 GB of available RAM.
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
	// Floor: at least 256 MB.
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
