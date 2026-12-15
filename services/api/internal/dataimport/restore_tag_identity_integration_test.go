package dataimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func openTagRestoreTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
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
	sourceUserID    string
	schemaMigration int
	columns         map[string][]string
	tags            []map[string]any
	activities      []map[string]any
	activityTags    []map[string]any
	automationRules []map[string]any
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

func (s *tagRestoreTestShadowFS) Delete(_ context.Context, _, _ string) error        { return nil }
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

func runTagRestoreImport(t *testing.T, pool *pgxpool.Pool, targetUserID string, src dataimport.Source, onProgress func(dataimport.ProgressEvent)) *dataimport.ImportResult {
	t.Helper()
	eng := &dataimport.Engine{
		DB:       pool,
		ShadowFS: &tagRestoreTestShadowFS{},
	}
	res, err := eng.RunImport(context.Background(), dataimport.ImportInput{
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

		// 1. Local coded frost tag kept local name and adopted presentation + recomputed activity_count=1.
		var frostName, frostColor, frostText, frostDesc string
		var frostCount int
		if err := pool.QueryRow(ctx,
			`SELECT name, color, text_color, COALESCE(description, ''), activity_count FROM tags WHERE id = $1`,
			localFrostID,
		).Scan(&frostName, &frostColor, &frostText, &frostDesc, &frostCount); err != nil {
			t.Fatalf("query frost tag: %v", err)
		}
		if frostName != "Frost" || frostColor != "#0EA5E9" || frostText != "#082F49" || frostDesc != "Custom cold tag" || frostCount != 1 {
			t.Fatalf("frost tag = (%q, %q, %q, %q, count=%d), want (Frost, #0EA5E9, #082F49, Custom cold tag, count=1)",
				frostName, frostColor, frostText, frostDesc, frostCount)
		}

		// 2. Uncoded system row with explicit system_code: null survived independently (disambiguated, system_code IS NULL, activity_count=0).
		var uncodedID, uncodedColor string
		var uncodedCode *string
		var uncodedCount int
		if err := pool.QueryRow(ctx,
			`SELECT id::text, color, system_code, activity_count FROM tags WHERE user_id = $1 AND name = 'Frost (Import)' AND is_system = true`,
			targetUserID,
		).Scan(&uncodedID, &uncodedColor, &uncodedCode, &uncodedCount); err != nil {
			t.Fatalf("query uncoded system tag Frost (Import): %v", err)
		}
		if uncodedID == localFrostID || uncodedCode != nil || uncodedColor != "#F59E0B" || uncodedCount != 0 {
			t.Fatalf("uncoded system tag = (id=%s color=%q code=%v count=%d)", uncodedID, uncodedColor, uncodedCode, uncodedCount)
		}

		// 3. Local system Lift untouched; custom Lift disambiguated to "Lift (Import)" with activity_count=1.
		var liftColorAfter string
		if err := pool.QueryRow(ctx, `SELECT color FROM tags WHERE id = $1`, localLiftID).Scan(&liftColorAfter); err != nil {
			t.Fatalf("query local lift tag: %v", err)
		}
		if liftColorAfter != origLiftColor {
			t.Fatalf("local system Lift color changed: got %q, want %q", liftColorAfter, origLiftColor)
		}
		var customLiftCount int
		if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`, targetUserID).Scan(&customLiftCount); err != nil {
			t.Fatalf("query custom Lift (Import): %v", err)
		}
		if customLiftCount != 1 {
			t.Fatalf("custom Lift (Import) activity_count = %d, want 1", customLiftCount)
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
		if err := pool.QueryRow(ctx, `SELECT color, COALESCE(description, ''), activity_count FROM tags WHERE id = $1`, localRaceID).Scan(&raceColor, &raceDesc, &raceCount); err != nil {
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
		if err := pool.QueryRow(ctx, `SELECT color, activity_count FROM tags WHERE id = $1`, localRaceID).Scan(&raceColorAfter, &raceCountAfter); err != nil {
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
			SELECT id::text, system_code, activity_count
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
				`SELECT id::text, color, activity_count FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`,
				targetUserID,
			).Scan(&liftImportID, &liftImportColor, &liftImportCount); err != nil {
				t.Fatalf("query Lift (Import): %v", err)
			}
			if err := pool.QueryRow(ctx,
				`SELECT id::text, color, activity_count FROM tags WHERE user_id = $1 AND name = 'Lift (Import 2)' AND is_system = false`,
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

	// Verify case-variant tags have distinct IDs and accurate activity_count + has_automation.
	var lowerFrostID, liftImportID string
	var lowerFrostAuto, liftImportAuto bool
	if err := pool.QueryRow(ctx, `SELECT id::text, has_automation FROM tags WHERE user_id = $1 AND name = 'frost' AND is_system = false`, targetUserID).Scan(&lowerFrostID, &lowerFrostAuto); err != nil {
		t.Fatalf("query custom frost: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id::text, has_automation FROM tags WHERE user_id = $1 AND name = 'Lift (Import)' AND is_system = false`, targetUserID).Scan(&liftImportID, &liftImportAuto); err != nil {
		t.Fatalf("query custom Lift (Import): %v", err)
	}
	if !lowerFrostAuto || !liftImportAuto {
		t.Fatalf("has_automation = (frost=%v, Lift (Import)=%v), want (true, true)", lowerFrostAuto, liftImportAuto)
	}

	// Verify name-based rule conditions preserved exact case distinctions (and stayed name-based).
	if err := db.WithUserTx(ctx, targetUserID, func(tx pgx.Tx) error {
		var condUpper, actUpper, condLower, actLower []byte
		if err := tx.QueryRow(ctx, `SELECT conditions, actions FROM automation_rules WHERE user_id = $1 AND name = 'Match Upper Lift'`, targetUserID).Scan(&condUpper, &actUpper); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT conditions, actions FROM automation_rules WHERE user_id = $1 AND name = 'Match Lower lift'`, targetUserID).Scan(&condLower, &actLower); err != nil {
			return err
		}
		if !strings.Contains(string(condUpper), `"Lift (Import)"`) || !strings.Contains(strings.ToLower(string(actUpper)), strings.ToLower(lowerFrostID)) {
			t.Fatalf("Match Upper Lift = (conds=%s actions=%s), want cond value \"Lift (Import)\" and action tag %s", condUpper, actUpper, lowerFrostID)
		}
		if !strings.Contains(string(condLower), `"lift"`) || !strings.Contains(strings.ToLower(string(actLower)), strings.ToLower(liftImportID)) {
			t.Fatalf("Match Lower lift = (conds=%s actions=%s), want cond value \"lift\" and action tag %s", condLower, actLower, liftImportID)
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
			SELECT atg.assigned_by, t.activity_count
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
			t.Fatalf("(%s, %s) activity_count = %d, want 1", tc.title, tc.systemCode, gotCount)
		}
	}

	var unusedCount int
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE user_id = $1 AND name = 'UnusedStaleCount'`, targetUserID).Scan(&unusedCount); err != nil {
		t.Fatalf("query UnusedStaleCount: %v", err)
	}
	if unusedCount != 0 {
		t.Fatalf("UnusedStaleCount activity_count = %d, want 0 (must not trust stale backup count 77)", unusedCount)
	}
}
