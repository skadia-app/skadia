package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

func equalStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// claimedCell is the row of a claimed cell.
type claimedCell struct {
	key, build, schema *string
	inputs             []offlinemap.InputRef
	startedAt          time.Time // database clock at the claim: the unit's start (built_at)
}

// claim takes the cell for this run: the row is created with
// key NULL for a first build; an existing row is taken when no running job
// holds it. ok is false when another run holds the cell.
func (r *offlineRun) claim(ctx context.Context, cell string) (claimedCell, bool, error) {
	var (
		c      claimedCell
		inputs []byte
	)
	err := r.db.QueryRow(ctx, `
		INSERT INTO geo_offline_cells AS c (cell, working_job_id) VALUES ($1, $2::uuid)
		ON CONFLICT (cell) DO UPDATE SET working_job_id = EXCLUDED.working_job_id, updated_at = now()
		 WHERE c.working_job_id IS NULL
		    OR NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id = c.working_job_id AND j.status = 'running')
		RETURNING c.key, c.build, c.schema_version, c.inputs, clock_timestamp()`, cell, r.jobID).
		Scan(&c.key, &c.build, &c.schema, &inputs, &c.startedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("claim offline map cell %s: %w", cell, err)
	}
	if err := json.Unmarshal(inputs, &c.inputs); err != nil {
		return c, false, fmt.Errorf("offline map cell %s: inputs: %w", cell, err)
	}
	return c, true, nil
}

// release gives a claimed cell back without a change: a row created by the
// claim (no key, no error) goes again.
func (r *offlineRun) release(ctx context.Context, cell string) error {
	if _, err := r.db.Exec(ctx, `
		DELETE FROM geo_offline_cells
		 WHERE cell = $1 AND working_job_id = $2::uuid AND key IS NULL AND error IS NULL`, cell, r.jobID); err != nil {
		return fmt.Errorf("release offline map cell %s: %w", cell, err)
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE geo_offline_cells SET working_job_id = NULL, updated_at = now()
		 WHERE cell = $1 AND working_job_id = $2::uuid`, cell, r.jobID); err != nil {
		return fmt.Errorf("release offline map cell %s: %w", cell, err)
	}
	return nil
}

// lockRunning locks the run's job row while it is running, so the job
// cannot end before tx commits: a publish either commits while the run
// owns its job or changes nothing (fencing).
func lockRunning(ctx context.Context, tx pgx.Tx, jobID string) error {
	var one int
	err := tx.QueryRow(ctx, `
		SELECT 1 FROM background_jobs WHERE id = $1::uuid AND status = 'running' FOR SHARE`, jobID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOfflineFenced
	}
	return err
}

// remove deletes the claimed row under the fence, moving its key to the
// garbage and bumping the manifest revision.
func (r *offlineRun) remove(ctx context.Context, cell string) error {
	var key *string
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if err := lockRunning(ctx, tx, r.jobID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			DELETE FROM geo_offline_cells WHERE cell = $1 AND working_job_id = $2::uuid RETURNING key`,
			cell, r.jobID).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return errOfflineFenced
		}
		if err != nil {
			return err
		}
		return supersede(ctx, tx, key)
	})
	if err != nil {
		if ctx.Err() != nil {
			return r.stop(ctx, cell, r.unitLimit(0))
		}
		if errors.Is(err, errOfflineFenced) {
			return err
		}
		return fmt.Errorf("remove offline map cell %s: %w", cell, err)
	}
	if cell == offlinemap.OverviewID {
		r.overviewChanged = true
	}
	slog.Info("geodata: offline map cell removed", "cell", cell, "key", derefString(key))
	return nil
}

// supersede moves a key that left the manifest to the garbage and bumps
// the manifest revision, so readers reload; nil does nothing.
func supersede(ctx context.Context, tx pgx.Tx, key *string) error {
	if key == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_offline_garbage (key) VALUES ($1) ON CONFLICT (key) DO NOTHING`, *key); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE geo_offline_state SET manifest_rev = manifest_rev + 1, updated_at = now()`)
	return err
}

// publish reserves a revision, puts the archive under its new key and
// commits the row under the fence. The old key goes to the
// garbage.
func (r *offlineRun) publish(ctx context.Context, w offlineWork, res offlinemap.BuildResult, origin string,
	startedAt time.Time, limit time.Duration) error {
	cfg := r.b.cfg
	label := w.target.String()
	var rev int64
	// Committed on its own: a failed publish never leads to a reused key.
	if err := r.db.QueryRow(ctx, `
		UPDATE geo_offline_state SET manifest_rev = manifest_rev + 1, updated_at = now() RETURNING manifest_rev`).
		Scan(&rev); err != nil {
		if ctx.Err() != nil {
			return r.stop(ctx, label, limit)
		}
		return fmt.Errorf("reserve offline map revision: %w", err)
	}
	key := offlinemap.Key{Overview: w.target.Overview, Cell: w.target.Cell, Build: res.Build, Rev: rev}.String()
	if err := cfg.Store.Put(ctx, key, res.Path); err != nil {
		return r.failOrStop(ctx, label, &storeError{err}, false, limit)
	}
	inputs, err := json.Marshal(w.refs)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if err := lockRunning(ctx, tx, r.jobID); err != nil {
			return err
		}
		var old *string
		err := tx.QueryRow(ctx, `
			SELECT key FROM geo_offline_cells WHERE cell = $1 AND working_job_id = $2::uuid FOR UPDATE`,
			label, r.jobID).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return errOfflineFenced
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE geo_offline_cells
			   SET key = $2, build = $3, schema_version = $4, min_zoom = $5, max_zoom = $6, size_bytes = $7,
			       tile_count = $8, inputs = $9::jsonb, fingerprint = $10, origin = $11, built_at = $12,
			       error = NULL, next_attempt_at = NULL, working_job_id = NULL, updated_at = now()
			 WHERE cell = $1`,
			label, key, res.Build, res.Schema.Raw, int16(res.MinZoom), int16(res.MaxZoom), int64(res.FileBytes),
			int64(res.Tiles), string(inputs), w.fingerprint, origin, startedAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO geo_offline_garbage (key)
			SELECT $1::text WHERE $1::text IS NOT NULL AND $1::text <> $2
			ON CONFLICT (key) DO NOTHING`, old, key); err != nil {
			return err
		}
		// Readers that loaded the manifest at the reserved revision reload
		// it. The first overview sets the initial target.
		_, err = tx.Exec(ctx, `
			UPDATE geo_offline_state
			   SET manifest_rev = manifest_rev + 1,
			       target_schema = CASE WHEN $1 AND target_build IS NULL THEN $3 ELSE target_schema END,
			       target_build = CASE WHEN $1 AND target_build IS NULL THEN $2 ELSE target_build END,
			       updated_at = now()`, w.target.Overview, res.Build, res.Schema.Raw)
		return err
	})
	if err != nil {
		// The new object is named by no row: delete it now (else the
		// orphan sweep does).
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		if derr := cfg.Store.Delete(dctx, key); derr != nil {
			slog.Warn("geodata: offline map: deleting an unpublished object failed", "key", key, "error", derr)
		}
		cancel()
		switch {
		case errors.Is(err, errOfflineFenced):
			slog.Warn("geodata: offline map run fenced at publish", "cell", label)
			return err
		case ctx.Err() != nil:
			return r.stop(ctx, label, limit)
		}
		return fmt.Errorf("publish offline map cell %s: %w", label, err)
	}
	if w.target.Overview {
		r.overviewChanged = true
		r.overviewBuilt = true
		if r.plan.state.TargetBuild == nil {
			b, s := res.Build, res.Schema.Raw
			r.plan.state.TargetBuild, r.plan.state.TargetSchema = &b, &s
		}
	} else {
		r.cellsBuilt++
	}
	slog.Info("geodata: offline map cell published", "cell", label, "key", key, "origin", origin,
		"bytes", res.FileBytes, "tiles", res.Tiles)
	r.recordMetadata(ctx)
	return nil
}

// ReleaseOfflineCells is the Ended hook of geodata.offline_map (like
// ReleaseStaleAreas): cells whose working_job_id names a job
// that is no longer running are released. A job that ended as an orderly
// shutdown only loses the mark (the run after the restart skips what was
// published); any other end records interrupted, which waits for a
// decision.
func ReleaseOfflineCells(ctx context.Context, tx pgx.Tx) error {
	n, err := releaseOfflineCells(ctx, tx)
	if err == nil && n > 0 {
		slog.Info("geodata: released offline map cells of ended runs", "cells", n)
	}
	return err
}

func releaseOfflineCells(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		WITH stale AS (
			SELECT c.cell, j.error IS NOT DISTINCT FROM 'shutdown' AS released
			  FROM geo_offline_cells c
			  LEFT JOIN background_jobs j ON j.id = c.working_job_id
			 WHERE c.working_job_id IS NOT NULL
			   AND j.status IS DISTINCT FROM 'running'
			   FOR UPDATE OF c
		)
		UPDATE geo_offline_cells c
		   SET error = CASE WHEN s.released THEN c.error
		                    ELSE jsonb_build_object('code', $1::text, 'at', now()) END,
		       next_attempt_at = CASE WHEN s.released THEN c.next_attempt_at END,
		       working_job_id = NULL, updated_at = now()
		  FROM stale s
		 WHERE c.cell = s.cell`, CodeInterrupted)
	if err != nil {
		return 0, fmt.Errorf("release offline map cells: %w", err)
	}
	return tag.RowsAffected(), nil
}
