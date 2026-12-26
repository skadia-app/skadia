package osm

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type pgTuningInput struct {
	AvailRAMMB           int64
	PGSharedBuffersBytes int64
	PGMaintWorkMemMB     int64
	PGMaxParallelMaint   int
}

// Read sizes in bytes on the server, including its actual block size.
// A zero shared buffer size marks an unavailable measurement.
func readPGSettings(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) pgTuningInput {
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var in pgTuningInput
	var maintenance int64
	err := q.QueryRow(queryCtx, `SELECT pg_size_bytes(current_setting('shared_buffers')),
		pg_size_bytes(current_setting('maintenance_work_mem')),
		current_setting('max_parallel_maintenance_workers')::integer`).Scan(
		&in.PGSharedBuffersBytes, &maintenance, &in.PGMaxParallelMaint)
	if err != nil {
		slog.Warn("osm import: failed to inspect database memory settings", "error", err)
		return pgTuningInput{}
	}
	in.PGMaintWorkMemMB = maintenance / mib
	return in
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

func computeOSMImportPGTuning(in pgTuningInput) (maintWorkMemMB int64, maxParallelMaintWorkers int) {
	if in.PGSharedBuffersBytes > 0 {
		// osm2pgsql opens up to ~4 concurrent connections during Stage 2 index
		// builds. Bound per-session maintenance_work_mem to shared_buffers/6
		// (capped at 1024MB) so 4 concurrent sessions + shared_buffers stay
		// safely below Postgres's container mem_limit (e.g. 4GB shared_buffers +
		// 4*682MB = 6.7GB < 8GB), while never lowering below PostgreSQL's own
		// configured maintenance_work_mem.
		sharedMB := max(in.PGSharedBuffersBytes/mib, 1)
		pgCap := max(sharedMB/6, 64)
		target := min(min(in.AvailRAMMB*10/100, 1024), pgCap)
		floor := max(in.PGMaintWorkMemMB, 64)
		maintWorkMemMB = max(target, floor)

		// Preserve explicit 0 (operator disabled parallel maintenance workers).
		if in.PGMaxParallelMaint == 0 {
			return maintWorkMemMB, 0
		}
		if sharedMB < 1024 {
			maxParallelMaintWorkers = min(in.PGMaxParallelMaint, 2)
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
