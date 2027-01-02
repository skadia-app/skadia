package dataimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func openTagRestoreTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

// openRestrictedTagRestorePool opens a pool whose connections run under a
// temporary NOSUPERUSER NOBYPASSRLS role that inherits table ownership from
// the schema owner. Non-forced RLS tables behave like a production non-superuser
// application owner role, while FORCE ROW LEVEL SECURITY tables
// (agent_accesses, automation_rules, chat_write_trust, agent_audit_log)
// strictly enforce app.current_user_id policies.
func openRestrictedTagRestorePool(t *testing.T, adminPool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	var tableOwner string
	if err := adminPool.QueryRow(ctx, `
		SELECT pg_get_userbyid(relowner)
		FROM pg_class
		WHERE relnamespace = 'public'::regnamespace
		  AND relname = 'agent_accesses'
	`).Scan(&tableOwner); err != nil {
		t.Fatalf("resolve table owner for restricted pool: %v", err)
	}

	roleName := "di_nobypass_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := adminPool.Exec(ctx, `CREATE ROLE `+pgx.Identifier{roleName}.Sanitize()+` NOLOGIN INHERIT NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatalf("create restricted role %s: %v", roleName, err)
	}
	if _, err := adminPool.Exec(ctx, `GRANT `+pgx.Identifier{tableOwner}.Sanitize()+` TO `+pgx.Identifier{roleName}.Sanitize()); err != nil {
		_, _ = adminPool.Exec(context.Background(), `DROP ROLE IF EXISTS `+pgx.Identifier{roleName}.Sanitize())
		t.Fatalf("grant owner %s to restricted role %s: %v", tableOwner, roleName, err)
	}

	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), `DROP ROLE IF EXISTS `+pgx.Identifier{roleName}.Sanitize())
		t.Fatalf("parse test DSN: %v", err)
	}
	cfg.AfterConnect = func(connCtx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(connCtx, `SET ROLE `+pgx.Identifier{roleName}.Sanitize())
		return err
	}

	restrictedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), `DROP ROLE IF EXISTS `+pgx.Identifier{roleName}.Sanitize())
		t.Fatalf("open restricted pool: %v", err)
	}
	t.Cleanup(func() {
		restrictedPool.Close()
		_, _ = adminPool.Exec(context.Background(), `DROP ROLE IF EXISTS `+pgx.Identifier{roleName}.Sanitize())
	})

	var isSuper string
	var bypassRLS bool
	if err := restrictedPool.QueryRow(ctx, `
		SELECT current_setting('is_superuser'),
		       (SELECT rolbypassrls FROM pg_roles WHERE rolname = current_user)
	`).Scan(&isSuper, &bypassRLS); err != nil {
		t.Fatalf("verify restricted role attributes: %v", err)
	}
	if isSuper != "off" || bypassRLS {
		t.Fatalf("restricted role must be NOSUPERUSER NOBYPASSRLS, got is_superuser=%q rolbypassrls=%v", isSuper, bypassRLS)
	}
	return restrictedPool
}

func createTagRestoreTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	email := fmt.Sprintf("tagrestore-%s@example.com", id[:8])
	username := fmt.Sprintf("tagrestore_%s", id[:8])
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, display_name, timezone, is_active, email_verified, registration_source)
		VALUES ($1, $2, $3, 'Tag Restore User', 'UTC', true, true, 'test')
	`, id, username, email); err != nil {
		t.Fatalf("createTagRestoreTestUser: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func currentMigrationForTagRestore(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var v int
	if err := pool.QueryRow(context.Background(), `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return v
}

type tagRestoreZipOpts struct {
	sourceUserID        string
	schemaMigration     int
	columns             map[string][]string
	tags                []map[string]any
	activities          []map[string]any
	activityTags        []map[string]any
	activityTagRemovals []map[string]any
	automationRules     []map[string]any
}

func buildTagRestoreZip(t *testing.T, opts tagRestoreZipOpts) string {
	t.Helper()
	if opts.sourceUserID == "" {
		opts.sourceUserID = uuid.NewString()
	}
	zipPath := filepath.Join(t.TempDir(), "backup.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)

	writeJSON := func(name string, payload any) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}

	manifest := map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": opts.schemaMigration,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
		"user_id":          opts.sourceUserID,
	}
	writeJSON("manifest.json", manifest)
	if len(opts.columns) > 0 {
		writeJSON("columns.json", opts.columns)
	}
	if opts.tags != nil {
		writeJSON("data/tags.json", opts.tags)
	}
	if opts.activities != nil {
		writeJSON("data/activities.json", opts.activities)
	}
	if opts.activityTags != nil {
		writeJSON("data/activity_tags.json", opts.activityTags)
	}
	if opts.activityTagRemovals != nil {
		writeJSON("data/activity_tag_removals.json", opts.activityTagRemovals)
	}
	if opts.automationRules != nil {
		writeJSON("data/automation_rules.json", opts.automationRules)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
	return zipPath
}

type tagRestoreExportFile struct {
	zipPath string
	data    []byte
}

type tagRestoreTestShadowFS struct {
	mu    sync.Mutex
	files []tagRestoreExportFile
}

func (s *tagRestoreTestShadowFS) Put(_ context.Context, _ shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{ID: uuid.NewString()}, nil
}

func (s *tagRestoreTestShadowFS) Get(_ context.Context, _, _ string) (io.ReadCloser, error) {
	return nil, shadowfs.ErrNotFound
}

func (s *tagRestoreTestShadowFS) Delete(_ context.Context, _, _ string) error { return nil }
func (s *tagRestoreTestShadowFS) CheckFile(context.Context, string, string, int64) (shadowfs.FileState, error) {
	return shadowfs.FileMissing, errors.New("not implemented")
}

func (s *tagRestoreTestShadowFS) DeleteAllForUser(_ context.Context, _ string) error { return nil }
func (s *tagRestoreTestShadowFS) List(_ context.Context, _ string, _ *string) ([]shadowfs.FileRecord, error) {
	return nil, nil
}

func (s *tagRestoreTestShadowFS) StreamExportFiles(ctx context.Context, _ string, sink shadowfs.ExportFileSink) ([]string, error) {
	s.mu.Lock()
	files := append([]tagRestoreExportFile(nil), s.files...)
	s.mu.Unlock()
	now := time.Now().UTC()
	for _, f := range files {
		if err := sink.AddExportFile(ctx, shadowfs.ExportFile{
			ZIPPath:   "files/" + strings.TrimPrefix(f.zipPath, "files/"),
			FileName:  filepath.Base(f.zipPath),
			FileType:  "activity",
			SizeBytes: int64(len(f.data)),
			Modified:  now,
		}, bytes.NewReader(f.data)); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (s *tagRestoreTestShadowFS) StreamToZip(ctx context.Context, userID string, zw *zip.Writer) ([]string, error) {
	return s.StreamExportFiles(ctx, userID, shadowfs.NewZipExportFileSink(zw))
}

func (s *tagRestoreTestShadowFS) Resolve(_ context.Context, _, _ string) (shadowfs.ResolvedFile, error) {
	return shadowfs.ResolvedFile{}, shadowfs.ErrNotFound
}

func (s *tagRestoreTestShadowFS) DiskUsage(_ context.Context, _ string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for _, f := range s.files {
		total += int64(len(f.data))
	}
	return total, nil
}

func (s *tagRestoreTestShadowFS) Archive(_ context.Context, _, _, _ string) error { return nil }
func (s *tagRestoreTestShadowFS) PutCompanion(_ context.Context, _, _, _ string, _ []byte) error {
	return nil
}
func (s *tagRestoreTestShadowFS) GetCompanion(_ context.Context, _, _, _ string) ([]byte, error) {
	return nil, shadowfs.ErrNotFound
}
func (s *tagRestoreTestShadowFS) DeleteCompanions(_ context.Context, _, _ string) error { return nil }
func (s *tagRestoreTestShadowFS) PutCompanionAt(_ context.Context, _ string, _ []byte) error {
	return nil
}
func (s *tagRestoreTestShadowFS) GetCompanionAt(_ context.Context, _ string) ([]byte, error) {
	return nil, shadowfs.ErrNotFound
}
func (s *tagRestoreTestShadowFS) DeleteCompanionAt(_ context.Context, _ string) error { return nil }

var _ shadowfs.ShadowFS = (*tagRestoreTestShadowFS)(nil)

// runTagRestoreImport imports an archive in the strict mode, unless the test
// has a pool with a role of its own.
func runTagRestoreImport(t *testing.T, pool *pgxpool.Pool, targetUserID string, src dataimport.Source, onProgress func(dataimport.ProgressEvent)) *dataimport.ImportResult {
	t.Helper()
	eng := &dataimport.Engine{
		DB:       pool,
		ShadowFS: &tagRestoreTestShadowFS{},
	}
	if pool == testdb.Open(t) {
		eng.DB, eng.Accounts = strict.Open(t)
	}
	res, err := eng.RunImport(dbaccount.As(context.Background(), targetUserID), dataimport.ImportInput{
		Source:       src,
		TargetUserID: targetUserID,
		OnProgress:   onProgress,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if res.EntitiesFailed != 0 {
		t.Fatalf("RunImport EntitiesFailed = %d, errors = %+v", res.EntitiesFailed, res.Errors)
	}
	return res
}

func TestImportTagIdentitySystemCodeAndExplicitNull(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	t.Run("modern_backup_preserves_explicit_null_system_code_independently", func(t *testing.T) {
		targetUserID := createTagRestoreTestUser(t, pool)
		if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
			t.Fatalf("EnsureSystemArtifacts: %v", err)
		}

		var localFrostID, localLiftID, localIndoorID, origLiftColor string
		if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'frost'`, targetUserID).Scan(&localFrostID); err != nil {
			t.Fatalf("query local frost tag: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT id::text, color FROM tags WHERE user_id = $1 AND system_code = 'lift'`, targetUserID).Scan(&localLiftID, &origLiftColor); err != nil {
			t.Fatalf("query local lift tag: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_indoor'`, targetUserID).Scan(&localIndoorID); err != nil {
			t.Fatalf("query local indoor tag: %v", err)
		}

		srcUser := uuid.NewString()
		oldFrostID := uuid.NewString()
		oldUncodedFrostSysID := uuid.NewString()
		oldCustomLiftID := uuid.NewString()
		oldIndoorID := uuid.NewString()
		oldActID := uuid.NewString()

		zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
			sourceUserID:    srcUser,
			schemaMigration: schemaMig,
			columns: map[string][]string{
				"tags":          {"id", "user_id", "name", "color", "text_color", "description", "category", "is_system", "system_code", "activity_count", "has_automation"},
				"activities":    {"id", "user_id", "title", "sport_type", "started_at", "moving_time_s", "distance_m", "is_indoor", "tags"},
				"activity_tags": {"activity_id", "tag_id", "assigned_by"},
			},
			tags: []map[string]any{
				{
					"id": oldFrostID, "user_id": srcUser, "name": "Kälte",
					"color": "#0EA5E9", "text_color": "#082F49", "description": "Custom cold tag",
					"category": "system", "is_system": true, "system_code": "frost",
					"activity_count": 99, "has_automation": true,
				},
				{
					// Explicit null system_code on a modern backup row with is_system=true:
					// must NOT collapse into local coded frost tag.
					"id": oldUncodedFrostSysID, "user_id": srcUser, "name": "Frost",
					"color": "#F59E0B", "text_color": "#111827", "description": "Uncoded system row",
					"category": "system", "is_system": true, "system_code": nil,
					"activity_count": 42, "has_automation": false,
				},
				{
					"id": oldCustomLiftID, "user_id": srcUser, "name": "Lift",
					"color": "#EF4444", "text_color": "#FFFFFF", "description": "User lift tag",
					"category": "custom", "is_system": false, "system_code": nil,
					"activity_count": 15, "has_automation": false,
				},
				{
					"id": oldIndoorID, "user_id": srcUser, "name": "Indoor",
					"color": "#3B82F6", "text_color": "#FFFFFF", "description": nil,
					"category": "system", "is_system": true, "system_code": "is_indoor",
					"activity_count": 7, "has_automation": true,
				},
			},
			activities: []map[string]any{
				{
					"id": oldActID, "user_id": srcUser, "title": "Cold Indoor Lift",
					"sport_type": "running", "started_at": "2026-06-01T08:00:00Z",
					"moving_time_s": 1800, "distance_m": 5000.0,
					"is_indoor": true,
					"tags":      []any{"Kälte", "Lift", "Indoor"},
				},
			},
			activityTags: []map[string]any{
				{"activity_id": strings.ToUpper(oldActID), "tag_id": strings.ToUpper(oldFrostID), "assigned_by": "rule"},
				{"activity_id": oldActID, "tag_id": oldCustomLiftID, "assigned_by": "manual"},
				// Collides with Phase 5 trigger-created (activity_id, localIndoorID, 'trigger') junction;
				// must upsert and preserve 'manual' provenance.
				{"activity_id": oldActID, "tag_id": oldIndoorID, "assigned_by": "manual"},
			},
		})

		src, err := dataimport.NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()
		runTagRestoreImport(t, pool, targetUserID, src, nil)

		// 1. Local coded frost tag kept local name and adopted presentation + one activity.
		var frostName, frostColor, frostText, frostDesc string
		var frostCount int
		if err := pool.QueryRow(ctx,
			`SELECT name, color, text_color, COALESCE(description, ''), (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE id = $1`,
			localFrostID,
		).Scan(&frostName, &frostColor, &frostText, &frostDesc, &frostCount); err != nil {
			t.Fatalf("query frost tag: %v", err)
		}
		if frostName != "Frost" || frostColor != "#0EA5E9" || frostText != "#082F49" || frostDesc != "Custom cold tag" || frostCount != 1 {
			t.Fatalf("frost tag = (%q, %q, %q, %q, count=%d), want (Frost, #0EA5E9, #082F49, Custom cold tag, count=1)",
				frostName, frostColor, frostText, frostDesc, frostCount)
		}

		// 2. Uncoded system row with explicit system_code: null survived independently (disambiguated, system_code IS NULL, no activity).
		var uncodedID, uncodedColor string
		var uncodedCode *string
		var uncodedCount int
		if err := pool.QueryRow(ctx,
			`SELECT id::text, color, system_code, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE user_id = $1 AND name = 'Frost (Import)' AND is_system = true`,
			targetUserID,
		).Scan(&uncodedID, &uncodedColor, &uncodedCode, &uncodedCount); err != nil {
			t.Fatalf("query uncoded system tag Frost (Import): %v", err)
		}
		if uncodedID == localFrostID || uncodedCode != nil || uncodedColor != "#F59E0B" || uncodedCount != 0 {
			t.Fatalf("uncoded system tag = (id=%s color=%q code=%v count=%d)", uncodedID, uncodedColor, uncodedCode, uncodedCount)
		}

		// 3. Local system Lift untouched; custom Lift disambiguated to "Lift (Import)" with one activity.
		var liftColorAfter string
		if err := pool.QueryRow(ctx, `SELECT color FROM tags WHERE id = $1`, localLiftID).Scan(&liftColorAfter); err != nil {
			t.Fatalf("query local lift tag: %v", err)
		}
		if liftColorAfter != origLiftColor {
			t.Fatalf("local system Lift color changed: got %q, want %q", liftColorAfter, origLiftColor)
		}
		var customLiftCount int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`, targetUserID).Scan(&customLiftCount); err != nil {
			t.Fatalf("query custom Lift (Import): %v", err)
		}
		if customLiftCount != 1 {
			t.Fatalf("activities of custom Lift (Import) = %d, want 1", customLiftCount)
		}

		// 4. Activity tags rewritten and indoor junction provenance preserved as 'manual'.
		var actID string
		var actTags []string
		if err := pool.QueryRow(ctx, `SELECT id::text, tags FROM activities WHERE user_id = $1 AND title = 'Cold Indoor Lift'`, targetUserID).Scan(&actID, &actTags); err != nil {
			t.Fatalf("query activity: %v", err)
		}
		if !slices.Contains(actTags, "Frost") || !slices.Contains(actTags, "Lift (Import)") || !slices.Contains(actTags, "Indoor") || slices.Contains(actTags, "Kälte") || slices.Contains(actTags, "Lift") {
			t.Fatalf("activities.tags = %v, want [Frost, Lift (Import), Indoor]", actTags)
		}
		var indoorAssignedBy string
		if err := pool.QueryRow(ctx, `SELECT assigned_by FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, actID, localIndoorID).Scan(&indoorAssignedBy); err != nil {
			t.Fatalf("query indoor junction: %v", err)
		}
		if indoorAssignedBy != "manual" {
			t.Fatalf("indoor activity_tags.assigned_by = %q, want \"manual\"", indoorAssignedBy)
		}
	})

	t.Run("legacy_backup_without_system_code_column_derives_code_from_name", func(t *testing.T) {
		targetUserID := createTagRestoreTestUser(t, pool)
		if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
			t.Fatalf("EnsureSystemArtifacts: %v", err)
		}
		var localFrostID string
		if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'frost'`, targetUserID).Scan(&localFrostID); err != nil {
			t.Fatalf("query local frost tag: %v", err)
		}

		srcUser := uuid.NewString()
		zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
			sourceUserID:    srcUser,
			schemaMigration: schemaMig,
			columns: map[string][]string{
				// Legacy schema: no system_code column at all.
				"tags": {"id", "user_id", "name", "color", "text_color", "description", "category", "is_system"},
			},
			tags: []map[string]any{
				{
					"id": uuid.NewString(), "user_id": srcUser, "name": "Frost",
					"color": "#0284C7", "text_color": "#E0F2FE", "description": "Legacy frost description",
					"category": "system", "is_system": true,
				},
			},
		})
		src, err := dataimport.NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()
		runTagRestoreImport(t, pool, targetUserID, src, nil)

		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tags WHERE user_id = $1 AND name LIKE 'Frost%'`, targetUserID).Scan(&count); err != nil {
			t.Fatalf("count Frost tags: %v", err)
		}
		if count != 1 {
			t.Fatalf("expected legacy Frost to merge into existing coded frost tag, got %d Frost%% rows", count)
		}
		var color, desc string
		if err := pool.QueryRow(ctx, `SELECT color, COALESCE(description, '') FROM tags WHERE id = $1`, localFrostID).Scan(&color, &desc); err != nil {
			t.Fatalf("query frost tag: %v", err)
		}
		if color != "#0284C7" || desc != "Legacy frost description" {
			t.Fatalf("legacy frost presentation = (%q, %q), want (#0284C7, Legacy frost description)", color, desc)
		}
	})
}

func TestImportPhase5VanishedMappedTagIDOmitted(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	schemaMig := currentMigrationForTagRestore(t, pool)
	targetUserID := createTagRestoreTestUser(t, pool)

	srcUser := uuid.NewString()
	oldKeepID := uuid.NewString()
	oldVanishedID := uuid.NewString()
	oldActMixedID := uuid.NewString()
	oldActOnlyVanishedID := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":          {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"activities":    {"id", "user_id", "title", "sport_type", "started_at", "tags"},
			"activity_tags": {"activity_id", "tag_id", "assigned_by"},
		},
		tags: []map[string]any{
			{"id": oldKeepID, "user_id": srcUser, "name": "KeepTag", "color": "#10B981", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldVanishedID, "user_id": srcUser, "name": "VanishedTag", "color": "#EF4444", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		activities: []map[string]any{
			{
				"id": oldActMixedID, "user_id": srcUser, "title": "Mixed Vanished Activity",
				"sport_type": "running", "started_at": "2026-06-12T08:00:00Z",
				"tags": []any{"VanishedTag", "KeepTag", "NeverMappedFreeform"},
			},
			{
				"id": oldActOnlyVanishedID, "user_id": srcUser, "title": "Only Vanished Activity",
				"sport_type": "running", "started_at": "2026-06-12T09:00:00Z",
				"tags": []any{"VanishedTag"},
			},
		},
		activityTags: []map[string]any{
			{"activity_id": oldActMixedID, "tag_id": oldKeepID, "assigned_by": "manual"},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()

	mutated := false
	runTagRestoreImport(t, pool, targetUserID, src, func(ev dataimport.ProgressEvent) {
		if mutated || ev.Phase != 5 {
			return
		}
		mutated = true
		if _, err := pool.Exec(ctx, `DELETE FROM tags WHERE user_id = $1 AND name = 'VanishedTag'`, targetUserID); err != nil {
			t.Fatalf("delete VanishedTag before phase 5: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE tags SET name = 'KeepTagLive' WHERE user_id = $1 AND name = 'KeepTag'`, targetUserID); err != nil {
			t.Fatalf("rename KeepTag before phase 5: %v", err)
		}
	})
	if !mutated {
		t.Fatalf("expected Phase 5 progress callback to run mid-import mutation")
	}

	var mixedTags, onlyVanishedTags []string
	if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Mixed Vanished Activity'`, targetUserID).Scan(&mixedTags); err != nil {
		t.Fatalf("query mixed activity: %v", err)
	}
	if !slices.Equal(mixedTags, []string{"KeepTagLive", "NeverMappedFreeform"}) {
		t.Fatalf("mixed activity tags = %v, want [KeepTagLive NeverMappedFreeform]", mixedTags)
	}

	if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Only Vanished Activity'`, targetUserID).Scan(&onlyVanishedTags); err != nil {
		t.Fatalf("query only-vanished activity: %v", err)
	}
	if len(onlyVanishedTags) != 0 {
		t.Fatalf("only-vanished activity tags = %v, want empty []", onlyVanishedTags)
	}
}

func TestImportLegacyAutoWettkampfConsolidatesIntoRaceSystemTag(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	const raceAnalyticsCountQuery = `
		SELECT COUNT(*)
		FROM activities a
		WHERE a.user_id = $1
		  AND a.id IN (
		      SELECT at_r.activity_id
		      FROM activity_tags at_r
		      JOIN tags t_r ON at_r.tag_id = t_r.id
		      WHERE t_r.system_code = 'race' AND t_r.user_id = a.user_id AND t_r.is_system = true
		  )`

	t.Run("pre_column_auto_wettkampf_consolidates_into_race_and_matches_is_race_analytics", func(t *testing.T) {
		targetUserID := createTagRestoreTestUser(t, pool)
		if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
			t.Fatalf("EnsureSystemArtifacts: %v", err)
		}

		var localRaceID string
		if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'race' AND is_system = true`, targetUserID).Scan(&localRaceID); err != nil {
			t.Fatalf("query seeded race tag: %v", err)
		}

		srcUser := uuid.NewString()
		oldRaceTagID := uuid.NewString()
		oldActID := uuid.NewString()

		zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
			sourceUserID:    srcUser,
			schemaMigration: schemaMig,
			columns: map[string][]string{
				// Pre-000441 schema: system_code column omitted completely.
				"tags":          {"id", "user_id", "name", "color", "text_color", "description", "category", "is_system", "is_auto"},
				"activities":    {"id", "user_id", "title", "sport_type", "started_at", "tags"},
				"activity_tags": {"activity_id", "tag_id", "assigned_by"},
			},
			tags: []map[string]any{
				{
					"id": oldRaceTagID, "user_id": srcUser, "name": "Wettkampf",
					"color": "#DC2626", "text_color": "#FFFFFF", "description": "Legacy auto race tag",
					"category": "custom", "is_system": false, "is_auto": true,
				},
			},
			activities: []map[string]any{
				{
					"id": oldActID, "user_id": srcUser, "title": "Legacy City Marathon",
					"sport_type": "running", "started_at": "2026-06-14T08:00:00Z",
					"tags": []any{"Wettkampf"},
				},
			},
			activityTags: []map[string]any{
				{"activity_id": oldActID, "tag_id": oldRaceTagID, "assigned_by": "auto"},
			},
		})

		src, err := dataimport.NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()
		runTagRestoreImport(t, pool, targetUserID, src, nil)

		var totalWettkampfTags int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tags WHERE user_id = $1 AND name LIKE 'Wettkampf%'`, targetUserID).Scan(&totalWettkampfTags); err != nil {
			t.Fatalf("count Wettkampf tags: %v", err)
		}
		if totalWettkampfTags != 1 {
			t.Fatalf("Wettkampf%% tag count = %d, want 1 (must consolidate into seeded race tag without custom duplicate)", totalWettkampfTags)
		}

		var raceColor, raceDesc string
		var raceCount int
		if err := pool.QueryRow(ctx, `SELECT color, COALESCE(description, ''), (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE id = $1`, localRaceID).Scan(&raceColor, &raceDesc, &raceCount); err != nil {
			t.Fatalf("query consolidated race tag: %v", err)
		}
		if raceColor != "#DC2626" || raceDesc != "Legacy auto race tag" || raceCount != 1 {
			t.Fatalf("consolidated race tag = (color=%q desc=%q count=%d), want (#DC2626, Legacy auto race tag, 1)", raceColor, raceDesc, raceCount)
		}

		var actTags []string
		if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Legacy City Marathon'`, targetUserID).Scan(&actTags); err != nil {
			t.Fatalf("query imported race activity: %v", err)
		}
		if !slices.Equal(actTags, []string{"Wettkampf"}) {
			t.Fatalf("activities.tags = %v, want [Wettkampf]", actTags)
		}

		var raceAnalyticsMatches int
		if err := pool.QueryRow(ctx, raceAnalyticsCountQuery, targetUserID).Scan(&raceAnalyticsMatches); err != nil {
			t.Fatalf("query is_race=true analytics count: %v", err)
		}
		if raceAnalyticsMatches != 1 {
			t.Fatalf("is_race=true analytics matches = %d, want 1", raceAnalyticsMatches)
		}
	})

	t.Run("explicit_null_system_code_auto_wettkampf_stays_custom_and_excluded_from_race_analytics", func(t *testing.T) {
		targetUserID := createTagRestoreTestUser(t, pool)
		if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
			t.Fatalf("EnsureSystemArtifacts: %v", err)
		}

		var localRaceID, origRaceColor string
		if err := pool.QueryRow(ctx, `SELECT id::text, color FROM tags WHERE user_id = $1 AND system_code = 'race' AND is_system = true`, targetUserID).Scan(&localRaceID, &origRaceColor); err != nil {
			t.Fatalf("query seeded race tag: %v", err)
		}

		srcUser := uuid.NewString()
		oldCustomRaceID := uuid.NewString()
		oldActID := uuid.NewString()

		zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
			sourceUserID:    srcUser,
			schemaMigration: schemaMig,
			columns: map[string][]string{
				"tags":          {"id", "user_id", "name", "color", "text_color", "description", "category", "is_system", "is_auto", "system_code"},
				"activities":    {"id", "user_id", "title", "sport_type", "started_at", "tags"},
				"activity_tags": {"activity_id", "tag_id", "assigned_by"},
			},
			tags: []map[string]any{
				{
					"id": oldCustomRaceID, "user_id": srcUser, "name": "Wettkampf",
					"color": "#F97316", "text_color": "#FFFFFF", "description": "Explicit custom Wettkampf",
					"category": "custom", "is_system": false, "is_auto": true, "system_code": nil,
				},
			},
			activities: []map[string]any{
				{
					"id": oldActID, "user_id": srcUser, "title": "Explicit Null Custom Activity",
					"sport_type": "running", "started_at": "2026-06-14T10:00:00Z",
					"tags": []any{"Wettkampf"},
				},
			},
			activityTags: []map[string]any{
				{"activity_id": oldActID, "tag_id": oldCustomRaceID, "assigned_by": "manual"},
			},
		})

		src, err := dataimport.NewZipSource(zipPath)
		if err != nil {
			t.Fatalf("NewZipSource: %v", err)
		}
		defer src.Close()
		runTagRestoreImport(t, pool, targetUserID, src, nil)

		// Seeded race tag must remain untouched.
		var raceColorAfter string
		var raceCountAfter int
		if err := pool.QueryRow(ctx, `SELECT color, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE id = $1`, localRaceID).Scan(&raceColorAfter, &raceCountAfter); err != nil {
			t.Fatalf("query seeded race tag after import: %v", err)
		}
		if raceColorAfter != origRaceColor || raceCountAfter != 0 {
			t.Fatalf("seeded race tag changed = (color=%q count=%d), want (color=%q count=0)", raceColorAfter, raceCountAfter, origRaceColor)
		}

		// Explicit system_code: null row must remain custom and disambiguated.
		var customID string
		var customCode *string
		var customCount int
		if err := pool.QueryRow(ctx, `
			SELECT id::text, system_code, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id)
			FROM tags WHERE user_id = $1 AND name = 'Wettkampf (Import)' AND is_system = false
		`, targetUserID).Scan(&customID, &customCode, &customCount); err != nil {
			t.Fatalf("query disambiguated custom Wettkampf (Import): %v", err)
		}
		if customID == localRaceID || customCode != nil || customCount != 1 {
			t.Fatalf("custom Wettkampf (Import) = (id=%s code=%v count=%d)", customID, customCode, customCount)
		}

		var actTags []string
		if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Explicit Null Custom Activity'`, targetUserID).Scan(&actTags); err != nil {
			t.Fatalf("query custom activity: %v", err)
		}
		if !slices.Equal(actTags, []string{"Wettkampf (Import)"}) {
			t.Fatalf("activities.tags = %v, want [Wettkampf (Import)]", actTags)
		}

		var raceAnalyticsMatches int
		if err := pool.QueryRow(ctx, raceAnalyticsCountQuery, targetUserID).Scan(&raceAnalyticsMatches); err != nil {
			t.Fatalf("query is_race=true analytics count: %v", err)
		}
		if raceAnalyticsMatches != 0 {
			t.Fatalf("is_race=true analytics matches = %d, want 0 (explicit null must stay custom)", raceAnalyticsMatches)
		}
	})
}

func TestImportUsedSeededRecommendedRulesProtected(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}
	db.SeedRecommendedRules(ctx, targetUserID)

	evalTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var intervallID, einkehrID, grenzID string
	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Intervalltraining' AND is_system = false`, targetUserID).Scan(&intervallID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Mit Einkehr' AND is_system = false`, targetUserID).Scan(&einkehrID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Grenzquerung' AND is_system = false`, targetUserID).Scan(&grenzID); err != nil {
			return err
		}
		// Rule 1: unmodified default definition, ONLY times_applied > 0 (last_evaluated_at remains NULL).
		if _, err := tx.Exec(ctx, `UPDATE automation_rules SET times_applied = 3, last_evaluated_at = NULL WHERE id = $1 AND user_id = $2`, intervallID, targetUserID); err != nil {
			return err
		}
		// Rule 2: unmodified default definition, ONLY last_evaluated_at != NULL (times_applied remains 0).
		if _, err := tx.Exec(ctx, `UPDATE automation_rules SET times_applied = 0, last_evaluated_at = $3 WHERE id = $1 AND user_id = $2`, einkehrID, targetUserID, evalTime); err != nil {
			return err
		}
		// Rule 3 ("Grenzquerung"): completely unused and unmodified -> must be replaced by backup.
		return nil
	}); err != nil {
		t.Fatalf("prepare seeded recommended rules: %v", err)
	}

	srcUser := uuid.NewString()
	oldMarathonID := uuid.NewString()
	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"automation_rules": {"id", "user_id", "name", "is_system", "is_active", "priority", "conditions", "conditions_logic", "actions", "branches", "trigger_event", "stop_on_match", "apply_retroactively"},
		},
		tags: []map[string]any{
			{"id": oldMarathonID, "user_id": srcUser, "name": "Marathon", "color": "#D97706", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		automationRules: []map[string]any{
			{
				"id": uuid.NewString(), "user_id": srcUser, "name": "Intervalltraining",
				"is_system": false, "is_active": false, "priority": 91,
				"conditions":          []any{map[string]any{"field": "sport_type", "op": "eq", "value": "running"}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldMarathonID}}},
				"branches":            nil,
				"trigger_event":       "on_import",
				"stop_on_match":       true,
				"apply_retroactively": false,
			},
			{
				"id": uuid.NewString(), "user_id": srcUser, "name": "Mit Einkehr",
				"is_system": false, "is_active": false, "priority": 92,
				"conditions":          []any{map[string]any{"field": "sport_type", "op": "eq", "value": "cycling"}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldMarathonID}}},
				"branches":            nil,
				"trigger_event":       "on_import",
				"stop_on_match":       true,
				"apply_retroactively": false,
			},
			{
				"id": uuid.NewString(), "user_id": srcUser, "name": "Grenzquerung",
				"is_system": false, "is_active": true, "priority": 67,
				"conditions":          []any{map[string]any{"field": "border_crossing_count", "op": "gt", "value": 1}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldMarathonID}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()
	runTagRestoreImport(t, pool, targetUserID, src, nil)

	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		var prio, timesApplied int
		var active bool
		var lastEval *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT priority, is_active, times_applied, last_evaluated_at
			FROM automation_rules WHERE id = $1
		`, intervallID).Scan(&prio, &active, &timesApplied, &lastEval); err != nil {
			return err
		}
		if prio != 40 || !active || timesApplied != 3 || lastEval != nil {
			t.Fatalf("used-only-by-count Intervalltraining was modified: (prio=%d active=%v times_applied=%d last_eval=%v), want (40, true, 3, nil)",
				prio, active, timesApplied, lastEval)
		}

		if err := tx.QueryRow(ctx, `
			SELECT priority, is_active, times_applied, last_evaluated_at
			FROM automation_rules WHERE id = $1
		`, einkehrID).Scan(&prio, &active, &timesApplied, &lastEval); err != nil {
			return err
		}
		if prio != 50 || !active || timesApplied != 0 || lastEval == nil || !lastEval.UTC().Equal(evalTime) {
			t.Fatalf("used-only-by-last_evaluated_at Mit Einkehr was modified: (prio=%d active=%v times_applied=%d last_eval=%v), want (50, true, 0, %v)",
				prio, active, timesApplied, lastEval, evalTime)
		}

		if err := tx.QueryRow(ctx, `SELECT priority, is_active FROM automation_rules WHERE id = $1`, grenzID).Scan(&prio, &active); err != nil {
			return err
		}
		if prio != 67 || !active {
			t.Fatalf("unused seeded Grenzquerung = (prio=%d active=%v), want replaced (67, true)", prio, active)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify protected seeded rules: %v", err)
	}
}

func TestImportCustomTagDisambiguationOrderIndependent(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	orders := []struct {
		name           string
		collidingFirst bool
	}{
		{name: "colliding_tag_before_existing_import_suffix", collidingFirst: true},
		{name: "existing_import_suffix_before_colliding_tag", collidingFirst: false},
	}

	for _, tc := range orders {
		t.Run(tc.name, func(t *testing.T) {
			targetUserID := createTagRestoreTestUser(t, pool)
			if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
				t.Fatalf("EnsureSystemArtifacts: %v", err)
			}

			srcUser := uuid.NewString()
			oldLiftCustomID := uuid.NewString()
			oldLiftImportID := uuid.NewString()
			oldAct1 := uuid.NewString()
			oldAct2 := uuid.NewString()

			rowColliding := map[string]any{
				"id": oldLiftCustomID, "user_id": srcUser, "name": "Lift",
				"color": "#EF4444", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil,
			}
			rowExistingSuffix := map[string]any{
				"id": oldLiftImportID, "user_id": srcUser, "name": "Lift (Import)",
				"color": "#22C55E", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil,
			}
			tagRows := []map[string]any{rowExistingSuffix, rowColliding}
			if tc.collidingFirst {
				tagRows = []map[string]any{rowColliding, rowExistingSuffix}
			}

			zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
				sourceUserID:    srcUser,
				schemaMigration: schemaMig,
				columns: map[string][]string{
					"tags":          {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
					"activities":    {"id", "user_id", "title", "sport_type", "started_at", "tags"},
					"activity_tags": {"activity_id", "tag_id", "assigned_by"},
				},
				tags: tagRows,
				activities: []map[string]any{
					{"id": oldAct1, "user_id": srcUser, "title": "Act Colliding Lift", "sport_type": "cycling", "started_at": "2026-06-02T08:00:00Z", "tags": []any{"Lift"}},
					{"id": oldAct2, "user_id": srcUser, "title": "Act Genuine Lift Import", "sport_type": "cycling", "started_at": "2026-06-02T09:00:00Z", "tags": []any{"Lift (Import)"}},
				},
				activityTags: []map[string]any{
					{"activity_id": oldAct1, "tag_id": oldLiftCustomID, "assigned_by": "manual"},
					{"activity_id": oldAct2, "tag_id": oldLiftImportID, "assigned_by": "manual"},
				},
			})

			src, err := dataimport.NewZipSource(zipPath)
			if err != nil {
				t.Fatalf("NewZipSource: %v", err)
			}
			defer src.Close()
			runTagRestoreImport(t, pool, targetUserID, src, nil)

			var liftImportID, liftImport2ID string
			var liftImportColor, liftImport2Color string
			var liftImportCount, liftImport2Count int
			if err := pool.QueryRow(ctx,
				`SELECT id::text, color, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`,
				targetUserID,
			).Scan(&liftImportID, &liftImportColor, &liftImportCount); err != nil {
				t.Fatalf("query Lift (Import): %v", err)
			}
			if err := pool.QueryRow(ctx,
				`SELECT id::text, color, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id) FROM tags WHERE user_id = $1 AND name = 'Lift (Import 2)' AND is_system = false`,
				targetUserID,
			).Scan(&liftImport2ID, &liftImport2Color, &liftImport2Count); err != nil {
				t.Fatalf("query Lift (Import 2): %v", err)
			}
			if liftImportID == liftImport2ID {
				t.Fatalf("colliding backup tags merged into the same ID %s", liftImportID)
			}
			if liftImportColor != "#22C55E" || liftImport2Color != "#EF4444" {
				t.Fatalf("colors = (Lift (Import)=%q, Lift (Import 2)=%q), want (#22C55E, #EF4444)", liftImportColor, liftImport2Color)
			}
			if liftImportCount != 1 || liftImport2Count != 1 {
				t.Fatalf("counts = (Lift (Import)=%d, Lift (Import 2)=%d), want (1, 1)", liftImportCount, liftImport2Count)
			}

			var tags1, tags2 []string
			if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Act Colliding Lift'`, targetUserID).Scan(&tags1); err != nil {
				t.Fatalf("query act1: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Act Genuine Lift Import'`, targetUserID).Scan(&tags2); err != nil {
				t.Fatalf("query act2: %v", err)
			}
			if !slices.Equal(tags1, []string{"Lift (Import 2)"}) {
				t.Fatalf("act1 tags = %v, want [Lift (Import 2)]", tags1)
			}
			if !slices.Equal(tags2, []string{"Lift (Import)"}) {
				t.Fatalf("act2 tags = %v, want [Lift (Import)]", tags2)
			}
		})
	}
}

func TestImportCaseVariantTagsPreservedAcrossActivitiesAndRules(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}

	srcUser := uuid.NewString()
	oldSysFrostID := uuid.NewString()
	oldCustomFrostLowerID := uuid.NewString()
	oldCustomLiftUpperID := uuid.NewString()
	oldCustomLiftLowerID := uuid.NewString()
	oldActA := uuid.NewString()
	oldActB := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"activities":       {"id", "user_id", "title", "sport_type", "started_at", "tags"},
			"activity_tags":    {"activity_id", "tag_id", "assigned_by"},
			"automation_rules": {"id", "user_id", "name", "is_system", "is_active", "priority", "conditions", "conditions_logic", "actions", "trigger_event", "stop_on_match", "apply_retroactively"},
		},
		tags: []map[string]any{
			{"id": oldSysFrostID, "user_id": srcUser, "name": "Frost", "color": "#38BDF8", "text_color": "#0C4A6E", "category": "system", "is_system": true, "system_code": "frost"},
			{"id": oldCustomFrostLowerID, "user_id": srcUser, "name": "frost", "color": "#94A3B8", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldCustomLiftUpperID, "user_id": srcUser, "name": "Lift", "color": "#F43F5E", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldCustomLiftLowerID, "user_id": srcUser, "name": "lift", "color": "#14B8A6", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		activities: []map[string]any{
			{"id": oldActA, "user_id": srcUser, "title": "Upper Case Tags", "sport_type": "running", "started_at": "2026-06-03T08:00:00Z", "tags": []any{"Frost", "Lift"}},
			{"id": oldActB, "user_id": srcUser, "title": "Lower Case Tags", "sport_type": "running", "started_at": "2026-06-03T09:00:00Z", "tags": []any{"frost", "lift"}},
		},
		activityTags: []map[string]any{
			{"activity_id": oldActA, "tag_id": oldSysFrostID, "assigned_by": "rule"},
			{"activity_id": oldActA, "tag_id": oldCustomLiftUpperID, "assigned_by": "manual"},
			{"activity_id": oldActB, "tag_id": oldCustomFrostLowerID, "assigned_by": "manual"},
			{"activity_id": oldActB, "tag_id": oldCustomLiftLowerID, "assigned_by": "manual"},
		},
		automationRules: []map[string]any{
			{
				"id": uuid.NewString(), "user_id": srcUser, "name": "Match Upper Lift",
				"is_system": false, "is_active": true, "priority": 20,
				"conditions":          []any{map[string]any{"field": "has_tag", "op": "eq", "value": "Lift"}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldCustomFrostLowerID}}},
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				"id": uuid.NewString(), "user_id": srcUser, "name": "Match Lower lift",
				"is_system": false, "is_active": true, "priority": 21,
				"conditions":          []any{map[string]any{"field": "has_tag", "op": "eq", "value": "lift"}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldCustomLiftUpperID}}},
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()
	runTagRestoreImport(t, pool, targetUserID, src, nil)

	var tagsA, tagsB []string
	if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Upper Case Tags'`, targetUserID).Scan(&tagsA); err != nil {
		t.Fatalf("query actA: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Lower Case Tags'`, targetUserID).Scan(&tagsB); err != nil {
		t.Fatalf("query actB: %v", err)
	}
	if !slices.Equal(tagsA, []string{"Frost", "Lift (Import)"}) {
		t.Fatalf("actA.tags = %v, want [Frost, Lift (Import)]", tagsA)
	}
	if !slices.Equal(tagsB, []string{"frost", "lift"}) {
		t.Fatalf("actB.tags = %v, want [frost, lift]", tagsB)
	}

	// Verify case-variant tags have distinct IDs and the right has_automation.
	var lowerFrostID, liftImportID, liftLowerID string
	var lowerFrostAuto, liftImportAuto bool
	if err := pool.QueryRow(ctx, `SELECT id::text, has_automation FROM tags WHERE user_id = $1 AND name = 'frost' AND is_system = false`, targetUserID).Scan(&lowerFrostID, &lowerFrostAuto); err != nil {
		t.Fatalf("query custom frost: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id::text, has_automation FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`, targetUserID).Scan(&liftImportID, &liftImportAuto); err != nil {
		t.Fatalf("query custom Lift (Import): %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'lift' AND is_system = false`, targetUserID).Scan(&liftLowerID); err != nil {
		t.Fatalf("query custom lift: %v", err)
	}
	if !lowerFrostAuto || !liftImportAuto {
		t.Fatalf("has_automation = (frost=%v, Lift (Import)=%v), want (true, true)", lowerFrostAuto, liftImportAuto)
	}

	// Verify legacy name-based rule conditions resolved exact-case-first to distinct target tag UUIDs.
	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		var condUpper, actUpper, condLower, actLower []byte
		if err := tx.QueryRow(ctx, `SELECT conditions, actions FROM automation_rules WHERE user_id = $1 AND name = 'Match Upper Lift'`, targetUserID).Scan(&condUpper, &actUpper); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT conditions, actions FROM automation_rules WHERE user_id = $1 AND name = 'Match Lower lift'`, targetUserID).Scan(&condLower, &actLower); err != nil {
			return err
		}
		if !strings.Contains(strings.ToLower(string(condUpper)), strings.ToLower(liftImportID)) || !strings.Contains(strings.ToLower(string(actUpper)), strings.ToLower(lowerFrostID)) {
			t.Fatalf("Match Upper Lift = (conds=%s actions=%s), want cond UUID %s and action tag %s", condUpper, actUpper, liftImportID, lowerFrostID)
		}
		if !strings.Contains(strings.ToLower(string(condLower)), strings.ToLower(liftLowerID)) || !strings.Contains(strings.ToLower(string(actLower)), strings.ToLower(liftImportID)) {
			t.Fatalf("Match Lower lift = (conds=%s actions=%s), want cond UUID %s and action tag %s", condLower, actLower, liftLowerID, liftImportID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rules: %v", err)
	}
}

func TestImportModifierTriggerJunctionsPreserveProvenanceAndCounts(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}

	srcUser := uuid.NewString()
	oldIndoorID := uuid.NewString()
	oldCommuteID := uuid.NewString()
	oldVirtualID := uuid.NewString()
	oldElectricID := uuid.NewString()
	oldUnusedCustomID := uuid.NewString()
	oldActBike := uuid.NewString()
	oldActRun := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":          {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code", "activity_count"},
			"activities":    {"id", "user_id", "title", "sport_type", "started_at", "is_indoor", "is_commute", "is_virtual", "is_electric", "tags"},
			"activity_tags": {"activity_id", "tag_id", "assigned_by"},
		},
		tags: []map[string]any{
			{"id": oldIndoorID, "user_id": srcUser, "name": "Indoor", "color": "#3B82F6", "text_color": "#FFFFFF", "category": "system", "is_system": true, "system_code": "is_indoor", "activity_count": 50},
			{"id": oldCommuteID, "user_id": srcUser, "name": "Pendeln", "color": "#6B7280", "text_color": "#FFFFFF", "category": "system", "is_system": true, "system_code": "is_commute", "activity_count": 50},
			{"id": oldVirtualID, "user_id": srcUser, "name": "virtuell", "color": "#8B5CF6", "text_color": "#FFFFFF", "category": "system", "is_system": true, "system_code": "is_virtual", "activity_count": 50},
			{"id": oldElectricID, "user_id": srcUser, "name": "E-Bike", "color": "#16A34A", "text_color": "#FFFFFF", "category": "system", "is_system": true, "system_code": "is_electric", "activity_count": 50},
			{"id": oldUnusedCustomID, "user_id": srcUser, "name": "UnusedStaleCount", "color": "#6366F1", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil, "activity_count": 77},
		},
		activities: []map[string]any{
			{
				"id": oldActBike, "user_id": srcUser, "title": "Electric Commute",
				"sport_type": "cycling", "started_at": "2026-06-04T08:00:00Z",
				"is_indoor": false, "is_commute": true, "is_virtual": false, "is_electric": true,
				"tags": []any{"E-Bike", "Pendeln"},
			},
			{
				"id": oldActRun, "user_id": srcUser, "title": "Virtual Indoor Run",
				"sport_type": "running", "started_at": "2026-06-04T09:00:00Z",
				"is_indoor": true, "is_commute": false, "is_virtual": true, "is_electric": false,
				"tags": []any{"Indoor", "virtuell"},
			},
		},
		activityTags: []map[string]any{
			// All 4 rows collide with Phase 5 modifier triggers and must preserve backup assigned_by.
			{"activity_id": oldActBike, "tag_id": oldElectricID, "assigned_by": "rule"},
			{"activity_id": oldActBike, "tag_id": oldCommuteID, "assigned_by": "rule"},
			{"activity_id": oldActRun, "tag_id": oldIndoorID, "assigned_by": "manual"},
			{"activity_id": oldActRun, "tag_id": oldVirtualID, "assigned_by": "import"},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()
	runTagRestoreImport(t, pool, targetUserID, src, nil)

	wantProvenance := []struct {
		title      string
		systemCode string
		assignedBy string
	}{
		{"Electric Commute", "is_electric", "rule"},
		{"Electric Commute", "is_commute", "rule"},
		{"Virtual Indoor Run", "is_indoor", "manual"},
		{"Virtual Indoor Run", "is_virtual", "import"},
	}
	for _, tc := range wantProvenance {
		var gotAssignedBy string
		var gotCount int
		if err := pool.QueryRow(ctx, `
			SELECT atg.assigned_by, (SELECT count(*) FROM activity_tags l WHERE l.tag_id = t.id)
			FROM activity_tags atg
			JOIN activities a ON a.id = atg.activity_id
			JOIN tags t ON t.id = atg.tag_id
			WHERE a.user_id = $1 AND a.title = $2 AND t.system_code = $3
		`, targetUserID, tc.title, tc.systemCode).Scan(&gotAssignedBy, &gotCount); err != nil {
			t.Fatalf("query junction (%s, %s): %v", tc.title, tc.systemCode, err)
		}
		if gotAssignedBy != tc.assignedBy {
			t.Fatalf("(%s, %s) assigned_by = %q, want %q", tc.title, tc.systemCode, gotAssignedBy, tc.assignedBy)
		}
		if gotCount != 1 {
			t.Fatalf("(%s, %s) activities of the tag = %d, want 1", tc.title, tc.systemCode, gotCount)
		}
	}

	var unusedCount int
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE user_id = $1 AND name = 'UnusedStaleCount'`, targetUserID).Scan(&unusedCount); err != nil {
		t.Fatalf("query UnusedStaleCount: %v", err)
	}
	if unusedCount != 0 {
		t.Fatalf("UnusedStaleCount activity_count = %d, want 0 (must not trust stale backup count 77)", unusedCount)
	}
	var counted int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tags WHERE user_id = $1 AND activity_count <> 0`, targetUserID).Scan(&counted); err != nil {
		t.Fatalf("query stored counters: %v", err)
	}
	if counted != 0 {
		t.Fatalf("%d imported tags with a stored counter, want none", counted)
	}
}

func TestImportAuthoritativeLiveTagNameResolutionAndRecommendedRuleReplacement(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}
	db.SeedRecommendedRules(ctx, targetUserID)

	// Record local recommended rule IDs and customize "Mit Einkehr" so it must NOT be overwritten.
	var laufID, intervallID, einkehrID string
	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Laufdistanz'`, targetUserID).Scan(&laufID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Intervalltraining'`, targetUserID).Scan(&intervallID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM automation_rules WHERE user_id = $1 AND name = 'Mit Einkehr'`, targetUserID).Scan(&einkehrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE automation_rules SET priority = 55 WHERE id = $1 AND user_id = $2`, einkehrID, targetUserID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("prepare target recommended rules: %v", err)
	}

	srcUser := uuid.NewString()
	oldTrailID := uuid.NewString()
	oldMarathonID := uuid.NewString()
	missingTagID := uuid.NewString()
	oldActID := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"activities":       {"id", "user_id", "title", "sport_type", "started_at", "tags"},
			"activity_tags":    {"activity_id", "tag_id", "assigned_by"},
			"automation_rules": {"id", "user_id", "name", "is_system", "is_active", "priority", "conditions", "conditions_logic", "actions", "branches", "trigger_event", "stop_on_match", "apply_retroactively"},
		},
		tags: []map[string]any{
			{"id": oldTrailID, "user_id": srcUser, "name": "TrailOld", "color": "#10B981", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldMarathonID, "user_id": srcUser, "name": "Marathon", "color": "#D97706", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		activities: []map[string]any{
			{"id": oldActID, "user_id": srcUser, "title": "Renamed Tag Activity", "sport_type": "running", "started_at": "2026-06-05T08:00:00Z", "tags": []any{"TrailOld"}},
		},
		activityTags: []map[string]any{
			{"activity_id": oldActID, "tag_id": oldTrailID, "assigned_by": "manual"},
		},
		automationRules: []map[string]any{
			{
				// Replaces unmodified seeded "Laufdistanz" with a flat rule referencing TrailOld (renamed mid-import!).
				"id": uuid.NewString(), "user_id": srcUser, "name": "Laufdistanz",
				"is_system": false, "is_active": true, "priority": 15,
				"conditions":          []any{map[string]any{"field": "has_tag", "op": "eq", "value": "TrailOld"}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldMarathonID}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Replaces unmodified seeded "Intervalltraining" with a rule referencing a missing tag -> downgraded inactive.
				"id": uuid.NewString(), "user_id": srcUser, "name": "Intervalltraining",
				"is_system": false, "is_active": true, "priority": 45,
				"conditions":          []any{map[string]any{"field": "has_structured_intervals", "op": "eq", "value": true}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": missingTagID}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Must NOT overwrite user-modified "Mit Einkehr".
				"id": uuid.NewString(), "user_id": srcUser, "name": "Mit Einkehr",
				"is_system": false, "is_active": false, "priority": 99,
				"conditions":          []any{map[string]any{"field": "has_gastronomy_stop", "op": "eq", "value": true}},
				"conditions_logic":    "and",
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldMarathonID}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()

	// Simulate a tag rename occurring AFTER Phase 2 commits and BEFORE Phase 5 / Phase 9 run.
	renamed := false
	res := runTagRestoreImport(t, pool, targetUserID, src, func(ev dataimport.ProgressEvent) {
		if !renamed && ev.Phase == 5 {
			renamed = true
			if _, err := pool.Exec(ctx,
				`UPDATE tags SET name = 'TrailLiveRenamed' WHERE user_id = $1 AND name = 'TrailOld'`,
				targetUserID,
			); err != nil {
				t.Fatalf("mid-import rename TrailOld: %v", err)
			}
		}
	})
	if !renamed {
		t.Fatalf("expected Phase 5 progress callback to run mid-import rename")
	}

	inactiveWarnings := 0
	for _, w := range res.Warnings {
		if strings.Contains(w, "restored inactive") {
			inactiveWarnings++
		}
	}
	if inactiveWarnings != 1 {
		t.Fatalf("inactive rule warnings = %d, want 1 (warnings=%v)", inactiveWarnings, res.Warnings)
	}

	// Phase 5 resolved current live DB tag name via mapped tag_id.
	var actTags []string
	if err := pool.QueryRow(ctx, `SELECT tags FROM activities WHERE user_id = $1 AND title = 'Renamed Tag Activity'`, targetUserID).Scan(&actTags); err != nil {
		t.Fatalf("query activity: %v", err)
	}
	if !slices.Equal(actTags, []string{"TrailLiveRenamed"}) {
		t.Fatalf("activities.tags = %v, want [TrailLiveRenamed]", actTags)
	}

	// Phase 9 resolved legacy tag-name condition to target tag UUID (immune to mid-import rename),
	// replaced unmodified recommended rules, preserved modified "Mit Einkehr", and refreshed has_automation.
	var trailTargetID string
	if err := pool.QueryRow(ctx, `SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = 'TrailLiveRenamed'`, targetUserID).Scan(&trailTargetID); err != nil {
		t.Fatalf("query TrailLiveRenamed id: %v", err)
	}
	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		var prio int
		var active bool
		var conds, branches []byte
		if err := tx.QueryRow(ctx, `SELECT priority, is_active, conditions, branches FROM automation_rules WHERE id = $1`, laufID).Scan(&prio, &active, &conds, &branches); err != nil {
			return err
		}
		if prio != 15 || !active || len(branches) != 0 || !strings.Contains(string(conds), `"`+trailTargetID+`"`) {
			t.Fatalf("Laufdistanz = (prio=%d active=%v branches=%s conds=%s), want tag UUID %s", prio, active, branches, conds, trailTargetID)
		}

		var intPrio int
		var intActive bool
		if err := tx.QueryRow(ctx, `SELECT priority, is_active FROM automation_rules WHERE id = $1`, intervallID).Scan(&intPrio, &intActive); err != nil {
			return err
		}
		if intPrio != 45 || intActive {
			t.Fatalf("Intervalltraining = (prio=%d active=%v), want (45, false)", intPrio, intActive)
		}

		var einPrio int
		var einActive bool
		if err := tx.QueryRow(ctx, `SELECT priority, is_active FROM automation_rules WHERE id = $1`, einkehrID).Scan(&einPrio, &einActive); err != nil {
			return err
		}
		if einPrio != 55 || !einActive {
			t.Fatalf("Mit Einkehr = (prio=%d active=%v), want (55, true)", einPrio, einActive)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rules: %v", err)
	}

	for tagName, wantAuto := range map[string]bool{
		"Marathon":          true,
		"Intervalltraining": false,
		"Ultramarathon":     false,
		"Mit Einkehr":       true,
	} {
		var got bool
		if err := pool.QueryRow(ctx, `SELECT has_automation FROM tags WHERE user_id = $1 AND name = $2`, targetUserID, tagName).Scan(&got); err != nil {
			t.Fatalf("query has_automation(%q): %v", tagName, err)
		}
		if got != wantAuto {
			t.Fatalf("tag %q has_automation = %v, want %v", tagName, got, wantAuto)
		}
	}
}

func TestGDPRExportToFreshAccountRestoreRoundtripSingleAndMultipart(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	modes := []struct {
		name               string
		multipartThreshold int64
		wantFormat         gdprartifacts.ArtifactFormat
	}{
		{name: "single_zip", multipartThreshold: 1 << 30, wantFormat: gdprartifacts.ArtifactFormatSingleZIP},
		{name: "multipart", multipartThreshold: 1, wantFormat: gdprartifacts.ArtifactFormatMultipart},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			// ── 1. Seed source user with rich tag/rule/activity/preferences state ──
			srcUserID := createTagRestoreTestUser(t, pool)
			if _, err := pool.Exec(ctx, `UPDATE users SET birth_date='1986-04-12'::date,
				max_hr_bpm=181, max_hr_detected_bpm=193 WHERE id=$1`, srcUserID); err != nil {
				t.Fatal(err)
			}
			if err := automation.EnsureSystemArtifacts(ctx, db, srcUserID); err != nil {
				t.Fatalf("source EnsureSystemArtifacts: %v", err)
			}
			db.SeedRecommendedRules(ctx, srcUserID)

			// Seed FORCE-RLS agent_accesses (must restore under restricted role)
			// and chat_write_trust (must remain deliberately excluded on restore).
			if err := db.WithUserTx(ctx, srcUserID, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `
					INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools)
					VALUES ($1, 'assistant', '["gear","documents_text"]', true, '["update_activity_title","create_automation_rule"]')
				`, srcUserID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO chat_write_trust (user_id, identity_hash, model_label, level)
					VALUES ($1, $2, 'test-model', 'auto_single')
				`, srcUserID, strings.Repeat("a", 64))
				return err
			}); err != nil {
				t.Fatalf("seed source assistant access and write trust: %v", err)
			}

			var srcFrostID, srcLiftSysID, srcCommuteID, srcIndoorID, srcMarathonID string
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'frost'`, srcUserID).Scan(&srcFrostID); err != nil {
				t.Fatalf("query src frost: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'lift'`, srcUserID).Scan(&srcLiftSysID); err != nil {
				t.Fatalf("query src lift: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_commute'`, srcUserID).Scan(&srcCommuteID); err != nil {
				t.Fatalf("query src commute: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_indoor'`, srcUserID).Scan(&srcIndoorID); err != nil {
				t.Fatalf("query src indoor: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'Marathon' AND is_system = false`, srcUserID).Scan(&srcMarathonID); err != nil {
				t.Fatalf("query src Marathon: %v", err)
			}

			// Customize system tag "Frost" presentation (color, text_color, description)
			// and simulate a disambiguated system tag "Lift (System)" coexisting with a
			// custom tag literally named "Lift" plus a genuine custom tag "Lift (Import)".
			if _, err := pool.Exec(ctx, `
				UPDATE tags
				SET color = '#0284C7', text_color = '#F0F9FF', description = 'Customized frost description'
				WHERE id = $1 AND user_id = $2
			`, srcFrostID, srcUserID); err != nil {
				t.Fatalf("customize src frost: %v", err)
			}
			if _, err := pool.Exec(ctx, `
				UPDATE tags
				SET name = 'Lift (System)', color = '#4F46E5', description = 'Customized lift description'
				WHERE id = $1 AND user_id = $2
			`, srcLiftSysID, srcUserID); err != nil {
				t.Fatalf("rename src lift system tag: %v", err)
			}

			// Create custom tags: ordinary custom, case-variant custom ("frost"),
			// colliding custom ("Lift"), and suffix-bearing custom ("Lift (Import)").
			var srcMountainID, srcLowerFrostID, srcCustomLiftID, srcLiftImportID string
			if err := pool.QueryRow(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system)
				VALUES ($1, 'Mountain', '#10B981', '#FFFFFF', 'custom', false)
				RETURNING id::text
			`, srcUserID).Scan(&srcMountainID); err != nil {
				t.Fatalf("insert Mountain tag: %v", err)
			}
			if err := pool.QueryRow(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system)
				VALUES ($1, 'frost', '#64748B', '#FFFFFF', 'custom', false)
				RETURNING id::text
			`, srcUserID).Scan(&srcLowerFrostID); err != nil {
				t.Fatalf("insert case-variant frost tag: %v", err)
			}
			if err := pool.QueryRow(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system)
				VALUES ($1, 'Lift', '#EF4444', '#FFFFFF', 'custom', false)
				RETURNING id::text
			`, srcUserID).Scan(&srcCustomLiftID); err != nil {
				t.Fatalf("insert custom Lift tag: %v", err)
			}
			if err := pool.QueryRow(ctx, `
				INSERT INTO tags (user_id, name, color, text_color, category, is_system)
				VALUES ($1, 'Lift (Import)', '#EC4899', '#FFFFFF', 'custom', false)
				RETURNING id::text
			`, srcUserID).Scan(&srcLiftImportID); err != nil {
				t.Fatalf("insert Lift (Import) tag: %v", err)
			}

			// Create modifier-flagged activities + explicit activity_tags provenance.
			var act1ID, act2ID string
			if err := pool.QueryRow(ctx, `
				INSERT INTO activities (user_id, title, sport_type, started_at, ended_at, visibility, is_electric, is_commute, tags)
				VALUES ($1, 'Alpine E-Bike Commute', 'cycling', '2026-06-10T07:00:00Z', '2026-06-10T08:00:00Z', 'private', true, true, ARRAY['E-Bike','Pendeln','Frost','Mountain','Lift (System)'])
				RETURNING id::text
			`, srcUserID).Scan(&act1ID); err != nil {
				t.Fatalf("insert act1: %v", err)
			}
			if err := pool.QueryRow(ctx, `
				INSERT INTO activities (user_id, title, sport_type, started_at, ended_at, visibility, is_indoor, is_virtual, tags)
				VALUES ($1, 'Indoor Virtual Track', 'running', '2026-06-11T07:00:00Z', '2026-06-11T08:00:00Z', 'private', true, true, ARRAY['Indoor','virtuell','frost','Lift','Lift (Import)'])
				RETURNING id::text
			`, srcUserID).Scan(&act2ID); err != nil {
				t.Fatalf("insert act2: %v", err)
			}

			// Upsert provenance on modifier junctions and insert non-modifier junctions.
			for _, j := range []struct {
				actID, tagID, assignedBy string
			}{
				{act1ID, srcCommuteID, "rule"},
				{act1ID, srcFrostID, "rule"},
				{act1ID, srcLiftSysID, "rule"},
				{act1ID, srcMountainID, "manual"},
				{act2ID, srcIndoorID, "manual"},
				{act2ID, srcLowerFrostID, "manual"},
				{act2ID, srcCustomLiftID, "manual"},
				{act2ID, srcLiftImportID, "manual"},
			} {
				if _, err := pool.Exec(ctx, `
					INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
					VALUES ($1, $2, $3)
					ON CONFLICT (activity_id, tag_id) DO UPDATE SET assigned_by = EXCLUDED.assigned_by
				`, j.actID, j.tagID, j.assignedBy); err != nil {
					t.Fatalf("upsert src activity_tags (%s, %s): %v", j.actID, j.tagID, err)
				}
			}

			// Seed activity_tag_removals for system tag (Frost), ordinary custom tag (Mountain),
			// and colliding custom tag (Lift -> disambiguated to Lift (Import 2) on target).
			for _, rem := range []struct {
				actID, tagID string
			}{
				{act2ID, srcFrostID},
				{act2ID, srcMountainID},
				{act1ID, srcCustomLiftID},
			} {
				if _, err := pool.Exec(ctx, `
					INSERT INTO activity_tag_removals (activity_id, tag_id)
					VALUES ($1, $2)
					ON CONFLICT (activity_id, tag_id) DO NOTHING
				`, rem.actID, rem.tagID); err != nil {
					t.Fatalf("insert src activity_tag_removals (%s, %s): %v", rem.actID, rem.tagID, err)
				}
			}

			// Customize source user's "Laufdistanz" recommended rule (flat rule) and add a custom rule.
			if err := db.WithUserTx(ctx, srcUserID, func(tx pgx.Tx) error {
				if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, srcUserID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					UPDATE automation_rules
					SET priority = 15,
					    conditions = jsonb_build_array(jsonb_build_object('field','has_tag','op','eq','value',lower($3::text))),
					    actions = jsonb_build_array(jsonb_build_object('action','add_tag','params',jsonb_build_object('tag_id',$2::text))),
					    branches = NULL,
					    trigger_event = 'on_enrichment_complete'
					WHERE user_id = $1 AND name = 'Laufdistanz' AND is_system = false
				`, srcUserID, srcMarathonID, srcMountainID); err != nil {
					return err
				}
				// Also customize Intervalltraining and Mit Einkehr in the source backup so
				// the roundtrip verifies target-side protection for rules marked used ONLY
				// by times_applied > 0 or ONLY by last_evaluated_at IS NOT NULL.
				if _, err := tx.Exec(ctx, `
					UPDATE automation_rules
					SET priority = 81
					WHERE user_id = $1 AND name = 'Intervalltraining' AND is_system = false
				`, srcUserID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					UPDATE automation_rules
					SET priority = 82
					WHERE user_id = $1 AND name = 'Mit Einkehr' AND is_system = false
				`, srcUserID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO automation_rules (user_id, name, is_system, is_active, priority, conditions, conditions_logic, actions, trigger_event, stop_on_match, apply_retroactively)
					VALUES ($1, 'Lower Frost To Mountain', false, true, 25,
						jsonb_build_array(jsonb_build_object('field','has_tag','op','eq','value',lower($3::text))),
						'and',
						jsonb_build_array(jsonb_build_object('action','add_tag','params',jsonb_build_object('tag_id',$2::text))),
						'on_enrichment_complete', false, false)
				`, srcUserID, srcMountainID, srcLowerFrostID); err != nil {
					return err
				}
				return database.RefreshTagAutomationTx(ctx, tx, srcUserID)
			}); err != nil {
				t.Fatalf("configure src rules: %v", err)
			}

			// ── 2. Run REAL GDPR export via auth.Handler.DataExport ──────────
			exportCtx, cancelExport := context.WithCancel(ctx)
			defer cancelExport()

			store, err := gdprartifacts.NewLocalStore(filepath.Join(t.TempDir(), "exports"), filepath.Join(t.TempDir(), "imports"))
			if err != nil {
				t.Fatalf("NewLocalStore: %v", err)
			}
			srcFS := &tagRestoreTestShadowFS{
				files: []tagRestoreExportFile{
					{zipPath: fmt.Sprintf("%s/sample.gpx", srcUserID), data: []byte("<gpx version=\"1.1\"/>")},
				},
			}
			cfg := &config.Config{
				JWTSecret:                         strings.Repeat("ab", 32),
				GDPRArtifactBackend:               "local",
				GDPRExportMultipartThresholdBytes: mode.multipartThreshold,
				GDPRExportPartTargetBytes:         1 << 20,
				GDPRMultipartMaxParts:             16,
			}
			program, accounts := strict.Open(t)
			h := auth.NewHandler(&database.DB{Pool: program, Accounts: accounts}, cfg, settings.NewStoreForTest(map[string]string{}), &auth.Mailer{}, middleware.NewRateLimiter(exportCtx), exportCtx)
			h.ShadowFS = srcFS
			h.ArtifactStore = store

			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/data-export", nil).
				WithContext(context.WithValue(dbaccount.As(ctx, srcUserID), middleware.UserIDKey, srcUserID))
			rec := httptest.NewRecorder()
			h.DataExport(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("DataExport status = %d body=%s", rec.Code, rec.Body.String())
			}
			var startResp struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &startResp); err != nil || startResp.JobID == "" {
				t.Fatalf("decode DataExport response %q: %v", rec.Body.String(), err)
			}
			// Clean up only the export job created by this test (never touch unrelated jobs).
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1 AND user_id = $2`, startResp.JobID, srcUserID)
			})

			// Wait for the background export job to reach a terminal state.
			var jobStatus string
			var jobErr *string
			var rawMeta []byte
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				if err := pool.QueryRow(ctx,
					`SELECT status, error, COALESCE(metadata, '{}'::jsonb) FROM background_jobs WHERE id = $1`,
					startResp.JobID,
				).Scan(&jobStatus, &jobErr, &rawMeta); err != nil {
					t.Fatalf("poll export job: %v", err)
				}
				if jobStatus == "completed" || jobStatus == "failed" {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if jobStatus != "completed" {
				errMsg := ""
				if jobErr != nil {
					errMsg = *jobErr
				}
				t.Fatalf("export job status = %q (error=%q, metadata=%s), want completed", jobStatus, errMsg, rawMeta)
			}

			meta, err := gdprartifacts.DecodeJobMetadata(rawMeta)
			if err != nil || meta.Artifact == nil {
				t.Fatalf("DecodeJobMetadata(%s): err=%v artifact=%+v", rawMeta, err, meta.Artifact)
			}
			if meta.Artifact.Format != mode.wantFormat {
				t.Fatalf("artifact format = %q, want %q", meta.Artifact.Format, mode.wantFormat)
			}

			var importSource dataimport.Source
			if mode.wantFormat == gdprartifacts.ArtifactFormatSingleZIP {
				if len(meta.Artifact.Objects) != 1 {
					t.Fatalf("single_zip artifact objects = %d, want 1", len(meta.Artifact.Objects))
				}
				importSource, err = dataimport.NewArtifactZipSource(ctx, store, meta.Artifact.Objects[0])
			} else {
				importSource, err = dataimport.NewArtifactMultiPartSource(ctx, store, *meta.Artifact)
			}
			if err != nil {
				t.Fatalf("open exported artifact source (%s): %v", mode.name, err)
			}
			defer importSource.Close()
			profileStream, err := importSource.OpenDataStream("data/profile.json")
			if err != nil {
				t.Fatal(err)
			}
			var exportedProfile []map[string]any
			decodeErr := json.NewDecoder(profileStream).Decode(&exportedProfile)
			closeErr := profileStream.Close()
			if decodeErr != nil || closeErr != nil || len(exportedProfile) != 1 {
				t.Fatalf("exported profile: rows=%d decode=%v close=%v", len(exportedProfile), decodeErr, closeErr)
			}
			if row := exportedProfile[0]; row["birth_date"] != "1986-04-12T00:00:00Z" || row["max_hr_bpm"] != float64(181) || row["max_hr_detected_bpm"] != float64(193) {
				t.Fatal("export did not retain the canonical zone profile fields")
			}

			// ── 3. Restore into a fresh target user account via restricted role ──
			targetUserID := createTagRestoreTestUser(t, pool)
			if _, err := pool.Exec(ctx, `UPDATE users SET password_hash='synthetic-target-credential',is_admin=true WHERE id=$1`, targetUserID); err != nil {
				t.Fatal(err)
			}
			identity := func() string {
				t.Helper()
				var value string
				if err := pool.QueryRow(ctx, `SELECT jsonb_build_array(id,email,username,password_hash,is_admin)::text FROM users WHERE id=$1`, targetUserID).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			originalIdentity := identity()
			if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
				t.Fatalf("target EnsureSystemArtifacts: %v", err)
			}
			db.SeedRecommendedRules(ctx, targetUserID)

			// Modify target's "Grenzquerung" (priority), mark "Intervalltraining" used
			// ONLY via times_applied > 0, and mark "Mit Einkehr" used ONLY via
			// last_evaluated_at IS NOT NULL (both otherwise unmodified defaults).
			targetEvalAt := time.Date(2026, 6, 9, 14, 30, 0, 0, time.UTC)
			if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx,
					`UPDATE automation_rules SET priority = 66 WHERE user_id = $1 AND name = 'Grenzquerung' AND is_system = false`,
					targetUserID,
				); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx,
					`UPDATE automation_rules SET times_applied = 2, last_evaluated_at = NULL WHERE user_id = $1 AND name = 'Intervalltraining' AND is_system = false`,
					targetUserID,
				); err != nil {
					return err
				}
				_, err := tx.Exec(ctx,
					`UPDATE automation_rules SET times_applied = 0, last_evaluated_at = $2 WHERE user_id = $1 AND name = 'Mit Einkehr' AND is_system = false`,
					targetUserID, targetEvalAt,
				)
				return err
			}); err != nil {
				t.Fatalf("customize target recommended rules: %v", err)
			}

			restrictedPool := openRestrictedTagRestorePool(t, pool)
			restrictedDB := &database.DB{Pool: restrictedPool}
			runTagRestoreImport(t, restrictedPool, targetUserID, importSource, nil)
			profile, err := db.GetUserProfile(ctx, targetUserID)
			if err != nil {
				t.Fatal(err)
			}
			if profile.BirthDate == nil || profile.BirthDate.Format(time.DateOnly) != "1986-04-12" || profile.MaxHrBpm == nil || *profile.MaxHrBpm != 181 || profile.MaxHrDetectedBpm == nil || *profile.MaxHrDetectedBpm != 193 || profile.EffectiveMaxHR() != 181 {
				t.Fatal("restored zone profile differs from exported profile or manual precedence")
			}
			if identity() != originalIdentity {
				t.Fatal("restore changed the target identity, credentials or administrator role")
			}

			// Verify FORCE-RLS agent_accesses restored cleanly under the
			// restricted NOSUPERUSER NOBYPASSRLS role while chat_write_trust stayed excluded.
			if err := restrictedDB.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
				var writeTools bool
				var scopes, allowedTools string
				if err := tx.QueryRow(ctx, `
					SELECT read_scopes::text, write_enabled, allowed_write_tools::text
					FROM agent_accesses WHERE user_id = $1 AND kind = 'assistant'
				`, targetUserID).Scan(&scopes, &writeTools, &allowedTools); err != nil {
					return fmt.Errorf("select restored agent_accesses: %w", err)
				}
				if scopes != `["gear", "documents_text"]` || !writeTools || allowedTools != `["update_activity_title", "create_automation_rule"]` {
					t.Fatalf("restored assistant access = %s %v %s", scopes, writeTools, allowedTools)
				}
				var trustCount int
				if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM chat_write_trust WHERE user_id = $1`, targetUserID).Scan(&trustCount); err != nil {
					return fmt.Errorf("count chat_write_trust: %w", err)
				}
				if trustCount != 0 {
					t.Fatalf("chat_write_trust count = %d, want 0 (must remain excluded on import)", trustCount)
				}
				return nil
			}); err != nil {
				t.Fatalf("verify restricted-role chat preferences/trust: %v", err)
			}

			// ── 4. Assert every restored tag, junction, count, automation, and rule ──
			var tgtFrostID, tgtFrostColor, tgtFrostText, tgtFrostDesc string
			var tgtFrostCount int
			var tgtFrostAuto bool
			if err := pool.QueryRow(ctx, `
				SELECT id::text, color, text_color, COALESCE(description, ''), (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id), has_automation
				FROM tags WHERE user_id = $1 AND system_code = 'frost'
			`, targetUserID).Scan(&tgtFrostID, &tgtFrostColor, &tgtFrostText, &tgtFrostDesc, &tgtFrostCount, &tgtFrostAuto); err != nil {
				t.Fatalf("query target frost tag: %v", err)
			}
			if tgtFrostColor != "#0284C7" || tgtFrostText != "#F0F9FF" || tgtFrostDesc != "Customized frost description" || tgtFrostCount != 1 || !tgtFrostAuto {
				t.Fatalf("target frost = (%q, %q, %q, count=%d, auto=%v)", tgtFrostColor, tgtFrostText, tgtFrostDesc, tgtFrostCount, tgtFrostAuto)
			}

			// Verify case-variant custom "frost", "Mountain", disambiguated custom "Lift (Import 2)",
			// genuine custom "Lift (Import)", and local system "Lift" (preserving local name while adopting presentation).
			var tgtLiftSysName, tgtLiftSysColor, tgtLiftSysDesc string
			if err := pool.QueryRow(ctx, `
				SELECT name, color, COALESCE(description, '')
				FROM tags WHERE user_id = $1 AND system_code = 'lift'
			`, targetUserID).Scan(&tgtLiftSysName, &tgtLiftSysColor, &tgtLiftSysDesc); err != nil {
				t.Fatalf("query target lift system tag: %v", err)
			}
			if tgtLiftSysName != "Lift" || tgtLiftSysColor != "#4F46E5" || tgtLiftSysDesc != "Customized lift description" {
				t.Fatalf("target lift system tag = (%q, %q, %q), want (Lift, #4F46E5, Customized lift description)", tgtLiftSysName, tgtLiftSysColor, tgtLiftSysDesc)
			}

			var tgtMountainID, tgtLowerFrostID, tgtMarathonID string
			for _, check := range []struct {
				name      string
				isSystem  bool
				wantCount int
				wantAuto  bool
				captureID *string
			}{
				{"frost", false, 1, false, &tgtLowerFrostID},
				{"Mountain", false, 1, true, &tgtMountainID},
				{"Lift", true, 1, true, nil},
				{"Lift (Import)", false, 1, false, nil},
				{"Lift (Import 2)", false, 1, false, nil},
				{"Marathon", false, 0, true, &tgtMarathonID},
				{"Ultramarathon", false, 0, false, nil},
				{"E-Bike", true, 1, true, nil},
				{"Pendeln", true, 1, false, nil},
				{"Indoor", true, 1, true, nil},
				{"virtuell", true, 1, true, nil},
			} {
				var id string
				var cnt int
				var auto bool
				if err := pool.QueryRow(ctx, `
					SELECT id::text, (SELECT count(*) FROM activity_tags WHERE tag_id = tags.id), has_automation
					FROM tags WHERE user_id = $1 AND name = $2 AND is_system = $3
				`, targetUserID, check.name, check.isSystem).Scan(&id, &cnt, &auto); err != nil {
					t.Fatalf("query target tag %q (is_system=%v): %v", check.name, check.isSystem, err)
				}
				if cnt != check.wantCount || auto != check.wantAuto {
					t.Fatalf("target tag %q = (count=%d, auto=%v), want (count=%d, auto=%v)",
						check.name, cnt, auto, check.wantCount, check.wantAuto)
				}
				if check.captureID != nil {
					*check.captureID = id
				}
			}
			if tgtLowerFrostID == tgtFrostID {
				t.Fatalf("case-variant custom frost collapsed into system Frost (%s)", tgtFrostID)
			}

			// Verify modifier flags, activity tag arrays, and preserved junction provenance.
			var tgtAct1Tags, tgtAct2Tags []string
			var isElectric, isCommute, isIndoor, isVirtual bool
			if err := pool.QueryRow(ctx, `
				SELECT is_electric, is_commute, tags FROM activities WHERE user_id = $1 AND title = 'Alpine E-Bike Commute'
			`, targetUserID).Scan(&isElectric, &isCommute, &tgtAct1Tags); err != nil {
				t.Fatalf("query target act1: %v", err)
			}
			if !isElectric || !isCommute || !slices.Contains(tgtAct1Tags, "Frost") || !slices.Contains(tgtAct1Tags, "Mountain") || !slices.Contains(tgtAct1Tags, "Lift") || slices.Contains(tgtAct1Tags, "Lift (System)") {
				t.Fatalf("target act1 = (electric=%v commute=%v tags=%v)", isElectric, isCommute, tgtAct1Tags)
			}
			if err := pool.QueryRow(ctx, `
				SELECT is_indoor, is_virtual, tags FROM activities WHERE user_id = $1 AND title = 'Indoor Virtual Track'
			`, targetUserID).Scan(&isIndoor, &isVirtual, &tgtAct2Tags); err != nil {
				t.Fatalf("query target act2: %v", err)
			}
			if !isIndoor || !isVirtual || !slices.Contains(tgtAct2Tags, "frost") || !slices.Contains(tgtAct2Tags, "Lift (Import)") || !slices.Contains(tgtAct2Tags, "Lift (Import 2)") || slices.Contains(tgtAct2Tags, "Lift") {
				t.Fatalf("target act2 = (indoor=%v virtual=%v tags=%v)", isIndoor, isVirtual, tgtAct2Tags)
			}

			var commuteAssignedBy, indoorAssignedBy string
			if err := pool.QueryRow(ctx, `
				SELECT atg.assigned_by
				FROM activity_tags atg
				JOIN activities a ON a.id = atg.activity_id
				JOIN tags t ON t.id = atg.tag_id
				WHERE a.user_id = $1 AND a.title = 'Alpine E-Bike Commute' AND t.system_code = 'is_commute'
			`, targetUserID).Scan(&commuteAssignedBy); err != nil {
				t.Fatalf("query target commute junction: %v", err)
			}
			if commuteAssignedBy != "rule" {
				t.Fatalf("target commute assigned_by = %q, want \"rule\"", commuteAssignedBy)
			}
			if err := pool.QueryRow(ctx, `
				SELECT atg.assigned_by
				FROM activity_tags atg
				JOIN activities a ON a.id = atg.activity_id
				JOIN tags t ON t.id = atg.tag_id
				WHERE a.user_id = $1 AND a.title = 'Indoor Virtual Track' AND t.system_code = 'is_indoor'
			`, targetUserID).Scan(&indoorAssignedBy); err != nil {
				t.Fatalf("query target indoor junction: %v", err)
			}
			if indoorAssignedBy != "manual" {
				t.Fatalf("target indoor assigned_by = %q, want \"manual\"", indoorAssignedBy)
			}

			// Verify activity_tag_removals exported and restored cleanly with remapped
			// activity_id and tag_id (system frost, custom Mountain, and disambiguated Lift (Import 2)).
			var tgtAct1ID, tgtAct2ID, tgtLiftImport2ID string
			if err := pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND title = 'Alpine E-Bike Commute'`, targetUserID).Scan(&tgtAct1ID); err != nil {
				t.Fatalf("query tgtAct1ID: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND title = 'Indoor Virtual Track'`, targetUserID).Scan(&tgtAct2ID); err != nil {
				t.Fatalf("query tgtAct2ID: %v", err)
			}
			if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'Lift (Import 2)' AND is_system = false`, targetUserID).Scan(&tgtLiftImport2ID); err != nil {
				t.Fatalf("query tgtLiftImport2ID: %v", err)
			}
			var totalRemovals int
			if err := pool.QueryRow(ctx, `
				SELECT COUNT(*)
				FROM activity_tag_removals atr
				JOIN activities a ON a.id = atr.activity_id
				WHERE a.user_id = $1
			`, targetUserID).Scan(&totalRemovals); err != nil {
				t.Fatalf("count target activity_tag_removals: %v", err)
			}
			if totalRemovals != 3 {
				t.Fatalf("target activity_tag_removals count = %d, want 3", totalRemovals)
			}
			for _, wantRem := range []struct {
				label string
				actID string
				tagID string
			}{
				{"act2+frost", tgtAct2ID, tgtFrostID},
				{"act2+Mountain", tgtAct2ID, tgtMountainID},
				{"act1+Lift (Import 2)", tgtAct1ID, tgtLiftImport2ID},
			} {
				var exists bool
				if err := pool.QueryRow(ctx,
					`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
					wantRem.actID, wantRem.tagID,
				).Scan(&exists); err != nil {
					t.Fatalf("check target removal %s: %v", wantRem.label, err)
				}
				if !exists {
					t.Fatalf("target activity_tag_removals missing expected row %s", wantRem.label)
				}
			}

			// Verify restored rules under user RLS context.
			if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
				var laufPrio int
				var laufActive bool
				var laufConds, laufActions, laufBranches []byte
				if err := tx.QueryRow(ctx, `
					SELECT priority, is_active, conditions, actions, branches
					FROM automation_rules WHERE user_id = $1 AND name = 'Laufdistanz' AND is_system = false
				`, targetUserID).Scan(&laufPrio, &laufActive, &laufConds, &laufActions, &laufBranches); err != nil {
					return err
				}
				if laufPrio != 15 || !laufActive || len(laufBranches) != 0 ||
					!strings.Contains(strings.ToLower(string(laufConds)), strings.ToLower(tgtMountainID)) ||
					!strings.Contains(strings.ToLower(string(laufActions)), strings.ToLower(tgtMarathonID)) {
					t.Fatalf("target Laufdistanz = (prio=%d active=%v branches=%s conds=%s actions=%s), want cond UUID %s and action tag %s",
						laufPrio, laufActive, laufBranches, laufConds, laufActions, tgtMountainID, tgtMarathonID)
				}

				var grenzPrio int
				if err := tx.QueryRow(ctx, `
					SELECT priority FROM automation_rules WHERE user_id = $1 AND name = 'Grenzquerung' AND is_system = false
				`, targetUserID).Scan(&grenzPrio); err != nil {
					return err
				}
				if grenzPrio != 66 {
					t.Fatalf("target modified Grenzquerung priority = %d, want 66", grenzPrio)
				}

				var intervallPrio, intervallCount int
				var intervallEvalAt *time.Time
				if err := tx.QueryRow(ctx, `
					SELECT priority, times_applied, last_evaluated_at
					FROM automation_rules WHERE user_id = $1 AND name = 'Intervalltraining' AND is_system = false
				`, targetUserID).Scan(&intervallPrio, &intervallCount, &intervallEvalAt); err != nil {
					return err
				}
				if intervallPrio != 40 || intervallCount != 2 || intervallEvalAt != nil {
					t.Fatalf("target used-count Intervalltraining = (prio=%d times_applied=%d last_eval=%v), want (40, 2, nil)",
						intervallPrio, intervallCount, intervallEvalAt)
				}

				var einkehrPrio, einkehrCount int
				var einkehrEvalAt *time.Time
				if err := tx.QueryRow(ctx, `
					SELECT priority, times_applied, last_evaluated_at
					FROM automation_rules WHERE user_id = $1 AND name = 'Mit Einkehr' AND is_system = false
				`, targetUserID).Scan(&einkehrPrio, &einkehrCount, &einkehrEvalAt); err != nil {
					return err
				}
				if einkehrPrio != 50 || einkehrCount != 0 || einkehrEvalAt == nil || !einkehrEvalAt.UTC().Equal(targetEvalAt) {
					t.Fatalf("target used-eval Mit Einkehr = (prio=%d times_applied=%d last_eval=%v), want (50, 0, %v)",
						einkehrPrio, einkehrCount, einkehrEvalAt, targetEvalAt)
				}

				var customActive bool
				var customConds, customActions []byte
				if err := tx.QueryRow(ctx, `
					SELECT is_active, conditions, actions
					FROM automation_rules WHERE user_id = $1 AND name = 'Lower Frost To Mountain' AND is_system = false
				`, targetUserID).Scan(&customActive, &customConds, &customActions); err != nil {
					return err
				}
				if !customActive ||
					!strings.Contains(strings.ToLower(string(customConds)), strings.ToLower(tgtLowerFrostID)) ||
					!strings.Contains(strings.ToLower(string(customActions)), strings.ToLower(tgtMountainID)) {
					t.Fatalf("target Lower Frost To Mountain = (active=%v conds=%s actions=%s), want cond UUID %s and tag %s",
						customActive, customConds, customActions, tgtLowerFrostID, tgtMountainID)
				}
				return nil
			}); err != nil {
				t.Fatalf("verify target rules: %v", err)
			}
		})
	}
}

func TestImportActivityTagRemovalsRemapsAndSkipsUnresolved(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}
	var localFrostID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'frost'`, targetUserID).Scan(&localFrostID); err != nil {
		t.Fatalf("query local frost tag: %v", err)
	}

	srcUser := uuid.NewString()
	oldFrostID := uuid.NewString()
	oldCustomID := uuid.NewString()
	oldActID := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":                  {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"activities":            {"id", "user_id", "title", "sport_type", "started_at", "tags"},
			"activity_tag_removals": {"activity_id", "tag_id"},
		},
		tags: []map[string]any{
			{"id": oldFrostID, "user_id": srcUser, "name": "Frost", "color": "#38BDF8", "text_color": "#0C4A6E", "category": "system", "is_system": true, "system_code": "frost"},
			{"id": oldCustomID, "user_id": srcUser, "name": "SuppressedCustom", "color": "#10B981", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		activities: []map[string]any{
			{"id": oldActID, "user_id": srcUser, "title": "Removal Restore Run", "sport_type": "running", "started_at": "2026-06-12T08:00:00Z", "tags": []any{}},
		},
		activityTagRemovals: []map[string]any{
			// Valid rows (including uppercase UUIDs to verify case-insensitive IDMap lookup).
			{"activity_id": strings.ToUpper(oldActID), "tag_id": strings.ToUpper(oldFrostID)},
			{"activity_id": oldActID, "tag_id": oldCustomID},
			// Duplicate of valid row -> ignored cleanly via IgnoreConflicts.
			{"activity_id": oldActID, "tag_id": oldCustomID},
			// Unresolved activity_id and unresolved tag_id -> skipped with warnings without failing import.
			{"activity_id": uuid.NewString(), "tag_id": oldCustomID},
			{"activity_id": oldActID, "tag_id": uuid.NewString()},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()
	res := runTagRestoreImport(t, pool, targetUserID, src, nil)

	var tgtActID, tgtCustomID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND title = 'Removal Restore Run'`, targetUserID).Scan(&tgtActID); err != nil {
		t.Fatalf("query target activity: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'SuppressedCustom'`, targetUserID).Scan(&tgtCustomID); err != nil {
		t.Fatalf("query target custom tag: %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activity_tag_removals WHERE activity_id = $1`, tgtActID).Scan(&count); err != nil {
		t.Fatalf("count restored removals: %v", err)
	}
	if count != 2 {
		t.Fatalf("restored activity_tag_removals count = %d, want 2 (warnings=%v)", count, res.Warnings)
	}
	for _, wantTagID := range []string{localFrostID, tgtCustomID} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
			tgtActID, wantTagID,
		).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("missing expected restored removal for tag %s", wantTagID)
		}
	}
	if res.EntitiesSkipped < 2 {
		t.Fatalf("EntitiesSkipped = %d, want >= 2 for unresolved activity_tag_removals rows (warnings=%v)", res.EntitiesSkipped, res.Warnings)
	}
}

func TestImportLegacyTagMembershipsDriveRestoredRules(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	target := createTagRestoreTestUser(t, pool)
	other := createTagRestoreTestUser(t, pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tags (user_id, name) VALUES
			($1, 'LocalCase'), ($1, 'Split'), ($1, 'split'), ($2, 'ForeignOnly')`, target, other); err != nil {
		t.Fatal(err)
	}

	srcUser, present, removed := uuid.NewString(), uuid.NewString(), uuid.NewString()
	custom, interval, positive, negative := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	tag := func(id, name string) map[string]any {
		return map[string]any{"id": id, "user_id": srcUser, "name": name, "category": "custom",
			"color": "#6366F1", "text_color": "#FFFFFF", "is_system": false, "is_auto": name == "Intervalltraining"}
	}
	rule := func(op, outcomeID string, priority int) map[string]any {
		conditions := []any{map[string]any{"field": "has_tag", "op": op, "value": "customcase"}}
		if op == "eq" {
			// This operand has no definition in tags.json. Its identity must
			// exist before the imported rule is converted and validated.
			conditions = append(conditions, map[string]any{"field": "tags", "op": "contains", "value": "AMRAP"})
		}
		return map[string]any{
			"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy match " + op,
			"is_system": false, "is_active": true, "priority": priority,
			"conditions":       conditions,
			"conditions_logic": "and", "trigger_event": "on_enrichment_complete",
			"actions": []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": outcomeID}}},
		}
	}
	src, err := dataimport.NewZipSource(buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID: srcUser, schemaMigration: 440,
		tags: []map[string]any{
			tag(custom, "CustomCase"), tag(interval, "Intervalltraining"),
			tag(positive, "PresentResult"), tag(negative, "AbsentResult"),
		},
		activities: []map[string]any{
			{"id": present, "user_id": srcUser, "title": "Array only", "sport_type": "running", "started_at": "2026-06-03T08:00:00Z",
				"tags": []string{"localcase", "CUSTOMCASE", "LocalCase", "AMRAP", "EMOM", "Intervalltraining", "SPLIT", "ForeignOnly"}},
			{"id": removed, "user_id": srcUser, "title": "Removed", "sport_type": "running", "started_at": "2026-06-03T09:00:00Z",
				"tags": []string{"CustomCase", "Intervalltraining"}},
		},
		activityTags: []map[string]any{
			{"activity_id": present, "tag_id": interval, "assigned_by": "auto"},
			{"activity_id": removed, "tag_id": interval, "assigned_by": "manual"},
		},
		activityTagRemovals: []map[string]any{{"activity_id": removed, "tag_id": custom}},
		automationRules:     []map[string]any{rule("eq", positive, 10), rule("neq", negative, 11)},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	runTagRestoreImport(t, pool, target, src, nil)

	restored, err := db.ListRules(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		title, outcome string
		memberships    []string
	}{
		{"Array only", "PresentResult", []string{"AMRAP:enrichment:1", "CustomCase:migration:1", "EMOM:enrichment:1", "Intervalltraining:rule:2", "LocalCase:migration:1"}},
		{"Removed", "AbsentResult", []string{"Intervalltraining:manual:2"}},
	} {
		var activityID string
		var names, memberships []string
		if err := pool.QueryRow(ctx, `
			SELECT a.id::text, a.tags, ARRAY(
				SELECT t.name || ':' || atg.assigned_by || ':' || (SELECT count(*) FROM activity_tags l WHERE l.tag_id = t.id)
				FROM activity_tags atg JOIN tags t ON t.id = atg.tag_id
				WHERE atg.activity_id = a.id ORDER BY t.name COLLATE "C"
			)
			FROM activities a WHERE a.user_id = $1 AND a.title = $2`, target, tc.title).Scan(&activityID, &names, &memberships); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(memberships, tc.memberships) {
			t.Errorf("%s memberships = %v, want %v", tc.title, memberships, tc.memberships)
		}
		if tc.title == "Array only" && !slices.Equal(names, []string{"LocalCase", "CustomCase", "AMRAP", "EMOM", "Intervalltraining", "SPLIT", "ForeignOnly"}) {
			t.Errorf("unexpected canonical tag order: %v", names)
		}
		if tc.title == "Removed" && !slices.Equal(names, []string{"Intervalltraining"}) {
			t.Errorf("removed tag survived in restored names: %v", names)
		}
		changed, err := automation.ApplyRulesToActivity(ctx, db, activityID, target, restored, automation.Manual)
		if err != nil || !changed {
			t.Fatalf("%s rule execution: changed=%v err=%v", tc.title, changed, err)
		}
		var outcomes []string
		if err := pool.QueryRow(ctx, `
			SELECT ARRAY(SELECT t.name FROM activity_tags atg JOIN tags t ON t.id = atg.tag_id
				WHERE atg.activity_id = $1 AND t.user_id = $2 AND t.name IN ('PresentResult', 'AbsentResult'))`,
			activityID, target).Scan(&outcomes); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(outcomes, []string{tc.outcome}) {
			t.Errorf("%s outcomes = %v, want only %s", tc.title, outcomes, tc.outcome)
		}
	}
	var auto bool
	if err := pool.QueryRow(ctx, `SELECT is_auto FROM tags WHERE user_id = $1 AND name = 'Intervalltraining'`, target).Scan(&auto); err != nil || auto {
		t.Fatalf("interval is_auto = %v, want false (err=%v)", auto, err)
	}
}

func TestImportLegacyNameBasedTagConditionRules(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	schemaMig := currentMigrationForTagRestore(t, pool)

	targetUserID := createTagRestoreTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(ctx, db, targetUserID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}

	// Pre-seed local-only target tags (not present in backup tags.json) to test target DB fallback:
	// - LocalOnly: unambiguous case-insensitive fallback
	// - TargetMix & targetmix: case variants testing exact-case-first and ambiguous rejection
	var localOnlyID, targetMixUpperID, targetMixLowerID, localFrostID string
	if err := pool.QueryRow(ctx, `SELECT lower(id::text) FROM tags WHERE user_id = $1 AND system_code = 'frost'`, targetUserID).Scan(&localFrostID); err != nil {
		t.Fatalf("query local frost: %v", err)
	}
	for _, spec := range []struct {
		name string
		dest *string
	}{
		{"LocalOnly", &localOnlyID},
		{"TargetMix", &targetMixUpperID},
		{"targetmix", &targetMixLowerID},
	} {
		if err := pool.QueryRow(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system)
			VALUES ($1, $2, '#10B981', '#FFFFFF', 'custom', false)
			RETURNING lower(id::text)
		`, targetUserID, spec.name).Scan(spec.dest); err != nil {
			t.Fatalf("seed local tag %q: %v", spec.name, err)
		}
	}

	srcUser := uuid.NewString()
	oldSysFrostID := uuid.NewString()
	oldBackupLiftUpperID := uuid.NewString()
	oldBackupLiftLowerID := uuid.NewString()
	oldResultTagID := uuid.NewString()

	zipPath := buildTagRestoreZip(t, tagRestoreZipOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
			"automation_rules": {"id", "user_id", "name", "is_system", "is_active", "priority", "conditions", "conditions_logic", "condition_groups", "actions", "branches", "trigger_event", "stop_on_match", "apply_retroactively"},
		},
		tags: []map[string]any{
			{"id": oldSysFrostID, "user_id": srcUser, "name": "Kälte", "color": "#38BDF8", "text_color": "#0C4A6E", "category": "system", "is_system": true, "system_code": "frost"},
			{"id": oldBackupLiftUpperID, "user_id": srcUser, "name": "Lift", "color": "#EF4444", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldBackupLiftLowerID, "user_id": srcUser, "name": "lift", "color": "#14B8A6", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
			{"id": oldResultTagID, "user_id": srcUser, "name": "RuleOutcome", "color": "#6366F1", "text_color": "#FFFFFF", "category": "custom", "is_system": false, "system_code": nil},
		},
		automationRules: []map[string]any{
			{
				// Flat conditions: backup exact-case ("Lift", "lift"), backup CI ("kälte"),
				// and modern uppercase UUID (remapped & lowercased).
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Flat Names",
				"is_system": false, "is_active": true, "priority": 10,
				"conditions": []any{
					map[string]any{"field": "has_tag", "op": "eq", "value": "Lift"},
					map[string]any{"field": "tags", "op": "contains", "value": "lift"},
					map[string]any{"field": "has_tag", "op": "neq", "value": "kälte"},
					map[string]any{"field": "has_tag", "op": "eq", "value": strings.ToUpper(oldResultTagID)},
				},
				"conditions_logic":    "and",
				"condition_groups":    nil,
				"actions":             []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldResultTagID}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Condition groups: target DB fallback (exact-case-first "TargetMix" + unambiguous CI "localonly").
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Group DB Fallback",
				"is_system": false, "is_active": true, "priority": 11,
				"conditions":       []any{},
				"conditions_logic": "and",
				"condition_groups": []any{
					map[string]any{
						"logic": "and",
						"conditions": []any{
							map[string]any{"field": "has_tag", "op": "eq", "value": "TargetMix"},
							map[string]any{"field": "tags", "op": "contains", "value": "localonly"},
						},
					},
				},
				"actions":             []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Branches: legacy tag names inside if / else_if branch condition_groups.
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Branched Names",
				"is_system": false, "is_active": true, "priority": 12,
				"conditions":       []any{},
				"conditions_logic": "and",
				"condition_groups": nil,
				"actions":          []any{},
				"branches": []any{
					map[string]any{
						"type": "if",
						"condition_groups": []any{
							map[string]any{
								"logic": "and",
								"conditions": []any{
									map[string]any{"field": "has_tag", "op": "eq", "value": "Kälte"},
								},
							},
						},
						"actions": []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": oldResultTagID}}},
					},
					map[string]any{
						"type": "else_if",
						"condition_groups": []any{
							map[string]any{
								"logic": "and",
								"conditions": []any{
									map[string]any{"field": "tags", "op": "not_contains", "value": "targetmix"},
								},
							},
						},
						"actions": []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
					},
				},
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Ambiguous backup case variant ("LIFT" when backup has both "Lift" and "lift")
				// must NOT guess and must be downgraded inactive.
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Ambiguous Backup Case",
				"is_system": false, "is_active": true, "priority": 13,
				"conditions":          []any{map[string]any{"field": "has_tag", "op": "eq", "value": "LIFT"}},
				"conditions_logic":    "and",
				"condition_groups":    nil,
				"actions":             []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Ambiguous target DB case variant ("TARGETMIX") must NOT guess and must be downgraded inactive.
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Ambiguous DB Case",
				"is_system": false, "is_active": true, "priority": 14,
				"conditions":          []any{map[string]any{"field": "tags", "op": "contains", "value": "TARGETMIX"}},
				"conditions_logic":    "and",
				"condition_groups":    nil,
				"actions":             []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
			{
				// Unresolvable missing tag name must be downgraded inactive.
				"id": uuid.NewString(), "user_id": srcUser, "name": "Legacy Missing Tag",
				"is_system": false, "is_active": true, "priority": 15,
				"conditions":          []any{map[string]any{"field": "has_tag", "op": "eq", "value": "DoesNotExistAnywhere"}},
				"conditions_logic":    "and",
				"condition_groups":    nil,
				"actions":             []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
				"branches":            nil,
				"trigger_event":       "on_enrichment_complete",
				"stop_on_match":       false,
				"apply_retroactively": false,
			},
		},
	})

	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()
	res := runTagRestoreImport(t, pool, targetUserID, src, nil)

	var tgtLiftImportID, tgtLiftLowerID, tgtResultTagID string
	if err := pool.QueryRow(ctx, `SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`, targetUserID).Scan(&tgtLiftImportID); err != nil {
		t.Fatalf("query Lift (Import): %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = 'lift' AND is_system = false`, targetUserID).Scan(&tgtLiftLowerID); err != nil {
		t.Fatalf("query lift: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = 'RuleOutcome' AND is_system = false`, targetUserID).Scan(&tgtResultTagID); err != nil {
		t.Fatalf("query RuleOutcome: %v", err)
	}

	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		readRule := func(name string) (active bool, conds, groups, branches string) {
			t.Helper()
			if err := tx.QueryRow(ctx, `
				SELECT is_active, COALESCE(conditions::text,''), COALESCE(condition_groups::text,''), COALESCE(branches::text,'')
				FROM automation_rules WHERE user_id = $1 AND name = $2
			`, targetUserID, name).Scan(&active, &conds, &groups, &branches); err != nil {
				t.Fatalf("query rule %q: %v", name, err)
			}
			return active, conds, groups, branches
		}

		active, conds, _, _ := readRule("Legacy Flat Names")
		if !active ||
			!strings.Contains(conds, `"`+tgtLiftImportID+`"`) ||
			!strings.Contains(conds, `"`+tgtLiftLowerID+`"`) ||
			!strings.Contains(conds, `"`+localFrostID+`"`) ||
			!strings.Contains(conds, `"`+tgtResultTagID+`"`) {
			t.Fatalf("Legacy Flat Names = (active=%v conds=%s), want all 4 target UUIDs (%s, %s, %s, %s)",
				active, conds, tgtLiftImportID, tgtLiftLowerID, localFrostID, tgtResultTagID)
		}

		active, _, groups, _ := readRule("Legacy Group DB Fallback")
		if !active ||
			!strings.Contains(groups, `"`+targetMixUpperID+`"`) ||
			!strings.Contains(groups, `"`+localOnlyID+`"`) {
			t.Fatalf("Legacy Group DB Fallback = (active=%v groups=%s), want (%s, %s)",
				active, groups, targetMixUpperID, localOnlyID)
		}

		active, _, _, branches := readRule("Legacy Branched Names")
		if !active ||
			!strings.Contains(branches, `"`+localFrostID+`"`) ||
			!strings.Contains(branches, `"`+targetMixLowerID+`"`) {
			t.Fatalf("Legacy Branched Names = (active=%v branches=%s), want (%s, %s)",
				active, branches, localFrostID, targetMixLowerID)
		}

		for _, name := range []string{"Legacy Ambiguous Backup Case", "Legacy Ambiguous DB Case", "Legacy Missing Tag"} {
			active, _, _, _ := readRule(name)
			if active {
				t.Fatalf("rule %q expected downgraded inactive, got active=true (warnings=%v)", name, res.Warnings)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("verify restored legacy rules: %v", err)
	}
}

func TestImportUUIDShapedTagConditionNames(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		migration int
		legacy    bool
	}{
		{"legacy name", 441, true},
		{"missing modern ID", 442, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := createTagRestoreTestUser(t, pool)
			// A tag label can coincide with a non-tag ID in the archive.
			source := uuid.NewString()
			label := source
			src, err := dataimport.NewZipSource(buildTagRestoreZip(t, tagRestoreZipOpts{
				sourceUserID: source, schemaMigration: tc.migration,
				tags: []map[string]any{{
					"id": uuid.NewString(), "user_id": source, "name": label, "category": "custom",
					"color": "#6366F1", "text_color": "#FFFFFF", "is_system": false,
				}},
				automationRules: []map[string]any{{
					"id": uuid.NewString(), "user_id": source, "name": "Label match",
					"is_system": false, "is_active": true, "priority": 1,
					"conditions":       []any{map[string]any{"field": "has_tag", "op": "eq", "value": label}},
					"conditions_logic": "and", "trigger_event": "on_enrichment_complete",
					"actions": []any{map[string]any{"action": "set_field", "params": map[string]any{"field": "hide_map", "value": true}}},
				}},
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			runTagRestoreImport(t, pool, target, src, nil)
			var active bool
			var value, tagID string
			if err := db.WithUserTx(ctx, target, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `
					SELECT r.is_active, r.conditions->0->>'value', t.id::text
					FROM automation_rules r JOIN tags t ON t.user_id=r.user_id
					WHERE r.user_id=$1 AND r.name='Label match' AND t.name=$2`, target, label).Scan(&active, &value, &tagID)
			}); err != nil {
				t.Fatal(err)
			}
			want := label
			if tc.legacy {
				want = tagID
			}
			if active != tc.legacy || value != want {
				t.Fatalf("active=%v value=%q, want active=%v value=%q", active, value, tc.legacy, want)
			}
		})
	}
}
