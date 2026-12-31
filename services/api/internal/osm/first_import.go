package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// EnrichWays is the category gate shared with the following enrichment step.
// Its input is the expanded category selection.
func EnrichWays(categories []string) bool { return slices.Contains(categories, "ways") }

// A nil error with published=false is the only handoff to the merge.
// All builders must have stopped. Only a lock may postpone cleanup.
func (p *Pipeline) firstImport(ctx context.Context, conn *pgxpool.Conn, b *importBuild, job string, record recordImport, progress PhaseReporter) (published bool, err error) {
	if job == "" || p.CheckSchema == nil {
		slog.Info("osm import: using region merge", "region", b.region, "job_missing", job == "", "schema_check_missing", p.CheckSchema == nil)
		return false, nil
	}
	// The login that builds the tables may not read the schema version itself.
	b.checkSchema = func(ctx context.Context, tx pgx.Tx) error {
		return dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error { return p.CheckSchema(ctx, tx) })
	}
	if err := b.prepareImport(ctx, conn, job); err != nil {
		if canMerge(ctx, err) {
			slog.Info("osm import: using region merge", "region", b.region, "reason", err)
			return false, nil
		}
		return false, err
	}

	slog.Info("osm import: building map tables", "sessions", b.tuning.sessions)
	// Keep the input stable across all builders without retaining the
	// short preparation transaction's locks on the public tables.
	err = importTransaction(ctx, conn, func(tx pgx.Tx) error {
		// All queries run on the builders while this session holds the input locks.
		if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout=0"); err != nil {
			return err
		}
		if err := b.lockInput(ctx, tx); err != nil {
			return err
		}
		if err := checkImportJob(ctx, tx, job, b.region, readJob); err != nil {
			return jobCheckError(err)
		}
		return b.build(ctx, p.Pool, progress)
	})
	if err == nil {
		progress.SetProgress(int64(len(b.tables)))
		err = b.swap(ctx, conn, job, record, b.swapWait)
	}
	if err == nil {
		return true, nil
	}
	if cleanupErr := p.discardForMerge(ctx, conn, b, err); cleanupErr != nil {
		return false, cleanupErr
	}
	slog.Info("osm import: merging staged rows", "reason", err)
	progress.SetProgress(0)
	return false, nil
}

// Even when a merge is unsafe, try to remove the private copy.
func (p *Pipeline) discardForMerge(ctx context.Context, conn *pgxpool.Conn, b *importBuild, err error) error {
	// Even with no free builder connection the region session can clean up.
	var db querier = conn
	if errors.Is(err, errUncertain) || conn.Conn().IsClosed() {
		db = p.Pool
	}
	dropErr := b.discard(db)
	mayMerge := canMerge(ctx, err) && !conn.Conn().IsClosed()
	if dropErr != nil && (!mayMerge || !errors.Is(dropErr, errDropBusy)) {
		return fmt.Errorf("discard import tables: %w (import: %w)", dropErr, err)
	}
	if !mayMerge {
		return err
	}
	if dropErr != nil {
		b.retryDiscard = true
		slog.Warn("osm import: deferring cleanup of locked build", "schema", b.schema, "reason", dropErr)
	}
	return nil
}

func (b *importBuild) discard(db querier) error {
	// One statement budget covers both drops. Refuse to cascade to
	// dependencies outside our own tables.
	return dropImportObjects(context.Background(), db,
		"DO $$ BEGIN DROP TABLE IF EXISTS "+strings.Join(importNames(b.schema), ",")+"; DROP SCHEMA IF EXISTS "+b.schema+"; END $$")
}

// The short probe includes COMMIT, but excludes contention on our input.
func (b *importBuild) prepareImport(ctx context.Context, conn *pgxpool.Conn, job string) error {
	tx, err := beginImport(ctx, conn)
	if err != nil {
		return err
	}
	if err := b.lockInput(ctx, tx); err != nil {
		return finishImport(ctx, tx, err)
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := checkImportJob(probe, tx, job, b.region, readJob); err != nil {
		return finishImport(probe, tx, jobCheckError(err))
	}
	checkBy := time.Now().Add(2 * time.Second)
	err = b.prepare(probe, tx)
	if budgetExpired(err, checkBy) {
		err = fmt.Errorf("%w: catalog probe timed out", errUseMerge)
	}
	return finishImport(probe, tx, err)
}
