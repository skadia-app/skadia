package auth

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// TestGDPRExportNonSuperuserRLS verifies that both single-ZIP and multipart
// GDPR exports establish app.current_user_id inside their read-only snapshot
// transaction so FORCE ROW LEVEL SECURITY tables (automation_rules,
// chat_user_preferences, chat_write_trust) export completely under a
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
		forceRLSTables := []string{"automation_rules", "chat_user_preferences", "chat_write_trust"}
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
		INSERT INTO chat_user_preferences (user_id, chat_expose_document_extracted_data, chat_write_tools_enabled, chat_allowed_write_tools)
		VALUES ($1, true, true, '["create_tag"]'::jsonb)
	`, userID); err != nil {
		t.Fatalf("seed chat_user_preferences (%s): %v", prefix, err)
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

	t.Cleanup(func() {
		cleanupCtx := context.Background()
		if _, err := adminPool.Exec(cleanupCtx,
			`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE usename = $1 AND pid <> pg_backend_pid()`,
			roleName,
		); err != nil {
			t.Errorf("terminate backends for %s: %v", roleName, err)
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
		fmt.Sprintf(`GRANT SELECT, UPDATE ON TABLE public.background_jobs, public.gdpr_artifact_reservations TO %s`, ident),
		fmt.Sprintf(`GRANT INSERT ON TABLE public.notifications TO %s`, ident),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO %s`, ident),
		fmt.Sprintf(`CREATE POLICY %s ON background_jobs FOR SELECT TO %s USING (job_type = 'gdpr_export')`, selectPolicyIdent, ident),
		fmt.Sprintf(`CREATE POLICY %s ON background_jobs FOR UPDATE TO %s USING (job_type = 'gdpr_export') WITH CHECK (job_type = 'gdpr_export')`, updatePolicyIdent, ident),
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

	var prefRows []map[string]any
	readJSONFromZip(t, zr, "data/chat_user_preferences.json", &prefRows)
	if len(prefRows) != 1 || prefRows[0]["user_id"] != ownerID {
		t.Fatalf("chat_user_preferences export = %#v, want 1 row for owner %s", prefRows, ownerID)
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
