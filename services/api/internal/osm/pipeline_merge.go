package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// Reserve the last step until publication or the end of maintenance.
func importTotal() int64 { return int64(len(osmtables.All()) + 1) }

// mergeStagingRegion atomically replaces region data and its import metadata.
// Both paths write on the session holding the region lock. Losing that
// connection stops the import, including a fallback after the build.
func (p *Pipeline) mergeStagingRegion(ctx context.Context, conn *pgxpool.Conn, regionID, stagingSchema, pbfPath string,
	config PipelineConfig, importStart time.Time, reporter ProgressReporter) (published, ok bool) {
	// === Phase 3: Atomic Clear + Merge — with auto-repair on corruption ===
	reporter.SetPhase("merge")
	reporter.SetProgress(0)
	reporter.SetTotal(importTotal())

	record := regionRecorder(regionID, pbfPath, config.Categories, importStart)
	b := &importBuild{staging: stagingSchema, region: regionID, swapWait: 10 * time.Minute}
	published, mergeErr := p.publishOrMerge(ctx, conn, b, config.JobID, record, reporter)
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
					"Manuelle Reparatur nötig. Detail: %s",
				table, regionID, mergeErr.Error())
		}
		slog.Error("osm import: merge failed", "region", regionID, "error", mergeErr)
		reportPipelineFailure(reporter, "osm.import.merge_failed", map[string]any{
			"region_id": regionID,
			"error":     mergeErr.Error(),
		}, msg)
		return false, false
	}

	return published, true
}

func (p *Pipeline) publishOrMerge(ctx context.Context, conn *pgxpool.Conn, b *importBuild, job string, record recordImport, reporter PhaseReporter) (bool, error) {
	published, err := p.firstImport(ctx, conn, b, job, record, reporter)
	if published || err != nil {
		return published, err
	}
	attemptMerge := func() error {
		return importTransaction(ctx, conn, func(tx pgx.Tx) error {
			return mergeRegionRows(ctx, tx, b.staging, b.region, job, record)
		})
	}
	err = retryRegionMerge(b.region, attemptMerge,
		func(err error) (string, string) { return identifyCorruptedRelation(ctx, p.Pool, err) },
		func(table string) (int, int, error) { return repairCorruptedTable(ctx, p.Pool, table) })
	if err == nil && b.retryDiscard {
		// The merge has committed. A later sweep can remove a leftover schema.
		if dropErr := b.discard(conn); dropErr != nil {
			slog.Warn("osm import: build cleanup after merge failed", "schema", b.schema, "reason", dropErr)
		}
	}
	return false, err
}

func regionRecorder(regionID, pbfPath string, categories []string, importStart time.Time) recordImport {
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

	return func(ctx context.Context, tx pgx.Tx) error {
		// Update osm_import_regions INSIDE the transaction
		durationS := int(time.Since(importStart).Seconds())
		tag, err := tx.Exec(ctx, `
			UPDATE osm_import_regions SET
				status = 'imported', imported_at = now(),
				pbf_size_bytes = $2, pbf_path = $3,
				categories = $4, import_duration_s = $5,
				replication_url = COALESCE($6, replication_url),
				last_sequence_number = COALESCE($7, last_sequence_number),
				data_date = COALESCE($8, now())
			WHERE region_id = $1`,
			regionID, pbfSize, pbfPath, categories, durationS,
			replURLArg, replSeqArg, dataDate)
		if err != nil {
			return fmt.Errorf("status update: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expected exactly one import region, updated %d", tag.RowsAffected())
		}
		return nil
	}
}

func mergeRegionRows(ctx context.Context, tx pgx.Tx, stagingSchema, regionID, job string, record recordImport) error {
	if err := lockStaging(ctx, tx, stagingSchema); err != nil {
		return err
	}
	return withStagingInput(ctx, tx, stagingSchema, func(ctx context.Context) error {
		if job != "" {
			if err := checkImportJob(ctx, tx, job, regionID, readJob); err != nil {
				return err
			}
		}
		if err := replaceRegion(ctx, tx, regionID, stagingSchema); err != nil {
			return err
		}

		if job != "" {
			if err := checkImportJob(ctx, tx, job, regionID, finishMerge); err != nil {
				return err
			}
		}
		if record == nil {
			return nil
		}
		return record(ctx, tx)
	})
}

// retryRegionMerge retries once after repairing an identified public table.
// A failed repair preserves the merge error as the import's failure reason.
func retryRegionMerge(regionID string, attemptMerge func() error,
	identify func(error) (string, string), repair func(string) (int, int, error)) error {
	const maxMergeAttempts = 2
	var mergeErr error
	for attempt := range maxMergeAttempts {
		mergeErr = attemptMerge()
		if mergeErr == nil {
			break
		}

		if errors.Is(mergeErr, errUncertain) || !isCorruptionError(mergeErr) {
			break
		}

		if attempt == maxMergeAttempts-1 {
			break
		}

		schema, table := identify(mergeErr)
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
		before, after, repairErr := repair(table)
		if repairErr != nil {
			slog.Error("osm import: auto-repair failed",
				"table", table, "error", repairErr)
			break
		}
		slog.Warn("osm import: table repaired, retrying merge",
			"table", table, "rows_before", before, "rows_after", after,
			"rows_lost", before-after, "region", regionID)
	}

	return mergeErr
}
