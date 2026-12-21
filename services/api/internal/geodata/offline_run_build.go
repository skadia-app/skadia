package geodata

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// unitLimit returns the time limit of a cell that downloads n bytes: three
// times the estimate at the measured throughput, at least an hour;
// tasks.NoLimit when the limits are switched off.
func (r *offlineRun) unitLimit(n int64) time.Duration {
	if r.b.cfg.Settings.LimitsOff() {
		return tasks.NoLimit
	}
	bps := offlineStartBytesPerSecond
	if v := r.plan.state.BytesPerSecond; v != nil && *v > 0 && !math.IsInf(*v, 0) && !math.IsNaN(*v) {
		bps = *v
	}
	sec := min(3*float64(n)/bps, maxEstimate.Seconds())
	return max(offlineMinUnitLimit, time.Duration(sec*float64(time.Second)))
}

// build cuts the claimed cell from its source, checks the disk, writes,
// verifies and publishes it.
func (r *offlineRun) build(ctx context.Context, w offlineWork, claimed claimedCell) error {
	cfg := r.b.cfg
	label := w.target.String()
	limit := r.unitLimit(0) // the limit unit() began with

	var (
		src *offlinemap.Source
		own offlinemap.Object
		err error
	)
	if w.rule == offlineFromOwn {
		src, own, err = r.ownSource(ctx, claimed)
		if err != nil {
			if ctx.Err() != nil {
				return r.stop(ctx, label, limit)
			}
			// The cell's own archive cannot be read: download instead.
			slog.Warn("geodata: offline map: own archive unreadable, downloading", "cell", label, "error", err)
			w.rule = offlineFromTarget
			if r.upstreamErr != nil {
				return r.release(ctx, label)
			}
		} else {
			defer own.Close()
		}
	}
	if src == nil {
		src, err = r.upstreamSource(ctx, w.rule)
		if err != nil {
			return r.failOrStop(ctx, label, err, true, limit)
		}
	}

	relevance := offlinemap.OverviewRelevance()
	if !w.target.Overview {
		relevance = w.spec.Relevance()
	}
	plan, err := offlinemap.PrepareCell(ctx, src, w.target, relevance)
	if errors.Is(err, offlinemap.ErrNothingToBuild) {
		return r.remove(ctx, label)
	}
	if err != nil {
		return r.failOrStop(ctx, label, r.sourceErr(src, err), src.Upstream(), limit)
	}
	var download int64
	if src.Upstream() {
		download = int64(plan.DownloadBytes)
	}
	if w.budgeted() && r.budget > 0 && r.budgetedBuilt > 0 && r.budgetedDownloaded+download > r.budget {
		if err := r.release(ctx, label); err != nil {
			return err
		}
		return errOfflineBudget
	}
	limit = r.unitLimit(download)
	r.rep.BeginUnit(label, limit) // again, now with the limit of the download (see unit)

	need := tasks.VolumeNeed{Volume: tasks.VolumeOfflineMap, Measured: true}
	if cfg.Store.Kind() == offlinemap.StoreKindLocal {
		grace, err := r.graceBytes(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return r.stop(ctx, label, limit)
			}
			return err
		}
		need.Persistent = int64(plan.FileBytes) + grace
	} else {
		need.Transient = int64(plan.FileBytes)
	}
	if chk := cfg.CheckDisk(ctx, tasks.DiskNeed{Volumes: []tasks.VolumeNeed{need}}); !chk.OK {
		var missing int64
		for _, m := range chk.Missing {
			missing += m.Bytes
		}
		params := map[string]any{"bytes": missing}
		msg := "not enough free space for the cell"
		if len(chk.Errors) > 0 {
			msg = strings.Join(chk.Errors, "; ")
		}
		return r.fail(ctx, label, CodeInsufficientDisk, params, errors.New(msg))
	}

	name, ok := offlinemap.TempFileName(w.target, r.jobID)
	if !ok {
		return fmt.Errorf("offline map: job id %q not usable in a file name", r.jobID)
	}
	if err := os.MkdirAll(cfg.ScratchDir, 0o755); err != nil {
		return r.fail(ctx, label, CodeStoreFailed, nil, err)
	}
	path := filepath.Join(cfg.ScratchDir, name)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return r.fail(ctx, label, CodeStoreFailed, nil, err)
	}
	r.rep.SetTotal(int64(plan.FileBytes))
	r.rep.SetProgress(0)
	readBefore := src.BytesRead()
	started := time.Now()
	res, err := plan.Write(ctx, path, func(done, _ int64) { r.rep.SetProgress(done) })
	if err != nil {
		_ = os.Remove(path)
		return r.failOrStop(ctx, label, r.sourceErr(src, err), src.Upstream(), limit)
	}
	defer func() { _ = os.Remove(path) }() // gone after a publish (local store) or uploaded
	if src.Upstream() {
		r.measure(ctx, src.BytesRead()-readBefore, time.Since(started))
	}
	if w.budgeted() {
		r.budgetedDownloaded += download
		r.budgetedBuilt++
	}
	origin := "upstream"
	if !src.Upstream() {
		origin = "shrink"
	}
	return r.publish(ctx, w, res, origin, claimed.startedAt, limit)
}

// graceBytes returns the size of the superseded archives still inside
// their grace (OfflineGarbageGrace): a local store keeps them on the volume
// beside the new archives until a later collection, so the disk check of a
// cell counts them. An archive that cannot be opened counts nothing.
func (r *offlineRun) graceBytes(ctx context.Context) (int64, error) {
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_garbage WHERE superseded_at >= now() - make_interval(secs => $1)`,
		OfflineGarbageGrace.Seconds())
	if err != nil {
		return 0, fmt.Errorf("read the offline map garbage: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read the offline map garbage: %w", err)
	}
	var n int64
	for _, k := range keys {
		obj, err := r.b.cfg.Store.Open(ctx, k)
		if err != nil {
			if !errors.Is(err, offlinemap.ErrNotFound) && ctx.Err() == nil {
				slog.Warn("geodata: offline map: sizing a superseded archive failed", "key", k, "error", err)
			}
			continue
		}
		n += obj.Size()
		_ = obj.Close()
	}
	return n, nil
}

// measure updates the measured upstream throughput (moving average) after
// a download.
func (r *offlineRun) measure(ctx context.Context, n int64, d time.Duration) {
	minBytes := int64(offlineMeasureMinBytes)
	if r.b.measureMinBytes > 0 {
		minBytes = r.b.measureMinBytes
	}
	if n < minBytes || d <= 0 {
		return
	}
	bps := float64(n) / d.Seconds()
	var v float64
	// $1 is typed once: the two branches would deduce different types.
	if err := r.db.QueryRow(ctx, `
		UPDATE geo_offline_state
		   SET bytes_per_second = CASE WHEN bytes_per_second IS NULL OR bytes_per_second <= 0 THEN $1::float8
		                               ELSE 0.7 * bytes_per_second + 0.3 * $1::float8 END
		RETURNING bytes_per_second`, bps).Scan(&v); err != nil {
		slog.Warn("geodata: offline map: recording the throughput failed", "error", err)
		return
	}
	r.plan.state.BytesPerSecond = &v
}
