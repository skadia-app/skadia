package geodata

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// cleanup is step 1 of a run: scratch files of runs that are not running,
// the garbage past its grace, and store objects no row names.
func (r *offlineRun) cleanup(ctx context.Context) {
	r.cleanScratch(ctx)
	r.gc(ctx)
	r.sweepOrphans(ctx)
}

// cleanScratch deletes the temp files of runs that are not running and
// write probe files left for an hour.
func (r *offlineRun) cleanScratch(ctx context.Context) {
	dir := r.b.cfg.ScratchDir
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("geodata: offline map: reading the scratch directory failed", "error", err)
		}
		return
	}
	now := r.b.cfg.Now()
	files := map[string][]string{} // job id -> temp file names
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, ".probe-") {
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > offlineProbeFileAge {
				_ = os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		_, job, ok := offlinemap.ParseTempFileName(name)
		if !ok {
			continue
		}
		if _, ok := files[job]; !ok {
			if _, err := uuid.Parse(job); err == nil {
				ids = append(ids, job)
			}
		}
		files[job] = append(files[job], name)
	}
	if len(files) == 0 {
		return
	}
	running := map[string]bool{}
	if len(ids) > 0 {
		rows, err := r.db.Query(ctx, `
			SELECT id::text FROM background_jobs WHERE id = ANY ($1::uuid[]) AND status = 'running'`, ids)
		if err != nil {
			slog.Warn("geodata: offline map: reading running jobs failed", "error", err)
			return
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err == nil {
				running[id] = true
			}
		}
		rows.Close()
		if rows.Err() != nil {
			slog.Warn("geodata: offline map: reading running jobs failed", "error", rows.Err())
			return
		}
	}
	for job, names := range files {
		if running[job] {
			continue
		}
		for _, name := range names {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("geodata: offline map: deleting a scratch file failed", "file", name, "error", err)
			}
		}
	}
}

// gc deletes the superseded archives past their grace: the store object
// first, then the row.
func (r *offlineRun) gc(ctx context.Context) {
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_garbage
		 WHERE superseded_at < now() - make_interval(secs => $1) ORDER BY superseded_at, key`,
		OfflineGarbageGrace.Seconds())
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the garbage failed", "error", err)
		}
		return
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			keys = append(keys, k)
		}
	}
	rows.Close()
	for _, k := range keys {
		if err := r.b.cfg.Store.Delete(ctx, k); err != nil {
			if ctx.Err() == nil {
				slog.Warn("geodata: offline map: deleting a superseded archive failed", "key", k, "error", err)
			}
			continue
		}
		if _, err := r.db.Exec(ctx, `DELETE FROM geo_offline_garbage WHERE key = $1`, k); err != nil {
			if ctx.Err() == nil {
				slog.Warn("geodata: offline map: deleting a garbage row failed", "key", k, "error", err)
			}
		}
	}
}

// sweepOrphans deletes store objects older than an hour that neither a
// cell nor a garbage row names (a crash or a fenced run between upload and
// commit).
func (r *offlineRun) sweepOrphans(ctx context.Context) {
	cfg := r.b.cfg
	objs, err := cfg.Store.List(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: listing the store failed", "error", err)
		}
		return
	}
	if len(objs) == 0 {
		return
	}
	// Read after the listing: an object listed was published before.
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_cells WHERE key IS NOT NULL
		UNION SELECT key FROM geo_offline_garbage`)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the published keys failed", "error", err)
		}
		return
	}
	known := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			known[k] = true
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return
	}
	cutoff := cfg.Now().Add(-offlineOrphanAge)
	for _, o := range objs {
		if known[o.Key] || !o.ModTime.Before(cutoff) {
			continue
		}
		if err := cfg.Store.Delete(ctx, o.Key); err != nil {
			slog.Warn("geodata: offline map: deleting an orphaned object failed", "key", o.Key, "error", err)
			continue
		}
		slog.Info("geodata: offline map: orphaned object deleted", "key", o.Key)
	}
}

// waitForGarbage waits, when superseded archives inside their grace remain,
// until the youngest expires (at most the grace) and collects again, so no
// superseded archive outlives the run by more than its grace.
func (r *offlineRun) waitForGarbage(ctx context.Context) {
	var left *float64
	if err := r.db.QueryRow(ctx, `
		SELECT EXTRACT(EPOCH FROM max(superseded_at) + make_interval(secs => $1) - now())::float8
		  FROM geo_offline_garbage`, OfflineGarbageGrace.Seconds()).Scan(&left); err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the garbage failed", "error", err)
		}
		return
	}
	if left == nil || *left <= 0 {
		return
	}
	d := min(time.Duration(*left*float64(time.Second))+time.Second, OfflineGarbageGrace)
	r.rep.BeginUnit("garbage", r.unitLimit(0))
	if err := r.b.cfg.Sleep(ctx, d); err != nil {
		return
	}
	r.gc(ctx)
}
