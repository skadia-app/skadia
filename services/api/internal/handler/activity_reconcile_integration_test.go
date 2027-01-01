package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestUpdateActivityEmptyPUTRefreshesSidecarAndFilePath(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	basePath := t.TempDir()
	userID := insertTestUser(t, pool)
	actID := uuid.NewString()
	fileID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
	})

	oldRel := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", "stale_name.fit")
	oldFull := filepath.Join(basePath, oldRel)
	if err := os.MkdirAll(filepath.Dir(oldFull), 0o755); err != nil {
		t.Fatalf("mkdir old: %v", err)
	}
	if err := os.WriteFile(oldFull, []byte("fit-data"), 0o644); err != nil {
		t.Fatalf("write old fit: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, is_electric, is_indoor, is_virtual, is_commute,
			started_at, title, title_is_manual, start_city, distance_m, elapsed_time_s,
			elevation_gain_m, original_file_format, source, file_hash
		)
		VALUES ($1, $2, 'running', false, false, false, false,
		        '2024-06-01 07:30:00+00', 'Morning Loop', true, 'SampleCity', 10000, 3000,
		        140, 'fit', 'upload', $3)
	`, actID, userID, uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_files (
			id, user_id, file_type, file_name, content_type, storage_backend,
			storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
		)
		VALUES ($1, $2, 'activity', 'stale_name.fit', 'application/octet-stream', 'local',
		        $3, 8, $4, 'activity', $5, false, 'active')
	`, fileID, userID, oldRel, uuid.NewString(), actID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, actID); err != nil {
		t.Fatalf("link file_id: %v", err)
	}

	settingsStore := settings.NewStoreForTest(map[string]string{
		"library.user_can_edit_schemas":   "false",
		"library.default_schema.activity": "{year}/{city}_{sport}_{modifiers}",
	})
	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, shadowfs.NewSchemaRenderer(), settingsStore, 0, "", "", "",
	)
	h := &Handler{
		DB:          db,
		ShadowFS:    localFS,
		Settings:    settingsStore,
		BestEfforts: &bestefforts.Service{Store: db},
		Config:      &HandlerConfig{LibraryBasePath: basePath},
	}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/activities/"+actID, bytes.NewReader([]byte(`{}`)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", actID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.UpdateActivity(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("empty PUT status = %d, body = %s", w.Code, w.Body.String())
	}

	var storagePath string
	var hasSidecar bool
	if err := pool.QueryRow(ctx, `SELECT storage_path, has_sidecar FROM user_files WHERE id = $1`, fileID).Scan(&storagePath, &hasSidecar); err != nil {
		t.Fatalf("query user_files: %v", err)
	}
	if storagePath == oldRel {
		t.Fatalf("empty PUT did not refresh file path: still %q", storagePath)
	}
	if !hasSidecar {
		t.Fatalf("empty PUT did not mark has_sidecar=true")
	}

	newFull := filepath.Join(basePath, storagePath)
	if _, err := os.Stat(oldFull); !os.IsNotExist(err) {
		t.Fatalf("old activity file still exists at %q", oldFull)
	}
	if _, err := os.Stat(newFull); err != nil {
		t.Fatalf("refreshed activity file missing at %q: %v", newFull, err)
	}
	metaBytes, err := os.ReadFile(newFull + ".meta")
	if err != nil {
		t.Fatalf("read refreshed .meta sidecar: %v", err)
	}
	meta, err := sidecar.ReadMeta(metaBytes)
	if err != nil {
		t.Fatalf("parse refreshed .meta sidecar: %v", err)
	}
	if meta.SportType != "running" || meta.Title != "Morning Loop" || meta.DistanceM != 10000 {
		t.Fatalf("unexpected .meta content: sport=%q title=%q dist=%v", meta.SportType, meta.Title, meta.DistanceM)
	}
}

func TestApplyRulesToActivityReconcilesPartialFailure(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	basePath := t.TempDir()
	userID := insertTestUser(t, pool)
	actID := uuid.NewString()
	fileID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
	})

	relPath := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", "partial.fit")
	fullPath := filepath.Join(basePath, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte("fit-bytes"), 0o644); err != nil {
		t.Fatalf("write fit: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, title, sport_type, has_gps, is_virtual, exclude_from_heatmap,
			started_at, distance_m, elapsed_time_s, original_file_format, source, file_hash
		)
		VALUES ($1, $2, 'Partial Run', 'running', true, false, false,
		        '2024-06-02 09:00:00+00', 10000, 3000, 'fit', 'upload', $3)
	`, actID, userID, uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_files (
			id, user_id, file_type, file_name, content_type, storage_backend,
			storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
		)
		VALUES ($1, $2, 'activity', 'partial.fit', 'application/octet-stream', 'local',
		        $3, 9, $4, 'activity', $5, false, 'active')
	`, fileID, userID, relPath, uuid.NewString(), actID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, actID); err != nil {
		t.Fatalf("link file_id: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, activity_date, geom)
		VALUES ($1, $2, 'running', CURRENT_DATE, ST_SetSRID(ST_MakeLine(ST_MakePoint(11.0, 47.0), ST_MakePoint(11.01, 47.01)), 4326))
	`, userID, actID); err != nil {
		t.Fatalf("insert heatmap_lines: %v", err)
	}

	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "",
	)
	h := &Handler{
		DB:          db,
		ShadowFS:    localFS,
		BestEfforts: &bestefforts.Service{Store: db},
	}

	trigFn := "test_fail_partial_rule_" + actID[:8]
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION `+trigFn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id = '`+actID+`'::uuid AND NEW.visibility = 'public' THEN
				RAISE EXCEPTION 'simulated second action failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER `+trigFn+` BEFORE UPDATE ON activities
		FOR EACH ROW EXECUTE FUNCTION `+trigFn+`();
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+trigFn+` ON activities; DROP FUNCTION IF EXISTS `+trigFn+`();`)
	}()

	rule := model.AutomationRule{
		ID:               uuid.NewString(),
		UserID:           userID,
		Name:             "Virtual then failing visibility",
		IsActive:         true,
		TriggerEvent:     "on_manual_apply",
		ApplyRetroactive: true,
		ConditionsLogic:  "and",
		Conditions:       json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions: json.RawMessage(`[
			{"action":"set_virtual","params":{"virtual":true}},
			{"action":"set_visibility","params":{"visibility":"public"}}
		]`),
	}

	err := h.ApplyRulesToActivityBatch(ctx, actID, userID, []model.AutomationRule{rule}, automation.Manual)
	if err == nil {
		t.Fatalf("expected error from failing second action, got nil")
	}

	// Committed is_virtual=true must still have been reconciled despite action 2 error.
	var hmCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&hmCount); err != nil {
		t.Fatalf("count heatmap_lines: %v", err)
	}
	if hmCount != 0 {
		t.Fatalf("heatmap_lines = %d after partial rule failure, want 0 (committed mutation must reconcile)", hmCount)
	}
	metaBytes, err := os.ReadFile(fullPath + ".meta")
	if err != nil {
		t.Fatalf("read .meta sidecar after partial failure: %v", err)
	}
	meta, err := sidecar.ReadMeta(metaBytes)
	if err != nil {
		t.Fatalf("parse .meta sidecar: %v", err)
	}
	if !meta.IsVirtual || !meta.ExcludeFromHeatmap {
		t.Fatalf(".meta virtual/heatmap = (%v, %v), want (true, true)", meta.IsVirtual, meta.ExcludeFromHeatmap)
	}
}

func TestTagsOnlyRecomputeParity_RunningFormAndStatsExclusion(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	insertRule := func(t *testing.T, userID, name, condJSON, actionsJSON string) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin rule tx: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			t.Fatalf("set rls: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO automation_rules (
				id, user_id, name, is_active, priority, conditions, conditions_logic,
				actions, trigger_event, stop_on_match, apply_retroactively
			)
			VALUES ($1, $2, $3, true, 10, $4::jsonb, 'and', $5::jsonb, 'on_import', false, true)
		`, uuid.NewString(), userID, name, condJSON, actionsJSON); err != nil {
			t.Fatalf("insert rule %q: %v", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit rule: %v", err)
		}
	}

	basePath := t.TempDir()
	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "",
	)
	h := &Handler{
		DB:          db,
		ShadowFS:    localFS,
		BestEfforts: &bestefforts.Service{Store: db},
	}

	attachManualFile := func(t *testing.T, userID, actID, sportType, title string, startedAt time.Time, distM, gainM float64, elapsedS int) {
		t.Helper()
		fileID := uuid.NewString()
		relPath := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", actID+".json")
		fullPath := filepath.Join(basePath, relPath)
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatalf("mkdir manual file: %v", err)
		}
		mf := sidecar.ManualActivityFile{
			SchemaVersion:  1,
			SkadiaID:       actID,
			FileFormat:     "manual",
			SportType:      sportType,
			Title:          title,
			StartedAt:      startedAt,
			ElapsedTimeS:   float64(elapsedS),
			DistanceM:      distM,
			ElevationGainM: gainM,
		}
		raw, err := json.Marshal(mf)
		if err != nil {
			t.Fatalf("marshal manual file: %v", err)
		}
		if err := os.WriteFile(fullPath, raw, 0o644); err != nil {
			t.Fatalf("write manual file: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO user_files (
				id, user_id, file_type, file_name, content_type, storage_backend,
				storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
			)
			VALUES ($1, $2, 'activity', $3, 'application/json', 'local',
			        $4, $5, $6, 'activity', $7, false, 'active')
		`, fileID, userID, actID+".json", relPath, len(raw), uuid.NewString(), actID); err != nil {
			t.Fatalf("insert user_files: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			UPDATE activities SET file_id = $1, original_file_format = 'manual' WHERE id = $2
		`, fileID, actID); err != nil {
			t.Fatalf("link manual file_id: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
		})
	}

	t.Run("leaving running clears running form and replaces best efforts", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		actID := uuid.NewString()
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		})
		startedAt := time.Date(2024, 7, 1, 8, 0, 0, 0, time.UTC)
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (
				id, user_id, title, sport_type, started_at, distance_m, elevation_gain_m,
				elapsed_time_s, running_form_duty_factor, running_form_tier
			)
			VALUES ($1, $2, 'Switch To Bike', 'running', $3, 15000, 200, 3600, 0.36, 2)
		`, actID, userID, startedAt); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		attachManualFile(t, userID, actID, "running", "Switch To Bike", startedAt, 15000, 200, 3600)
		if _, err := pool.Exec(ctx, `
			INSERT INTO best_efforts (user_id, activity_id, sport_group, category, elapsed_time_s, achieved_at)
			VALUES ($1, $2, 'running', '1k', 240, NOW())
		`, userID, actID); err != nil {
			t.Fatalf("insert best effort: %v", err)
		}
		insertRule(t, userID, "Convert to cycling",
			`[{"field":"sport_type","op":"eq","value":"running"}]`,
			`[{"action":"set_sport_type","params":{"sport_type":"cycling"}}]`)

		if err := h.reprocessActivity(ctx, actID, userID, map[string]bool{"tags": true}, 0, true, nil); err != nil {
			t.Fatalf("reprocessActivity tags-only: %v", err)
		}

		var rfDuty *float64
		if err := pool.QueryRow(ctx, `SELECT running_form_duty_factor FROM activities WHERE id = $1`, actID).Scan(&rfDuty); err != nil {
			t.Fatalf("query running_form: %v", err)
		}
		if rfDuty != nil {
			t.Fatalf("running_form_duty_factor = %v, want nil after leaving running", *rfDuty)
		}
		var runBE, bikeBE int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actID).Scan(&runBE); err != nil {
			t.Fatalf("count running best efforts: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'cycling'`, actID).Scan(&bikeBE); err != nil {
			t.Fatalf("count cycling best efforts: %v", err)
		}
		if runBE != 0 || bikeBE == 0 {
			t.Fatalf("best_efforts after leaving running: running=%d cycling=%d, want 0 and >0", runBE, bikeBE)
		}
	})

	t.Run("entering running rebuilds running form and replaces best efforts", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		actID := uuid.NewString()
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		})
		startedAt := time.Date(2024, 7, 2, 8, 0, 0, 0, time.UTC)
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (
				id, user_id, title, sport_type, started_at, distance_m, elevation_gain_m, elapsed_time_s
			)
			VALUES ($1, $2, 'Switch To Run', 'cycling', $3, 10000, 120, 3000)
		`, actID, userID, startedAt); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		attachManualFile(t, userID, actID, "cycling", "Switch To Run", startedAt, 10000, 120, 3000)
		if _, err := pool.Exec(ctx, `
			INSERT INTO best_efforts (user_id, activity_id, sport_group, category, value_numeric, achieved_at)
			VALUES ($1, $2, 'cycling', 'longest_distance', 10000, NOW())
		`, userID, actID); err != nil {
			t.Fatalf("insert cycling best effort: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (activity_id, time, ground_contact_time_ms, cadence)
			SELECT $1, $2::timestamptz + (gs * INTERVAL '1 second'), 250, 180
			FROM generate_series(0, 960) AS gs
		`, actID, startedAt); err != nil {
			t.Fatalf("insert running dynamics stream: %v", err)
		}
		insertRule(t, userID, "Convert to running",
			`[{"field":"sport_type","op":"eq","value":"cycling"}]`,
			`[{"action":"set_sport_type","params":{"sport_type":"running"}}]`)

		if err := h.reprocessActivity(ctx, actID, userID, map[string]bool{"tags": true}, 0, true, nil); err != nil {
			t.Fatalf("reprocessActivity tags-only: %v", err)
		}

		var rfDuty *float64
		var rfTier *int
		if err := pool.QueryRow(ctx, `SELECT running_form_duty_factor, running_form_tier FROM activities WHERE id = $1`, actID).Scan(&rfDuty, &rfTier); err != nil {
			t.Fatalf("query running_form: %v", err)
		}
		if rfDuty == nil || rfTier == nil || *rfTier < 1 {
			t.Fatalf("expected running_form rebuilt when entering running, got duty=%v tier=%v", rfDuty, rfTier)
		}
		var bikeBE, runBE int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'cycling'`, actID).Scan(&bikeBE); err != nil {
			t.Fatalf("count cycling best efforts: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actID).Scan(&runBE); err != nil {
			t.Fatalf("count running best efforts: %v", err)
		}
		if bikeBE != 0 || runBE == 0 {
			t.Fatalf("best_efforts after entering running: cycling=%d running=%d, want 0 and >0", bikeBE, runBE)
		}
	})

	t.Run("statistics exclusion keeps the best efforts but not their rank", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		actID := uuid.NewString()
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		})
		startedAt := time.Date(2024, 7, 3, 8, 0, 0, 0, time.UTC)
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (
				id, user_id, title, sport_type, exclude_from_stats, started_at, distance_m, elapsed_time_s
			)
			VALUES ($1, $2, 'Exclude Stats Run', 'running', false, $3, 10000, 3000)
		`, actID, userID, startedAt); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		attachManualFile(t, userID, actID, "running", "Exclude Stats Run", startedAt, 10000, 0, 3000)
		if _, err := pool.Exec(ctx, `
			INSERT INTO best_efforts (user_id, activity_id, sport_group, category, elapsed_time_s, achieved_at)
			VALUES ($1, $2, 'running', '1k', 240, NOW())
		`, userID, actID); err != nil {
			t.Fatalf("insert best effort: %v", err)
		}
		insertRule(t, userID, "Exclude from stats",
			`[{"field":"sport_type","op":"eq","value":"running"}]`,
			`[{"action":"set_field","params":{"field":"exclude_from_stats","value":true}}]`)

		if err := h.reprocessActivity(ctx, actID, userID, map[string]bool{"tags": true}, 0, true, nil); err != nil {
			t.Fatalf("reprocessActivity tags-only: %v", err)
		}

		for _, excluded := range []bool{true, false} {
			if _, err := pool.Exec(ctx, `UPDATE activities SET exclude_from_stats = $2 WHERE id = $1`, actID, excluded); err != nil {
				t.Fatal(err)
			}
			var stored int
			if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1`, actID).Scan(&stored); err != nil {
				t.Fatalf("count best efforts: %v", err)
			}
			records, err := db.GetBestEffortPersonalRecords(ctx, userID, "running", 3, nil, nil)
			if err != nil {
				t.Fatalf("GetBestEffortPersonalRecords: %v", err)
			}
			if stored != 1 || (len(records) == 0) != excluded {
				t.Fatalf("excluded %v: %d stored best efforts, records %+v", excluded, stored, records)
			}
		}
	})

	t.Run("partial rule failure during tags-only recompute still reconciles the committed sport change", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		actID := uuid.NewString()
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		})
		startedAt := time.Date(2024, 7, 4, 8, 0, 0, 0, time.UTC)
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (
				id, user_id, title, sport_type, exclude_from_stats, started_at, distance_m, elapsed_time_s
			)
			VALUES ($1, $2, 'Partial Recompute Run', 'running', false, $3, 10000, 3000)
		`, actID, userID, startedAt); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		attachManualFile(t, userID, actID, "running", "Partial Recompute Run", startedAt, 10000, 0, 3000)
		if _, err := pool.Exec(ctx, `
			INSERT INTO best_efforts (user_id, activity_id, sport_group, category, elapsed_time_s, achieved_at)
			VALUES ($1, $2, 'running', '1k', 240, NOW())
		`, userID, actID); err != nil {
			t.Fatalf("insert best effort: %v", err)
		}
		trigFn := "test_fail_recompute_rule_" + actID[:8]
		if _, err := pool.Exec(ctx, `
			CREATE FUNCTION `+trigFn+`() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF NEW.id = '`+actID+`'::uuid AND NEW.visibility = 'public' THEN
					RAISE EXCEPTION 'simulated second action failure';
				END IF;
				RETURN NEW;
			END;
			$$;
			CREATE TRIGGER `+trigFn+` BEFORE UPDATE ON activities
			FOR EACH ROW EXECUTE FUNCTION `+trigFn+`();
		`); err != nil {
			t.Fatalf("create failure trigger: %v", err)
		}
		defer func() {
			_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+trigFn+` ON activities; DROP FUNCTION IF EXISTS `+trigFn+`();`)
		}()
		insertRule(t, userID, "Virtual then failing visibility",
			`[{"field":"sport_type","op":"eq","value":"running"}]`,
			`[
				{"action":"set_virtual","params":{"virtual":true}},
				{"action":"set_visibility","params":{"visibility":"public"}}
			]`)

		err := h.reprocessActivity(ctx, actID, userID, map[string]bool{"tags": true}, 0, true, nil)
		if err == nil {
			t.Fatalf("expected error from failing second rule action, got nil")
		}

		// '1k' is no category of its own, so a new calculation removes it.
		var stale, total int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE category = '1k'), COUNT(*) FROM best_efforts WHERE activity_id = $1`, actID).Scan(&stale, &total); err != nil {
			t.Fatalf("count best efforts: %v", err)
		}
		if stale != 0 || total == 0 {
			t.Fatalf("%d best efforts after partial recompute rule failure, %d of them old; want new ones only", total, stale)
		}
	})
}

func TestApplyRulesToActivityFailsBeforeMutatingOnBeforeSnapshotError(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)
	h := &Handler{DB: db}

	rule := model.AutomationRule{
		ID:               uuid.NewString(),
		UserID:           userID,
		Name:             "Mark virtual",
		IsActive:         true,
		TriggerEvent:     "on_manual_apply",
		ApplyRetroactive: true,
		ConditionsLogic:  "and",
		Conditions:       json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions:          json.RawMessage(`[{"action":"set_virtual","params":{"virtual":true}}]`),
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.ApplyRulesToActivityBatch(canceledCtx, actID, userID, []model.AutomationRule{rule}, automation.Manual); err == nil {
		t.Fatalf("expected before-snapshot error with cancelled context, got nil")
	}
	var isVirtual bool
	if err := pool.QueryRow(ctx, `SELECT is_virtual FROM activities WHERE id = $1`, actID).Scan(&isVirtual); err != nil {
		t.Fatalf("query is_virtual: %v", err)
	}
	if isVirtual {
		t.Fatalf("activity mutated despite before-snapshot read failure")
	}

	otherUserID := insertTestUser(t, pool)
	if err := h.ApplyRulesToActivityBatch(ctx, actID, otherUserID, []model.AutomationRule{rule}, automation.Manual); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("cross-user ApplyRulesToActivityBatch err = %v, want database.ErrNotFound", err)
	}
}

func TestUpdateActivitySurfacesPostCommitReconcileErrorWithoutRollback(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)

	h := &Handler{
		DB: db,
		ActivitySync: &activitysync.Reconciler{
			DB: db,
			RefreshFilePath: func(context.Context, string, string) error {
				return errors.New("simulated shadowfs rename failure")
			},
		},
	}

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/activities/"+actID, bytes.NewReader([]byte(`{"title":"Committed Title"}`)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", actID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.UpdateActivity(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PATCH status on post-commit reconcile error = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}

	// Primary mutation remains committed (not rolled back).
	act, err := db.GetActivity(ctx, actID)
	if err != nil || act == nil {
		t.Fatalf("reload activity: %v", err)
	}
	if act.Title == nil || *act.Title != "Committed Title" {
		t.Fatalf("primary update was not preserved: title = %v, want Committed Title", act.Title)
	}
}

func TestAssignActivitiesToTagSurfacesPostCommitReconcileError(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()
	runID := insertHandlerSyncActivity(t, db, userID, "running")
	indoorTagID := mustHandlerSystemTagID(t, db, userID, "Indoor")

	h.ActivitySync = &activitysync.Reconciler{
		DB: db,
		RefreshFilePath: func(context.Context, string, string) error {
			return errors.New("simulated file path failure")
		},
	}

	body, _ := json.Marshal(map[string]any{"activity_ids": []string{runID}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tags/"+indoorTagID+"/assign-activities", bytes.NewReader(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", indoorTagID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	h.AssignActivitiesToTag(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("AssignActivitiesToTag status on reconcile failure = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}

	var isIndoor bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_indoor FROM activities WHERE id = $1`, runID).Scan(&isIndoor); err != nil {
		t.Fatalf("query is_indoor: %v", err)
	}
	if !isIndoor {
		t.Fatalf("primary tag mutation was not preserved: is_indoor = false, want true")
	}
}

// A writer can make a track visible between the rule's initial read and its
// update. Both outer snapshots then say "excluded" even though the rule must
// hide the newly published line without erasing its geometry.
func TestApplyRulesReconcilesInterveningHeatmapChange(t *testing.T) {
	pool := fusionTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	userID := insertTestUser(t, pool)
	id := insertMinimalActivity(t, h.DB, userID)
	if _, err := pool.Exec(ctx, "UPDATE activities SET has_gps=true, exclude_from_heatmap=true WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(ctx, "UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `WITH track AS (
		INSERT INTO activity_tracks(activity_id,track_full) VALUES ($2,ST_GeomFromText('LINESTRING(1 2,1.01 2.01)',4326))
		RETURNING track_full
	) INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
		SELECT $1,$2,'cycling',CURRENT_DATE,track_full,ST_Transform(track_full,3857) FROM track`, userID, id); err != nil {
		t.Fatal(err)
	}
	rule := model.AutomationRule{
		ID: uuid.NewString(), UserID: userID, Name: "Exclude ride", IsActive: true,
		TriggerEvent: "on_manual_apply", ConditionsLogic: "and",
		Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`),
		Actions:    json.RawMessage(`[{"action":"set_field","params":{"field":"exclude_from_heatmap","value":true}}]`),
	}
	done := make(chan error, 1)
	go func() {
		done <- h.ApplyRulesToActivityBatch(ctx, id, userID, []model.AutomationRule{rule}, automation.Manual)
	}()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
            SELECT FROM pg_locks held JOIN pg_locks waiter USING (transactionid)
            WHERE held.pid=pg_backend_pid() AND held.granted AND NOT waiter.granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("rule ended before the competing write committed: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var excluded, visible, stored bool
	if err := pool.QueryRow(ctx, `SELECT a.exclude_from_heatmap, r.permitted, EXISTS(SELECT FROM heatmap_lines WHERE activity_id=$1)
		FROM activities a CROSS JOIN skadia_map_recordings(a.user_id,ARRAY[a.id]) r WHERE a.id=$1 AND r.activity_id=a.id`,
		id).Scan(&excluded, &visible, &stored); err != nil {
		t.Fatal(err)
	}
	if !excluded || visible || !stored {
		t.Fatalf("excluded=%t visible=%t stored=%t, want a hidden but stored line", excluded, visible, stored)
	}
}
