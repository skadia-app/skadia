package auth

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// TestGDPRExportNonSuperuserRLS verifies that both single-ZIP and multipart
// GDPR exports establish app.current_user_id inside their read-only snapshot
// transaction so FORCE ROW LEVEL SECURITY tables (automation_rules,
// agent_accesses, chat_write_trust) export completely under a
// NOSUPERUSER NOBYPASSRLS role with strict tenant isolation, persisted
// completed status, and zero export_errors.
func TestGDPRExportNonSuperuserRLS(t *testing.T) {
	ctx := context.Background()
	adminDSN := testdb.RequireSafeDSN(t)
	adminPool := testdb.Open(t)

	ownerID := createGDPRExportRLSTestUser(t, adminPool)
	otherID := createGDPRExportRLSTestUser(t, adminPool)
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = ANY($1::uuid[])`, []string{ownerID, otherID})
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = ANY($1::text[])`, []string{ownerID, otherID})
		_, _ = adminPool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{ownerID, otherID})
	})

	ownerSeed := seedGDPRExportRLSTestUser(t, ctx, adminPool, ownerID, "Owner", "a")
	_ = seedGDPRExportRLSTestUser(t, ctx, adminPool, otherID, "Other", "b")

	rlsPool := openNonSuperuserExportPool(t, ctx, adminPool, adminDSN)

	// Verify the ephemeral role truly lacks SUPERUSER and BYPASSRLS.
	var isSuper, hasBypassRLS bool
	if err := rlsPool.QueryRow(ctx,
		`SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`,
	).Scan(&isSuper, &hasBypassRLS); err != nil {
		t.Fatalf("check role privileges: %v", err)
	}
	if isSuper || hasBypassRLS {
		t.Fatalf("expected NOSUPERUSER NOBYPASSRLS role, got rolsuper=%v rolbypassrls=%v", isSuper, hasBypassRLS)
	}

	// Negative control: without app.current_user_id set under NOSUPERUSER
	// NOBYPASSRLS:
	//   - FORCE RLS tables using current_setting('app.current_user_id', true)
	//     must succeed without SQL/permission errors and return 0 owner rows
	//     both directly and when exported through exportAllTables.
	//   - RLS tables using strict current_setting('app.current_user_id') (such
	//     as activities) must fail specifically with SQLSTATE 42704.
	t.Run("NegativeControlWithoutRLSContext", func(t *testing.T) {
		forceRLSTables := []string{"automation_rules", "agent_accesses", "chat_write_trust"}
		for _, table := range forceRLSTables {
			var visible int
			query := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE user_id = $1`, pgx.Identifier{table}.Sanitize())
			if err := rlsPool.QueryRow(ctx, query, ownerID).Scan(&visible); err != nil {
				t.Fatalf("negative control query on %s failed unexpectedly: %v", table, err)
			}
			if visible != 0 {
				t.Fatalf("negative control on %s returned %d rows without RLS context, want 0", table, visible)
			}
		}

		forceRLSSpecs := make([]gdprExportTableSpec, 0, len(forceRLSTables))
		for _, spec := range gdprExportTables() {
			for _, name := range forceRLSTables {
				if spec.table == name {
					forceRLSSpecs = append(forceRLSSpecs, spec)
				}
			}
		}
		if len(forceRLSSpecs) != len(forceRLSTables) {
			t.Fatalf("matched %d FORCE RLS export specs, want %d", len(forceRLSSpecs), len(forceRLSTables))
		}
		colCache, introspectErrs := introspectAllTables(ctx, rlsPool, forceRLSTables)
		if len(introspectErrs) > 0 {
			t.Fatalf("introspectAllTables errors under NOBYPASSRLS: %+v", introspectErrs)
		}

		tx, err := rlsPool.BeginTx(ctx, pgx.TxOptions{
			IsoLevel:   pgx.RepeatableRead,
			AccessMode: pgx.ReadOnly,
		})
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck

		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		h := &Handler{DB: &database.DB{Pool: rlsPool}}
		counts, exportErrs := h.exportAllTables(ctx, zw, tx, ownerID, colCache, forceRLSSpecs, nil)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit READ ONLY tx: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		if len(exportErrs) > 0 {
			t.Fatalf("negative control exportAllTables returned unexpected errors: %+v", exportErrs)
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatalf("open negative control zip: %v", err)
		}
		for _, spec := range forceRLSSpecs {
			if counts[spec.table] != 0 {
				t.Fatalf("negative control entity_counts[%q] = %d, want 0 without RLS context", spec.table, counts[spec.table])
			}
			var rows []map[string]any
			readJSONFromZip(t, zr, spec.zipPath, &rows)
			if len(rows) != 0 {
				t.Fatalf("negative control %s = %d rows without RLS context, want 0", spec.zipPath, len(rows))
			}
		}

		var activityCount int
		err = rlsPool.QueryRow(ctx, `SELECT COUNT(*) FROM activities WHERE user_id = $1`, ownerID).Scan(&activityCount)
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr.Code != "42704" {
			t.Fatalf("activities without RLS context err = %v (count=%d), want SQLSTATE 42704", err, activityCount)
		}
	})

	t.Run("SingleZIP", func(t *testing.T) {
		jobID := uuid.NewString()
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert background job: %v", err)
		}
		t.Cleanup(func() {
			_, _ = adminPool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})

		store, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		h := &Handler{
			DB:            &database.DB{Pool: rlsPool},
			Config:        &config.Config{},
			ArtifactStore: store,
			shutdownCtx:   ctx,
		}
		h.runExportJob(ctx, jobID, ownerID)

		var status string
		var finishedAt *time.Time
		var errText *string
		var metadata []byte
		if err := adminPool.QueryRow(ctx,
			`SELECT status, finished_at, error, metadata FROM background_jobs WHERE id = $1`, jobID,
		).Scan(&status, &finishedAt, &errText, &metadata); err != nil {
			t.Fatalf("query job metadata: %v", err)
		}
		if status != "completed" {
			t.Fatalf("job status = %q, want completed (error=%v metadata=%s)", status, errText, metadata)
		}
		if finishedAt == nil {
			t.Fatal("single-zip finished_at is nil, want non-nil timestamp")
		}
		if errText != nil {
			t.Fatalf("single-zip error = %q, want nil", *errText)
		}
		if rlsMetadataHasJSONKey(metadata, "export_errors") || rlsMetadataHasJSONKey(metadata, "incomplete_tables") {
			t.Fatalf("unexpected export errors in metadata: %s", metadata)
		}
		meta, err := gdprartifacts.DecodeJobMetadata(metadata)
		if err != nil || meta.Artifact == nil || meta.Artifact.Format != gdprartifacts.ArtifactFormatSingleZIP {
			t.Fatalf("unexpected artifact metadata: err=%v meta=%#v", err, meta)
		}

		zipBytes := readArtifactBytes(t, ctx, store, meta.Artifact.Objects[0])
		zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		if err != nil {
			t.Fatalf("open single zip: %v", err)
		}

		var manifest map[string]any
		readJSONFromZip(t, zr, "manifest.json", &manifest)
		if _, hasErrs := manifest["export_errors"]; hasErrs {
			t.Fatalf("manifest has export_errors: %#v", manifest["export_errors"])
		}
		if _, hasInc := manifest["incomplete_tables"]; hasInc {
			t.Fatalf("manifest has incomplete_tables: %#v", manifest["incomplete_tables"])
		}

		assertExportedRLSFiles(t, zr, ownerID, ownerSeed)
	})

	t.Run("Multipart", func(t *testing.T) {
		jobID := uuid.NewString()
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert background job: %v", err)
		}
		t.Cleanup(func() {
			_, _ = adminPool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})

		store, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		h := &Handler{
			DB: &database.DB{Pool: rlsPool},
			Config: &config.Config{
				GDPRExportMultipartThresholdBytes: 1,
				GDPRExportPartTargetBytes:         1024,
				GDPRMultipartMaxParts:             8,
			},
			ArtifactStore: store,
			ShadowFS: &rlsTestExportShadowFS{files: []rlsTestExportFile{
				{zipPath: "activity/sample.fit", fileName: "sample.fit", fileType: "activity", data: []byte("fit-payload")},
			}},
			shutdownCtx: ctx,
		}
		h.runExportJob(ctx, jobID, ownerID)

		var status string
		var finishedAt *time.Time
		var errText *string
		var metadata []byte
		if err := adminPool.QueryRow(ctx,
			`SELECT status, finished_at, error, metadata FROM background_jobs WHERE id = $1`, jobID,
		).Scan(&status, &finishedAt, &errText, &metadata); err != nil {
			t.Fatalf("query job metadata: %v", err)
		}
		if status != "completed" {
			t.Fatalf("job status = %q, want completed (error=%v metadata=%s)", status, errText, metadata)
		}
		if finishedAt == nil {
			t.Fatal("multipart finished_at is nil, want non-nil timestamp")
		}
		if errText != nil {
			t.Fatalf("multipart error = %q, want nil", *errText)
		}
		if rlsMetadataHasJSONKey(metadata, "export_errors") || rlsMetadataHasJSONKey(metadata, "incomplete_tables") {
			t.Fatalf("unexpected export errors in multipart metadata: %s", metadata)
		}
		meta, err := gdprartifacts.DecodeJobMetadata(metadata)
		if err != nil || meta.Artifact == nil || meta.Artifact.Format != gdprartifacts.ArtifactFormatMultipart {
			t.Fatalf("unexpected multipart artifact metadata: err=%v meta=%#v", err, meta)
		}

		manifestRef, err := rlsArtifactRefByName(*meta.Artifact, "manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		var manifest map[string]any
		if err := json.Unmarshal(readArtifactBytes(t, ctx, store, manifestRef), &manifest); err != nil {
			t.Fatalf("unmarshal multipart manifest: %v", err)
		}
		if _, hasErrs := manifest["export_errors"]; hasErrs {
			t.Fatalf("multipart manifest has export_errors: %#v", manifest["export_errors"])
		}
		if _, hasInc := manifest["incomplete_tables"]; hasInc {
			t.Fatalf("multipart manifest has incomplete_tables: %#v", manifest["incomplete_tables"])
		}

		metaZipRef, err := rlsArtifactRefByName(*meta.Artifact, "metadata.zip")
		if err != nil {
			t.Fatal(err)
		}
		metaZipBytes := readArtifactBytes(t, ctx, store, metaZipRef)
		zr, err := zip.NewReader(bytes.NewReader(metaZipBytes), int64(len(metaZipBytes)))
		if err != nil {
			t.Fatalf("open metadata.zip: %v", err)
		}
		assertExportedRLSFiles(t, zr, ownerID, ownerSeed)
	})

	t.Run("CompletionNotificationsEmittedForBothFormats", func(t *testing.T) {
		var ownerNotifs, otherNotifs int
		if err := adminPool.QueryRow(ctx,
			`SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND category = 'job' AND data->'params'->>'jobType' = 'gdpr_export'`,
			ownerID,
		).Scan(&ownerNotifs); err != nil {
			t.Fatalf("count owner notifications: %v", err)
		}
		if ownerNotifs != 2 {
			t.Fatalf("owner gdpr_export completion notifications = %d, want 2 (single-zip + multipart)", ownerNotifs)
		}
		if err := adminPool.QueryRow(ctx,
			`SELECT COUNT(*) FROM notifications WHERE user_id = $1`,
			otherID,
		).Scan(&otherNotifs); err != nil {
			t.Fatalf("count other user notifications: %v", err)
		}
		if otherNotifs != 0 {
			t.Fatalf("other user notifications = %d, want 0", otherNotifs)
		}
	})
}

// TestGDPRExportJobTransitionGuards verifies that neither single-ZIP nor
// multipart exports leave published artifacts behind when the background_jobs
// row cannot transition to terminal state, and that runExportJob checks its
// own status transitions.
func TestGDPRExportJobTransitionGuards(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)

	ownerID := createGDPRExportRLSTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, ownerID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, ownerID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, ownerID)
	})

	t.Run("SerializationRetryKeepsReservation", func(t *testing.T) {
		for _, format := range []gdprartifacts.ArtifactFormat{gdprartifacts.ArtifactFormatSingleZIP, gdprartifacts.ArtifactFormatMultipart} {
			t.Run(string(format), func(t *testing.T) {
				jobID := uuid.NewString()
				if _, err := pool.Exec(ctx, `
					INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
					VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`, jobID, ownerID); err != nil {
					t.Fatal(err)
				}
				base, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
				if err != nil {
					t.Fatal(err)
				}
				store := &rlsExportHookStore{Store: base}
				h := &Handler{DB: &database.DB{Pool: pool}, Config: &config.Config{}, ArtifactStore: store}
				if format == gdprartifacts.ArtifactFormatMultipart {
					h.Config.GDPRExportMultipartThresholdBytes = 1
					h.ShadowFS = &rlsTestExportShadowFS{files: []rlsTestExportFile{
						{zipPath: "activity/sample.fit", fileName: "sample.fit", fileType: "activity", data: []byte("fit-payload")},
					}}
				}
				if err := h.reserveGDPRArtifactCapacity(ctx, gdprArtifactCapacityRequest{
					JobID: jobID, UserID: ownerID, Backend: "local", Kind: "export", ReservedBytes: 4096,
				}); err != nil {
					t.Fatal(err)
				}

				// Sequence increments survive rollback, so exactly the first
				// publication of this job fails after storage has committed.
				name := "test_export_retry_" + strings.ReplaceAll(jobID, "-", "")
				if _, err := pool.Exec(ctx, `
					CREATE SEQUENCE `+name+`;
					CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN
						IF nextval('`+name+`') = 1 THEN
							RAISE EXCEPTION 'retry publication' USING ERRCODE = '40001';
						END IF;
						RETURN NEW;
					END $$;
					CREATE TRIGGER `+name+` BEFORE UPDATE ON background_jobs
					FOR EACH ROW WHEN (NEW.id = '`+jobID+`' AND NEW.metadata ? 'artifact')
					EXECUTE FUNCTION `+name+`()`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := pool.Exec(ctx, `DROP TRIGGER `+name+` ON background_jobs;
						DROP FUNCTION `+name+`(); DROP SEQUENCE `+name); err != nil {
						t.Error(err)
					}
				})

				h.runExportJob(ctx, jobID, ownerID)
				if got := store.deletePrefixCalls.Load(); got != 1 {
					t.Fatalf("prefix deletions = %d, want one failed attempt cleaned up", got)
				}
				var metadata []byte
				var reserved, committed int64
				if err := pool.QueryRow(ctx, `
					SELECT j.metadata, r.reserved_bytes, r.committed_bytes
					FROM background_jobs j JOIN gdpr_artifact_reservations r ON r.job_id = j.id
					WHERE j.id = $1 AND j.status = 'completed' AND r.released_at IS NULL`,
					jobID).Scan(&metadata, &reserved, &committed); err != nil {
					t.Fatalf("completed export with active reservation: %v", err)
				}
				meta, err := gdprartifacts.DecodeJobMetadata(metadata)
				if err != nil || meta.Artifact == nil || meta.Artifact.Format != format {
					t.Fatalf("expected %s artifact after retry, got %+v, err=%v", format, meta.Artifact, err)
				}
				if want := totalArtifactBytes(*meta.Artifact); committed != want || committed == 0 || reserved < committed {
					t.Fatalf("reserved=%d committed=%d artifact bytes=%d", reserved, committed, want)
				}
			})
		}
	})

	t.Run("LostPublicationResponse", func(t *testing.T) {
		h := &Handler{DB: &database.DB{Pool: pool}}
		for _, tc := range []struct {
			format  string
			failure string
		}{
			{"single_zip", ""},
			{"multipart", "export incomplete"},
		} {
			t.Run(tc.format, func(t *testing.T) {
				jobID, err := h.DB.InsertBackgroundJob(ctx, ownerID, "gdpr_export", nil, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				metadata := []byte(fmt.Sprintf(`{"artifact":{"artifact_format":%q,"objects":[{"job_id":%q}]}}`, tc.format, jobID))
				// Persist the transition, then simulate losing the response by
				// observing cancellation with the same publication already durable.
				err = h.DB.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, ownerID, "gdpr_export",
					tc.failure != "", tc.failure, metadata, database.CompleteJobOptions{SuppressFailureNotification: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `UPDATE background_jobs SET metadata = metadata || '{"download_sessions":{}}'::jsonb WHERE id = $1`, jobID); err != nil {
					t.Fatal(err)
				}
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				keep, err := h.publishExportArtifact(cancelled, jobID, ownerID, metadata, tc.failure)
				if !keep {
					t.Fatal("committed archive would be deleted")
				}
				if tc.failure == "" {
					if err != nil {
						t.Fatalf("committed export: %v", err)
					}
				} else if partial, ok := errors.AsType[*partialExportError](err); !ok || partial.msg != tc.failure {
					t.Fatalf("committed partial export: %v", err)
				}

				keep, err = h.publishExportArtifact(cancelled, jobID, ownerID, []byte(`{"artifact":{"objects":[]}}`), tc.failure)
				if _, pending := errors.AsType[*unpublishedExportCleanupError](err); !pending || !keep {
					t.Fatalf("different artifact sharing the prefix: keep=%v err=%v", keep, err)
				}
			})
		}
	})

	t.Run("UnconfirmedPublicationDefersCleanupUntilTerminal", func(t *testing.T) {
		base, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
		if err != nil {
			t.Fatal(err)
		}
		h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: base}
		jobID, err := h.DB.InsertBackgroundJob(ctx, ownerID, "gdpr_export", nil, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, committed_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 4096, 1024, NOW() + INTERVAL '1 hour')`,
			jobID, ownerID); err != nil {
			t.Fatal(err)
		}
		keep, err := h.resolveExportPublicationError(ctx, jobID, ownerID, []byte(`{"artifact":{}}`), false, io.ErrUnexpectedEOF)
		if !keep || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("unconfirmed publication: keep=%v err=%v", keep, err)
		}
		h.failExportJobAfterError(ctx, jobID, ownerID, err)
		assertPendingExportCleanupState(t, ctx, pool, jobID, "failed", true, false)
		if err := h.cleanupFailedExportArtifactsWithoutMetadata(ctx); err != nil {
			t.Fatal(err)
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "failed", false, true)
	})

	t.Run("SingleZIP_CleansUpArtifactWhenJobAlreadyTerminal", func(t *testing.T) {
		jobID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, finished_at, error)
			 VALUES ($1, 'gdpr_export', $2, 'cancelled', NOW(), NOW(), NOW(), 'cancelled')`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert cancelled job: %v", err)
		}
		exportDir := filepath.Join(t.TempDir(), "exports")
		store, err := gdprartifacts.NewLocalStore(exportDir, filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		h := &Handler{
			DB:            &database.DB{Pool: pool},
			Config:        &config.Config{},
			ArtifactStore: store,
			shutdownCtx:   ctx,
		}
		err = h.executeExportJobOnce(ctx, jobID, ownerID)
		if !errors.Is(err, database.ErrBackgroundJobNotTransitioned) {
			t.Fatalf("executeExportJobOnce err = %v, want ErrBackgroundJobNotTransitioned", err)
		}
		if files := listRegularFiles(t, exportDir); len(files) != 0 {
			t.Fatalf("unpublished single-zip artifacts were not cleaned up: %v", files)
		}
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
			t.Fatalf("read job status: %v", err)
		}
		if status != "cancelled" {
			t.Fatalf("job status = %q, want cancelled", status)
		}
	})

	t.Run("Multipart_CleansUpArtifactsWhenJobAlreadyTerminal", func(t *testing.T) {
		jobID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, finished_at, error)
			 VALUES ($1, 'gdpr_export', $2, 'cancelled', NOW(), NOW(), NOW(), 'cancelled')`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert cancelled job: %v", err)
		}
		exportDir := filepath.Join(t.TempDir(), "exports")
		store, err := gdprartifacts.NewLocalStore(exportDir, filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		h := &Handler{
			DB: &database.DB{Pool: pool},
			Config: &config.Config{
				GDPRExportMultipartThresholdBytes: 1,
				GDPRExportPartTargetBytes:         1024,
				GDPRMultipartMaxParts:             8,
			},
			ArtifactStore: store,
			ShadowFS: &rlsTestExportShadowFS{files: []rlsTestExportFile{
				{zipPath: "activity/sample.fit", fileName: "sample.fit", fileType: "activity", data: []byte("fit-payload")},
			}},
			shutdownCtx: ctx,
		}
		err = h.executeExportJobOnce(ctx, jobID, ownerID)
		if !errors.Is(err, database.ErrBackgroundJobNotTransitioned) {
			t.Fatalf("multipart executeExportJobOnce err = %v, want ErrBackgroundJobNotTransitioned", err)
		}
		if files := listRegularFiles(t, exportDir); len(files) != 0 {
			t.Fatalf("unpublished multipart artifacts were not cleaned up: %v", files)
		}
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
			t.Fatalf("read job status: %v", err)
		}
		if status != "cancelled" {
			t.Fatalf("job status = %q, want cancelled", status)
		}
	})

	t.Run("RunExportJob_SkipsTerminalAndMarksFailure", func(t *testing.T) {
		cancelledID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, finished_at, error)
			 VALUES ($1, 'gdpr_export', $2, 'cancelled', NOW(), NOW(), NOW(), 'cancelled')`,
			cancelledID, ownerID); err != nil {
			t.Fatalf("insert cancelled job: %v", err)
		}
		h := &Handler{
			DB:          &database.DB{Pool: pool},
			Config:      &config.Config{},
			shutdownCtx: ctx,
		}
		h.runExportJob(ctx, cancelledID, ownerID)
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, cancelledID).Scan(&status); err != nil {
			t.Fatalf("read cancelled job: %v", err)
		}
		if status != "cancelled" {
			t.Fatalf("cancelled job status = %q, want cancelled", status)
		}

		queuedID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			queuedID, ownerID); err != nil {
			t.Fatalf("insert queued job: %v", err)
		}
		// ArtifactStore is nil, so executeExportJobOnce returns an error.
		h.runExportJob(ctx, queuedID, ownerID)
		var failedAt *time.Time
		var errText *string
		if err := pool.QueryRow(ctx,
			`SELECT status, finished_at, error FROM background_jobs WHERE id = $1`, queuedID,
		).Scan(&status, &failedAt, &errText); err != nil {
			t.Fatalf("read failed job: %v", err)
		}
		if status != "failed" {
			t.Fatalf("failed job status = %q, want failed", status)
		}
		if failedAt == nil {
			t.Fatal("failed job finished_at is nil, want non-nil timestamp")
		}
		if errText == nil || !strings.Contains(*errText, "artifact_store_unconfigured") {
			t.Fatalf("failed job error = %v, want artifact_store_unconfigured", errText)
		}
	})

	t.Run("RunExportJob_DuplicateOnAlreadyRunningIsNoopAndPreservesReservation", func(t *testing.T) {
		runningID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'running', NOW(), NOW())`,
			runningID, ownerID); err != nil {
			t.Fatalf("insert running job: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 4096, NOW() + INTERVAL '1 hour')`,
			runningID, ownerID); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, runningID)
		})

		baseStore, err := gdprartifacts.NewLocalStore(filepath.Join(t.TempDir(), "exports"), filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		hookStore := &rlsExportHookStore{Store: baseStore}
		h := &Handler{
			DB:            &database.DB{Pool: pool},
			Config:        &config.Config{},
			ArtifactStore: hookStore,
			shutdownCtx:   ctx,
		}

		h.runExportJob(ctx, runningID, ownerID)

		if got := hookStore.createWriterCalls.Load(); got != 0 {
			t.Fatalf("CreateWriter calls on already-running job = %d, want 0", got)
		}
		if got := hookStore.deletePrefixCalls.Load(); got != 0 {
			t.Fatalf("DeletePrefix calls on already-running job = %d, want 0", got)
		}
		var status string
		var finishedAt *time.Time
		var released bool
		var reservedBytes int64
		if err := pool.QueryRow(ctx, `
			SELECT j.status, j.finished_at, r.released_at IS NOT NULL, r.reserved_bytes
			FROM background_jobs j
			JOIN gdpr_artifact_reservations r ON r.job_id = j.id
			WHERE j.id = $1`, runningID,
		).Scan(&status, &finishedAt, &released, &reservedBytes); err != nil {
			t.Fatalf("query running job and reservation: %v", err)
		}
		if status != "running" || finishedAt != nil {
			t.Fatalf("running job mutated to status=%q finished_at=%v, want running/nil", status, finishedAt)
		}
		if released || reservedBytes != 4096 {
			t.Fatalf("reservation mutated to released=%v reserved_bytes=%d, want false/4096", released, reservedBytes)
		}
	})

	t.Run("RunExportJob_ConcurrentSecondCallDuringExecutionIsNoopAndPreservesReservation", func(t *testing.T) {
		// Clear the previous running job for ownerID before queuing a new active export.
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = 'gdpr_export'`, ownerID); err != nil {
			t.Fatalf("cleanup prior jobs: %v", err)
		}
		queuedID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			queuedID, ownerID); err != nil {
			t.Fatalf("insert queued job: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 4096, NOW() + INTERVAL '1 hour')`,
			queuedID, ownerID); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, queuedID)
		})

		baseStore, err := gdprartifacts.NewLocalStore(filepath.Join(t.TempDir(), "exports"), filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		enteredWriter := make(chan struct{})
		releaseWriter := make(chan struct{})
		var entered atomic.Bool
		hookStore := &rlsExportHookStore{
			Store: baseStore,
			onCreateWriter: func() {
				// Only the first job waits here. A second one runs on the
				// goroutine of the test, which could then not release either.
				if entered.CompareAndSwap(false, true) {
					close(enteredWriter)
					<-releaseWriter
				}
			},
		}
		h := &Handler{
			DB:            &database.DB{Pool: pool},
			Config:        &config.Config{},
			ArtifactStore: hookStore,
			shutdownCtx:   ctx,
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			h.runExportJob(ctx, queuedID, ownerID)
		}()

		// A job that fails before it creates the writer never closes
		// enteredWriter. Waiting for that alone would block until the test
		// timeout of the whole package.
		select {
		case <-enteredWriter:
		case <-done:
			var status, jobError string
			if err := pool.QueryRow(ctx,
				`SELECT status, COALESCE(error, '') FROM background_jobs WHERE id = $1`, queuedID,
			).Scan(&status, &jobError); err != nil {
				t.Fatalf("read export job that ended early: %v", err)
			}
			t.Fatalf("export job ended before it created the writer: status=%q error=%q", status, jobError)
		}

		// Second run invocation while the first worker is actively running must be a clean no-op.
		h.runExportJob(ctx, queuedID, ownerID)

		if got := hookStore.createWriterCalls.Load(); got != 1 {
			close(releaseWriter)
			<-done
			t.Fatalf("CreateWriter calls during concurrent second run = %d, want 1", got)
		}
		if got := hookStore.deletePrefixCalls.Load(); got != 0 {
			close(releaseWriter)
			<-done
			t.Fatalf("DeletePrefix calls during concurrent second run = %d, want 0", got)
		}
		var midStatus string
		var midReleased bool
		if err := pool.QueryRow(ctx, `
			SELECT j.status, r.released_at IS NOT NULL
			FROM background_jobs j
			JOIN gdpr_artifact_reservations r ON r.job_id = j.id
			WHERE j.id = $1`, queuedID,
		).Scan(&midStatus, &midReleased); err != nil {
			close(releaseWriter)
			<-done
			t.Fatalf("query mid-flight job: %v", err)
		}
		if midStatus != "running" || midReleased {
			close(releaseWriter)
			<-done
			t.Fatalf("mid-flight status=%q released=%v, want running/false", midStatus, midReleased)
		}

		close(releaseWriter)
		<-done

		var finalStatus string
		var finalReleased bool
		var committedBytes int64
		if err := pool.QueryRow(ctx, `
			SELECT j.status, r.released_at IS NOT NULL, r.committed_bytes
			FROM background_jobs j
			JOIN gdpr_artifact_reservations r ON r.job_id = j.id
			WHERE j.id = $1`, queuedID,
		).Scan(&finalStatus, &finalReleased, &committedBytes); err != nil {
			t.Fatalf("query completed job: %v", err)
		}
		if finalStatus != "completed" || finalReleased || committedBytes <= 0 {
			t.Fatalf("final status=%q released=%v committed_bytes=%d, want completed/false/>0", finalStatus, finalReleased, committedBytes)
		}
	})

	t.Run("SingleZIP_FailedCompletionAndFailedPrefixDeleteRetainsCapacityUntilMaintenanceDeletes", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = 'gdpr_export'`, ownerID); err != nil {
			t.Fatalf("cleanup prior jobs: %v", err)
		}
		jobID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert queued job: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 4096, NOW() + INTERVAL '1 hour')`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})

		exportDir := filepath.Join(t.TempDir(), "exports")
		baseStore, err := gdprartifacts.NewLocalStore(exportDir, filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		hookStore := &rlsExportHookStore{
			Store: baseStore,
			onAfterCommit: func(_ gdprartifacts.ObjectSpec) {
				_, _ = pool.Exec(context.Background(),
					`UPDATE background_jobs SET status = 'cancelled', finished_at = NOW(), error = 'cancelled' WHERE id = $1`,
					jobID)
			},
		}
		hookStore.failDeletePrefix.Store(true)

		h := &Handler{
			DB:            &database.DB{Pool: pool},
			Config:        &config.Config{},
			ArtifactStore: hookStore,
			shutdownCtx:   ctx,
		}
		h.runExportJob(ctx, jobID, ownerID)

		// Orphaned bytes remain on disk, pending cleanup is recorded durably, and capacity stays unreleased.
		if files := listRegularFiles(t, exportDir); len(files) == 0 {
			t.Fatal("expected orphaned single-zip artifact on disk after failed prefix delete")
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", true, false)

		// While prefix deletion keeps failing, maintenance must keep the reservation unreleased.
		if err := h.RunGDPRArtifactMaintenance(ctx); err == nil {
			t.Fatal("expected export cleanup failure")
		}
		if files := listRegularFiles(t, exportDir); len(files) == 0 {
			t.Fatal("expected orphaned single-zip artifact to remain on disk while prefix delete fails")
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", true, false)

		// Once prefix deletion recovers, maintenance deletes the orphaned prefix, clears pending metadata, and releases capacity.
		hookStore.failDeletePrefix.Store(false)
		if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
			t.Fatalf("RunGDPRArtifactMaintenance (recovered delete): %v", err)
		}
		if files := listRegularFiles(t, exportDir); len(files) != 0 {
			t.Fatalf("orphaned single-zip artifacts remain after recovered maintenance: %v", files)
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", false, true)
	})

	t.Run("Multipart_FailedCompletionAndFailedPrefixDeleteRetainsCapacityUntilMaintenanceDeletes", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = 'gdpr_export'`, ownerID); err != nil {
			t.Fatalf("cleanup prior jobs: %v", err)
		}
		jobID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert queued job: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 4096, NOW() + INTERVAL '1 hour')`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})

		exportDir := filepath.Join(t.TempDir(), "exports")
		baseStore, err := gdprartifacts.NewLocalStore(exportDir, filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		hookStore := &rlsExportHookStore{
			Store: baseStore,
			onAfterCommit: func(spec gdprartifacts.ObjectSpec) {
				if spec.Role == gdprartifacts.RoleManifest {
					_, _ = pool.Exec(context.Background(),
						`UPDATE background_jobs SET status = 'cancelled', finished_at = NOW(), error = 'cancelled' WHERE id = $1`,
						jobID)
				}
			},
		}
		hookStore.failDeletePrefix.Store(true)

		h := &Handler{
			DB: &database.DB{Pool: pool},
			Config: &config.Config{
				GDPRExportMultipartThresholdBytes: 1,
				GDPRExportPartTargetBytes:         1024,
				GDPRMultipartMaxParts:             8,
			},
			ArtifactStore: hookStore,
			ShadowFS: &rlsTestExportShadowFS{files: []rlsTestExportFile{
				{zipPath: "activity/sample.fit", fileName: "sample.fit", fileType: "activity", data: []byte("fit-payload")},
			}},
			shutdownCtx: ctx,
		}
		h.runExportJob(ctx, jobID, ownerID)

		if files := listRegularFiles(t, exportDir); len(files) < 3 {
			t.Fatalf("expected orphaned multipart artifacts on disk after failed prefix delete, got %v", files)
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", true, false)

		if err := h.RunGDPRArtifactMaintenance(ctx); err == nil {
			t.Fatal("expected export cleanup failure")
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", true, false)

		hookStore.failDeletePrefix.Store(false)
		if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
			t.Fatalf("RunGDPRArtifactMaintenance (recovered delete): %v", err)
		}
		if files := listRegularFiles(t, exportDir); len(files) != 0 {
			t.Fatalf("orphaned multipart artifacts remain after recovered maintenance: %v", files)
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "cancelled", false, true)
	})

	t.Run("SingleZIP_FailedJobWithFailedPrefixDeleteRetainsCapacityUntilMaintenanceDeletes", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = 'gdpr_export'`, ownerID); err != nil {
			t.Fatalf("cleanup prior jobs: %v", err)
		}
		jobID := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert queued job: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations
				(job_id, user_id, backend, kind, reserved_bytes, expires_at)
			VALUES ($1, $2, 'local', 'export', 1, NOW() + INTERVAL '1 hour')`,
			jobID, ownerID); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})

		exportDir := filepath.Join(t.TempDir(), "exports")
		baseStore, err := gdprartifacts.NewLocalStore(exportDir, filepath.Join(t.TempDir(), "imports"))
		if err != nil {
			t.Fatalf("NewLocalStore: %v", err)
		}
		hookStore := &rlsExportHookStore{Store: baseStore}
		hookStore.failDeletePrefix.Store(true)

		// User active quota of 1 byte causes commitGDPRArtifactCapacity to fail after storage commit.
		h := &Handler{
			DB: &database.DB{Pool: pool},
			Config: &config.Config{
				GDPRArtifactBackend:         "local",
				GDPRArtifactUserActiveBytes: 1,
			},
			ArtifactStore: hookStore,
			shutdownCtx:   ctx,
		}
		h.runExportJob(ctx, jobID, ownerID)

		if files := listRegularFiles(t, exportDir); len(files) == 0 {
			t.Fatal("expected orphaned single-zip artifact on disk after failed prefix delete")
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "failed", true, false)

		if err := h.RunGDPRArtifactMaintenance(ctx); err == nil {
			t.Fatal("expected export cleanup failure")
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "failed", true, false)

		hookStore.failDeletePrefix.Store(false)
		if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
			t.Fatalf("RunGDPRArtifactMaintenance (recovered delete): %v", err)
		}
		if files := listRegularFiles(t, exportDir); len(files) != 0 {
			t.Fatalf("orphaned single-zip artifacts remain after recovered maintenance: %v", files)
		}
		assertPendingExportCleanupState(t, ctx, pool, jobID, "failed", false, true)
	})
}

type gdprExportRLSTestSeed struct {
	activityID  string
	customTagID string
	tagName     string
	ruleName    string
	modelLabel  string
}

func seedGDPRExportRLSTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID, prefix, hexChar string) gdprExportRLSTestSeed {
	t.Helper()
	seed := gdprExportRLSTestSeed{
		activityID:  uuid.NewString(),
		customTagID: uuid.NewString(),
		tagName:     prefix + "CustomTag",
		ruleName:    prefix + " Export Rule",
		modelLabel:  prefix + "-model",
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO tags (id, user_id, name, color, text_color, category, is_system)
		VALUES ($1, $2, $3, '#F97316', '#FFFFFF', 'custom', false)
	`, seed.customTagID, userID, seed.tagName); err != nil {
		t.Fatalf("seed tags (%s): %v", prefix, err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, moving_time_s, distance_m)
		VALUES ($1, $2, $3, 'running', NOW(), 1800, 5000)
	`, seed.activityID, userID, prefix+" Activity"); err != nil {
		t.Fatalf("seed activity (%s): %v", prefix, err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed RLS tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set seed RLS context: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, $3, true, 10, '[{"field":"sport_type","op":"eq","value":"running"}]'::jsonb, 'and',
		        jsonb_build_array(jsonb_build_object('action', 'add_tag', 'params', jsonb_build_object('tag', $4::text))),
		        'on_import')
	`, uuid.NewString(), userID, seed.ruleName, seed.tagName); err != nil {
		t.Fatalf("seed automation_rules (%s): %v", prefix, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools)
		VALUES ($1, 'assistant', '["gear"]'::jsonb, true, '["create_tag"]'::jsonb)
	`, userID); err != nil {
		t.Fatalf("seed agent_accesses (%s): %v", prefix, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO chat_write_trust (user_id, identity_hash, model_label, level)
		VALUES ($1, $2, $3, 'auto_single')
	`, userID, strings.Repeat(hexChar, 64), seed.modelLabel); err != nil {
		t.Fatalf("seed chat_write_trust (%s): %v", prefix, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed RLS tx: %v", err)
	}
	return seed
}

func openNonSuperuserExportPool(t *testing.T, ctx context.Context, adminPool *pgxpool.Pool, adminDSN string) *pgxpool.Pool {
	t.Helper()
	roleName := "skadia_export_rls_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := "pw_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ident := pgx.Identifier{roleName}.Sanitize()

	var dbName string
	if err := adminPool.QueryRow(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("read current_database: %v", err)
	}
	dbIdent := pgx.Identifier{dbName}.Sanitize()
	readonlyRoleIdent := pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, dbName)}.Sanitize()

	if _, err := adminPool.Exec(ctx, fmt.Sprintf(
		`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT IN ROLE %s`,
		ident, password, readonlyRoleIdent,
	)); err != nil {
		t.Fatalf("create NOBYPASSRLS role %s: %v", roleName, err)
	}

	selectPolicyIdent := pgx.Identifier{roleName + "_bg_jobs_select"}.Sanitize()
	updatePolicyIdent := pgx.Identifier{roleName + "_bg_jobs_update"}.Sanitize()
	notifyPolicyIdent := pgx.Identifier{roleName + "_notifications_insert"}.Sanitize()

	t.Cleanup(func() {
		cleanupCtx := context.Background()
		if _, err := adminPool.Exec(cleanupCtx,
			`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE usename = $1 AND pid <> pg_backend_pid()`,
			roleName,
		); err != nil {
			t.Errorf("terminate backends for %s: %v", roleName, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP POLICY IF EXISTS %s ON notifications`, notifyPolicyIdent)); err != nil {
			t.Errorf("drop notification policy %s: %v", notifyPolicyIdent, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP POLICY IF EXISTS %s ON background_jobs`, updatePolicyIdent)); err != nil {
			t.Errorf("drop update policy %s: %v", updatePolicyIdent, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP POLICY IF EXISTS %s ON background_jobs`, selectPolicyIdent)); err != nil {
			t.Errorf("drop select policy %s: %v", selectPolicyIdent, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s`, dbIdent, ident)); err != nil {
			t.Errorf("revoke database privileges from %s: %v", roleName, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP OWNED BY %s`, ident)); err != nil {
			t.Errorf("drop owned by %s: %v", roleName, err)
		}
		if _, err := adminPool.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, ident)); err != nil {
			t.Errorf("drop role %s: %v", roleName, err)
		}
	})

	// Grant minimal privileges required for GDPR export:
	// - SELECT on exported tables, subquery parent tables, and schema_migrations
	// - SELECT/UPDATE on background_jobs (gdpr_export only) and gdpr_artifact_reservations
	// - INSERT on notifications for completion alerts
	readTableSet := make(map[string]struct{})
	for _, name := range gdprAllTableNames(gdprExportTables(), database.AllHealthTables()) {
		readTableSet[name] = struct{}{}
	}
	readTableSet["route_course_publications"] = struct{}{}
	readTableSet["schema_migrations"] = struct{}{}
	readTables := make([]string, 0, len(readTableSet))
	for name := range readTableSet {
		readTables = append(readTables, pgx.Identifier{"public", name}.Sanitize())
	}
	sort.Strings(readTables)

	for _, stmt := range []string{
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, dbIdent, ident),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, ident),
		fmt.Sprintf(`GRANT SELECT ON TABLE %s TO %s`, strings.Join(readTables, ", "), ident),
		fmt.Sprintf(`GRANT SELECT (id,user_id,tool_name,requested_at,completed_at,result_status) ON public.agent_audit_log TO %s`, ident),
		fmt.Sprintf(`GRANT SELECT, UPDATE ON TABLE public.background_jobs, public.gdpr_artifact_reservations TO %s`, ident),
		fmt.Sprintf(`GRANT INSERT ON TABLE public.notifications TO %s`, ident),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO %s`, ident),
		fmt.Sprintf(`CREATE POLICY %s ON background_jobs FOR SELECT TO %s USING (job_type = 'gdpr_export')`, selectPolicyIdent, ident),
		fmt.Sprintf(`CREATE POLICY %s ON background_jobs FOR UPDATE TO %s USING (job_type = 'gdpr_export') WITH CHECK (job_type = 'gdpr_export')`, updatePolicyIdent, ident),
		fmt.Sprintf(`CREATE POLICY %s ON notifications FOR INSERT TO %s WITH CHECK (data->'params'->>'jobType' = 'gdpr_export')`, notifyPolicyIdent, ident),
	} {
		if _, err := adminPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant/policy for %s (%s): %v", roleName, stmt, err)
		}
	}

	cfg, err := pgxpool.ParseConfig(adminDSN)
	if err != nil {
		t.Fatalf("parse admin DSN: %v", err)
	}
	cfg.ConnConfig.User = roleName
	cfg.ConnConfig.Password = password
	rlsPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect NOBYPASSRLS pool: %v", err)
	}
	// Registered AFTER role cleanup so LIFO closes client connections first.
	t.Cleanup(rlsPool.Close)
	return rlsPool
}

func readArtifactBytes(t *testing.T, ctx context.Context, store gdprartifacts.Store, ref gdprartifacts.ObjectRef) []byte {
	t.Helper()
	rc, err := store.Open(ctx, ref, nil)
	if err != nil {
		t.Fatalf("open artifact %s: %v", ref.Name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read artifact %s: %v", ref.Name, err)
	}
	return data
}

func readJSONFromZip(t *testing.T, zr *zip.Reader, name string, dst any) {
	t.Helper()
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", name, err)
		}
		defer rc.Close()
		raw, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read zip entry %s: %v", name, err)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatalf("unmarshal %s (%s): %v", name, raw, err)
		}
		return
	}
	t.Fatalf("zip entry %q not found", name)
}

func assertExportedRLSFiles(t *testing.T, zr *zip.Reader, ownerID string, seed gdprExportRLSTestSeed) {
	t.Helper()

	var rulesRows []map[string]any
	readJSONFromZip(t, zr, "data/automation_rules.json", &rulesRows)
	if len(rulesRows) != 1 || rulesRows[0]["name"] != seed.ruleName || rulesRows[0]["user_id"] != ownerID {
		t.Fatalf("automation_rules export = %#v, want 1 row for owner %s named %q", rulesRows, ownerID, seed.ruleName)
	}

	var accessRows []map[string]any
	readJSONFromZip(t, zr, "data/agent_accesses.json", &accessRows)
	if len(accessRows) != 1 || accessRows[0]["user_id"] != ownerID || accessRows[0]["kind"] != "assistant" {
		t.Fatalf("agent_accesses export = %#v, want 1 row for owner %s", accessRows, ownerID)
	}

	var trustRows []map[string]any
	readJSONFromZip(t, zr, "data/chat_write_trust.json", &trustRows)
	if len(trustRows) != 1 || trustRows[0]["user_id"] != ownerID || trustRows[0]["model_label"] != seed.modelLabel {
		t.Fatalf("chat_write_trust export = %#v, want 1 row for owner %s (%q)", trustRows, ownerID, seed.modelLabel)
	}

	var tagRows []map[string]any
	readJSONFromZip(t, zr, "data/tags.json", &tagRows)
	foundCustom := false
	for _, row := range tagRows {
		if row["user_id"] != ownerID {
			t.Fatalf("tags export leaked foreign user row: %#v", row)
		}
		if row["id"] == seed.customTagID && row["name"] == seed.tagName {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("tags export missing owner tag %s (%q): %#v", seed.customTagID, seed.tagName, tagRows)
	}

	var activityRows []map[string]any
	readJSONFromZip(t, zr, "data/activities.json", &activityRows)
	if len(activityRows) != 1 || activityRows[0]["id"] != seed.activityID || activityRows[0]["user_id"] != ownerID {
		t.Fatalf("activities export = %#v, want 1 row for owner %s (%s)", activityRows, ownerID, seed.activityID)
	}
}

func listRegularFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

func createGDPRExportRLSTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, display_name, timezone, email_verified, registration_source)
		VALUES ($1, $2, $3, 'Export RLS Test', 'UTC', true, 'test')`,
		id, "export_rls_"+id[:8], "export_rls_"+id[:8]+"@example.com")
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	return id
}

func rlsMetadataHasJSONKey(raw []byte, key string) bool {
	var obj map[string]json.RawMessage
	_ = json.Unmarshal(raw, &obj)
	_, ok := obj[key]
	return ok
}

func rlsArtifactRefByName(artifact gdprartifacts.Artifact, name string) (gdprartifacts.ObjectRef, error) {
	for _, ref := range artifact.Objects {
		if ref.Name == name {
			return ref, nil
		}
	}
	return gdprartifacts.ObjectRef{}, fmt.Errorf("artifact object %q not found", name)
}

func assertPendingExportCleanupState(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	jobID, wantStatus string,
	wantPending, wantReleased bool,
) {
	t.Helper()
	var status string
	var metadata []byte
	var released bool
	var committedBytes int64
	if err := pool.QueryRow(ctx, `
		SELECT j.status, COALESCE(j.metadata, '{}'::jsonb), r.released_at IS NOT NULL, r.committed_bytes
		FROM background_jobs j
		JOIN gdpr_artifact_reservations r ON r.job_id = j.id
		WHERE j.id = $1`, jobID,
	).Scan(&status, &metadata, &released, &committedBytes); err != nil {
		t.Fatalf("query cleanup state for %s: %v", jobID, err)
	}
	if status != wantStatus {
		t.Fatalf("job status = %q, want %q", status, wantStatus)
	}
	if rlsMetadataHasJSONKey(metadata, "artifact") {
		t.Fatalf("job metadata unexpectedly contains artifact: %s", metadata)
	}
	if gotPending := rlsMetadataHasJSONKey(metadata, pendingArtifactCleanupKey); gotPending != wantPending {
		t.Fatalf("pending_artifact_cleanup present = %v, want %v (metadata=%s)", gotPending, wantPending, metadata)
	}
	if released != wantReleased {
		t.Fatalf("reservation released = %v, want %v (committed_bytes=%d metadata=%s)", released, wantReleased, committedBytes, metadata)
	}
	if wantReleased && committedBytes != 0 {
		t.Fatalf("released reservation committed_bytes = %d, want 0", committedBytes)
	}
}

type rlsExportHookStore struct {
	gdprartifacts.Store
	failDeletePrefix  atomic.Bool
	createWriterCalls atomic.Int32
	deletePrefixCalls atomic.Int32
	onCreateWriter    func()
	onAfterCommit     func(gdprartifacts.ObjectSpec)
}

func (s *rlsExportHookStore) CreateWriter(ctx context.Context, spec gdprartifacts.ObjectSpec) (gdprartifacts.ObjectWriter, error) {
	s.createWriterCalls.Add(1)
	if s.onCreateWriter != nil {
		s.onCreateWriter()
	}
	w, err := s.Store.CreateWriter(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &rlsExportHookWriter{
		ObjectWriter:  w,
		spec:          spec,
		onAfterCommit: s.onAfterCommit,
	}, nil
}

func (s *rlsExportHookStore) DeletePrefix(ctx context.Context, prefix gdprartifacts.ArtifactPrefix) error {
	s.deletePrefixCalls.Add(1)
	if s.failDeletePrefix.Load() {
		return fmt.Errorf("injected delete prefix failure")
	}
	return s.Store.DeletePrefix(ctx, prefix)
}

type rlsExportHookWriter struct {
	gdprartifacts.ObjectWriter
	spec          gdprartifacts.ObjectSpec
	onAfterCommit func(gdprartifacts.ObjectSpec)
}

func (w *rlsExportHookWriter) Commit(ctx context.Context) (gdprartifacts.ObjectRef, error) {
	ref, err := w.ObjectWriter.Commit(ctx)
	if err != nil {
		return gdprartifacts.ObjectRef{}, err
	}
	if w.onAfterCommit != nil {
		w.onAfterCommit(w.spec)
	}
	return ref, nil
}

type rlsTestExportFile struct {
	zipPath  string
	fileName string
	fileType string
	data     []byte
	failed   bool
}

type rlsTestExportShadowFS struct {
	files []rlsTestExportFile
}

func (s *rlsTestExportShadowFS) StreamExportFiles(ctx context.Context, _ string, sink shadowfs.ExportFileSink) ([]string, error) {
	var failed []string
	for _, f := range s.files {
		if f.failed {
			failed = append(failed, f.zipPath)
			continue
		}
		if err := sink.AddExportFile(ctx, shadowfs.ExportFile{
			ZIPPath:   f.zipPath,
			FileName:  f.fileName,
			FileType:  f.fileType,
			SizeBytes: int64(len(f.data)),
			Modified:  time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC),
		}, bytes.NewReader(f.data)); err != nil {
			return failed, err
		}
	}
	return failed, nil
}

func (s *rlsTestExportShadowFS) StreamToZip(ctx context.Context, userID string, zw *zip.Writer) ([]string, error) {
	return s.StreamExportFiles(ctx, userID, shadowfs.NewZipExportFileSink(zw))
}

func (s *rlsTestExportShadowFS) DiskUsage(context.Context, string) (int64, error) {
	var total int64
	for _, f := range s.files {
		total += int64(len(f.data))
	}
	return total, nil
}

func (s *rlsTestExportShadowFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, nil
}
func (s *rlsTestExportShadowFS) Get(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (s *rlsTestExportShadowFS) Delete(context.Context, string, string) error   { return nil }
func (s *rlsTestExportShadowFS) DeleteAllForUser(context.Context, string) error { return nil }
func (s *rlsTestExportShadowFS) List(context.Context, string, *string) ([]shadowfs.FileRecord, error) {
	return nil, nil
}
func (s *rlsTestExportShadowFS) Resolve(context.Context, string, string) (shadowfs.ResolvedFile, error) {
	return shadowfs.ResolvedFile{}, nil
}
func (s *rlsTestExportShadowFS) Archive(context.Context, string, string, string) error { return nil }
func (s *rlsTestExportShadowFS) PutCompanion(context.Context, string, string, string, []byte) error {
	return nil
}
func (s *rlsTestExportShadowFS) GetCompanion(context.Context, string, string, string) ([]byte, error) {
	return nil, nil
}
func (s *rlsTestExportShadowFS) DeleteCompanions(context.Context, string, string) error { return nil }
func (s *rlsTestExportShadowFS) PutCompanionAt(context.Context, string, []byte) error   { return nil }
func (s *rlsTestExportShadowFS) GetCompanionAt(context.Context, string) ([]byte, error) {
	return nil, shadowfs.ErrNotFound
}
func (s *rlsTestExportShadowFS) DeleteCompanionAt(context.Context, string) error { return nil }

func TestOperationExportArchive(t *testing.T) {
	setup := testdb.Open(t)
	user := createGDPRExportRLSTestUser(t, setup)
	t.Cleanup(func() { _, _ = setup.Exec(context.Background(), "DELETE FROM users WHERE id=$1", user) })
	ctx := dbaccount.As(t.Context(), user)
	_, err := setup.Exec(ctx, `WITH access AS (
 INSERT INTO agent_accesses(user_id,kind,name,read_scopes) VALUES ($1,'external','Sample','[]') RETURNING id
 ), slots AS (
 INSERT INTO agent_audit_log(user_id,session_id,tool_call_id,tool_name,args,result_status,completed_at)
 SELECT $1,id,status,'sample','{}',status,CASE WHEN status='executed' THEN now() END
 FROM access CROSS JOIN unnest(ARRAY['pending','executed']) status RETURNING id,session_id,result_status
 )
 INSERT INTO agent_operations(audit_id,user_id,access_id,access_name,request_id,fingerprint,read_scopes,needs_approval,summary,expires_at,request,preview,preview_hash)
 SELECT id,$1,session_id,'Sample',result_status,'hash','{}',true,'Example',now()+interval '1 day',
 CASE WHEN result_status='pending' THEN 'private'::bytea END,
 CASE WHEN result_status='pending' THEN '{}'::jsonb END,
 CASE WHEN result_status='pending' THEN 'secret' END FROM slots`, user)
	if err != nil {
		t.Fatal(err)
	}
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	const path = "data/agent_operations.json"
	err = db.WithUserTx(ctx, user, func(tx pgx.Tx) error {
		cols, err := introspectColumns(ctx, tx, "agent_operations")
		if err != nil {
			return err
		}
		writeZipJSON(zw, "columns.json", columnsMapToExported(map[string][]columnInfo{"agent_operations": cols}))
		_, err = exportTable(ctx, zw, tx, path, "agent_operations", "user_id = $1", cols, user)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	readJSONFromZip(t, zr, path, &rows)
	if len(rows) != 2 {
		t.Fatal(len(rows))
	}
	var listed map[string][]string
	readJSONFromZip(t, zr, "columns.json", &listed)
	slices.Sort(listed["agent_operations"])
	for _, row := range rows {
		if names := slices.Sorted(maps.Keys(row)); !slices.Equal(names, listed["agent_operations"]) {
			t.Errorf("columns.json lists %v, the data have %v", listed["agent_operations"], names)
		}
		if row["state"] != row["request_id"] || row["tool_name"] != "sample" || row["requested_at"] == nil || (row["completed_at"] != nil) != (row["state"] == "executed") {
			t.Error("incomplete change history")
		}
		for _, name := range []string{"request", "preview", "preview_hash", "fingerprint", "has_request", "result_detail", "args"} {
			if _, ok := row[name]; ok {
				t.Errorf("unexpected field %s", name)
			}
		}
	}
}
