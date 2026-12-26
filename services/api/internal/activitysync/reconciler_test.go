package activitysync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestChangeDetectors_NoOpAndFields(t *testing.T) {
	base := &model.Activity{
		ID:                 "a1",
		UserID:             "u1",
		Title:              new("Morning Run"),
		SportType:          "running",
		SubType:            new("trail"),
		Tags:               []string{"Ridge"},
		Visibility:         "private",
		DistanceM:          new(10000.0),
		ElevationGainM:     new(250.0),
		WorkoutFeel:        new(4),
		WorkoutRpe:         new(6),
		LocationLat:        new(47.1),
		LocationLng:        new(11.2),
		GearID:             new("g1"),
		Description:        new("notes"),
		Source:             new("fit"),
		ExcludeFromHeatmap: false,
	}
	clone := *base
	clone.Tags = append([]string(nil), base.Tags...)

	if ValueCheckInputChanged(base, &clone) ||
		HeatmapInputChanged(base, &clone) ||
		BestEffortInputChanged(base, &clone) ||
		RunningFormInputChanged(base, &clone) ||
		SidecarInputChanged(base, &clone) ||
		FilePathInputChanged(base, &clone) {
		t.Fatalf("identical snapshots must report no change")
	}

	// DistanceM change (e.g. from synchronous totals) triggers sidecar update only.
	distChanged := clone
	distChanged.DistanceM = new(10500.0)
	if !SidecarInputChanged(base, &distChanged) {
		t.Fatalf("expected DistanceM change to trigger sidecar refresh")
	}
	if FilePathInputChanged(base, &distChanged) {
		t.Fatalf("DistanceM change should not trigger file path refresh")
	}

	// ExcludeFromStats triggers the sidecar only.
	statsChanged := clone
	statsChanged.ExcludeFromStats = true
	if !SidecarInputChanged(base, &statsChanged) {
		t.Fatalf("expected ExcludeFromStats to trigger the sidecar")
	}
	if BestEffortInputChanged(base, &statsChanged) || HeatmapInputChanged(base, &statsChanged) || FilePathInputChanged(base, &statsChanged) {
		t.Fatalf("ExcludeFromStats must not trigger best efforts, heatmap or file path")
	}

	// All independent area changes belong in the companion, even when
	// neither of the old switches changes.
	counting := clone
	counting.Counting = model.LegacyCounting(false, false)
	for _, area := range model.CountingAreas {
		changed := clone
		changed.Counting = model.LegacyCounting(false, false)
		changed.Counting[area] = false
		if !SidecarInputChanged(&counting, &changed) {
			t.Errorf("changing %s must refresh the companion", area)
		}
	}

	// Settings that limit what others see belong in the companion file only.
	mapHidden, dataHidden := clone, clone
	mapHidden.HideMap = true
	dataHidden.DataVisibility = map[string]any{"heart_rate": false}
	for _, after := range []*model.Activity{&mapHidden, &dataHidden} {
		if !SidecarInputChanged(base, after) || HeatmapInputChanged(base, after) || FilePathInputChanged(base, after) {
			t.Fatalf("hide_map and data_visibility must trigger the sidecar only")
		}
	}

	// RunningFormInputChanged detects both leaving and entering running.
	cycling := clone
	cycling.SportType = "cycling"
	if !RunningFormInputChanged(base, &cycling) {
		t.Fatalf("expected running->cycling to trigger running form reconciliation")
	}
	if !RunningFormInputChanged(&cycling, base) {
		t.Fatalf("expected cycling->running to trigger running form reconciliation")
	}

	// ForceFilePathRefresh runs callback even when before == after.
	called := false
	rec := &Reconciler{
		RefreshFilePath: func(_ context.Context, userID, activityID string) error {
			called = (userID == "u1" && activityID == "a1")
			return nil
		},
	}
	if _, err := rec.ReconcileAfterChange(context.Background(), base, &clone, ReconcileOptions{}); err != nil {
		t.Fatalf("no-op reconcile: %v", err)
	}
	if called {
		t.Fatalf("RefreshFilePath should not run on identical snapshot without force")
	}
	if _, err := rec.ReconcileAfterChange(context.Background(), base, &clone, ReconcileOptions{ForceFilePathRefresh: true}); err != nil {
		t.Fatalf("forced reconcile: %v", err)
	}
	if !called {
		t.Fatalf("RefreshFilePath must run when ForceFilePathRefresh is true")
	}
}

func TestReconcileAfterChange_HeatmapVirtualAndSportSideEffects(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	actID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "sync_"+userID[:8], "sync_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	startedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	// Insert running activity with GPS track, heatmap row, running_form metrics, and stale running best_effort.
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, title, sport_type, has_gps, is_virtual, exclude_from_heatmap,
			started_at, distance_m, elapsed_time_s, running_form_duty_factor, running_form_tier
		)
		VALUES ($1, $2, 'Run One', 'running', true, false, false, $3, 10000, 3000, 0.35, 2)
	`, actID, userID, startedAt); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, activity_date, geom)
		VALUES ($1, $2, 'running', CURRENT_DATE, ST_SetSRID(ST_MakePoint(11.0, 47.0), 4326))
	`, userID, actID); err != nil {
		t.Fatalf("insert heatmap point: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO best_efforts (user_id, activity_id, sport_group, category, elapsed_time_s, achieved_at)
		VALUES ($1, $2, 'running', '1k', 240, NOW())
	`, userID, actID); err != nil {
		t.Fatalf("insert best effort: %v", err)
	}
	// Seed a 16-minute running-dynamics stream so entering running rebuilds running_form.
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_streams (activity_id, time, ground_contact_time_ms, cadence)
		SELECT $1, $2::timestamptz + (gs * INTERVAL '1 second'), 250, 180
		FROM generate_series(0, 960) AS gs
	`, actID, startedAt); err != nil {
		t.Fatalf("insert running dynamics stream: %v", err)
	}

	var refreshedCount int
	rec := &Reconciler{
		DB:          db,
		BestEfforts: &bestefforts.Service{Store: db},
		RefreshFilePath: func(_ context.Context, uid, aid string) error {
			if uid == userID && aid == actID {
				refreshedCount++
			}
			return nil
		},
	}

	// 1. ApplyRuleChange sets is_virtual=true -> enforces exclude_from_heatmap=true,
	//    ReconcileAfterChange removes heatmap rows.
	before, err := db.GetActivity(ctx, actID)
	if err != nil || before == nil {
		t.Fatalf("get before: %v", err)
	}
	mutated, err := db.ApplyRuleChange(ctx, userID, actID, "is_virtual", true)
	if err != nil || !mutated {
		t.Fatalf("ApplyRuleChange is_virtual=true: mutated=%v err=%v", mutated, err)
	}
	// Repeating the same change must be a no-op (mutated=false).
	mutatedAgain, err := db.ApplyRuleChange(ctx, userID, actID, "is_virtual", true)
	if err != nil || mutatedAgain {
		t.Fatalf("repeat is_virtual=true must be no-op: mutated=%v err=%v", mutatedAgain, err)
	}
	// Attempting exclude_from_heatmap=false while is_virtual=true must be a no-op.
	mutatedExcl, err := db.ApplyRuleChange(ctx, userID, actID, "exclude_from_heatmap", false)
	if err != nil || mutatedExcl {
		t.Fatalf("exclude_from_heatmap=false on virtual activity must be no-op: mutated=%v err=%v", mutatedExcl, err)
	}

	afterVirt, err := db.GetActivity(ctx, actID)
	if err != nil || afterVirt == nil {
		t.Fatalf("get afterVirt: %v", err)
	}
	if !afterVirt.IsVirtual || !afterVirt.ExcludeFromHeatmap {
		t.Fatalf("virtual invariant violated: is_virtual=%v exclude_from_heatmap=%v", afterVirt.IsVirtual, afterVirt.ExcludeFromHeatmap)
	}
	if _, err := rec.ReconcileAfterChange(ctx, before, afterVirt, ReconcileOptions{SyncBestEfforts: true}); err != nil {
		t.Fatalf("reconcile virtual: %v", err)
	}
	var hmCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_points WHERE activity_id = $1`, actID).Scan(&hmCount); err != nil {
		t.Fatalf("count heatmap: %v", err)
	}
	if hmCount != 0 {
		t.Fatalf("heatmap points = %d after is_virtual=true reconcile, want 0", hmCount)
	}
	if refreshedCount != 1 {
		t.Fatalf("RefreshFilePath count = %d, want 1", refreshedCount)
	}

	// 2. Sport change running -> cycling clears running_form and stale running best_efforts.
	mutatedSport, err := db.ApplyRuleChange(ctx, userID, actID, "sport_type", "cycling")
	if err != nil || !mutatedSport {
		t.Fatalf("ApplyRuleChange sport_type=cycling: mutated=%v err=%v", mutatedSport, err)
	}
	afterSport, err := db.GetActivity(ctx, actID)
	if err != nil || afterSport == nil {
		t.Fatalf("get afterSport: %v", err)
	}
	if _, err := rec.ReconcileAfterChange(ctx, afterVirt, afterSport, ReconcileOptions{SyncBestEfforts: true}); err != nil {
		t.Fatalf("reconcile sport change: %v", err)
	}

	// An older worker finishing its running computation must not restore it.
	if err := rec.ReconcileBestEffortsAndRunningForm(ctx, userID, actID, "running", false, true); err != nil {
		t.Fatalf("publish stale running computation: %v", err)
	}
	var rfDuty *float64
	if err := pool.QueryRow(ctx, `SELECT running_form_duty_factor FROM activities WHERE id = $1`, actID).Scan(&rfDuty); err != nil {
		t.Fatalf("select running_form_duty_factor: %v", err)
	}
	if rfDuty != nil {
		t.Fatalf("running_form_duty_factor was not cleared on running->cycling change: %v", *rfDuty)
	}
	var staleBE int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actID).Scan(&staleBE); err != nil {
		t.Fatalf("count stale best efforts: %v", err)
	}
	if staleBE != 0 {
		t.Fatalf("stale running best_efforts = %d after sport change, want 0", staleBE)
	}

	// 3. Sport change cycling -> running rebuilds running_form from stream.
	mutatedBack, err := db.ApplyRuleChange(ctx, userID, actID, "sport_type", "running")
	if err != nil || !mutatedBack {
		t.Fatalf("ApplyRuleChange sport_type=running: mutated=%v err=%v", mutatedBack, err)
	}
	afterRun, err := db.GetActivity(ctx, actID)
	if err != nil || afterRun == nil {
		t.Fatalf("get afterRun: %v", err)
	}
	if _, err := rec.ReconcileAfterChange(ctx, afterSport, afterRun, ReconcileOptions{SyncBestEfforts: true}); err != nil {
		t.Fatalf("reconcile enter running: %v", err)
	}
	// A delayed cleanup for the old cycling snapshot must not clear it.
	if err := rec.ReconcileBestEffortsAndRunningForm(ctx, userID, actID, "cycling", false, true); err != nil {
		t.Fatalf("publish stale cleanup: %v", err)
	}
	var rfTier *int
	if err := pool.QueryRow(ctx, `SELECT running_form_duty_factor, running_form_tier FROM activities WHERE id = $1`, actID).Scan(&rfDuty, &rfTier); err != nil {
		t.Fatalf("select rebuilt running_form: %v", err)
	}
	if rfDuty == nil || rfTier == nil || *rfTier < 1 {
		t.Fatalf("expected running_form rebuilt on cycling->running, got duty=%v tier=%v", rfDuty, rfTier)
	}
	// Another writer moves the activity out of running after the request
	// observed it. The edit then restores that same original sport.
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling', running_form_tier = NULL, running_form_duty_factor = NULL WHERE id=$1`, actID); err != nil {
		t.Fatalf("intervening sport change: %v", err)
	}
	lockedBefore, restored, err := db.UpdateActivityWithSnapshot(ctx, actID, userID, &model.ActivityUpdate{SportType: &afterRun.SportType})
	if err != nil || lockedBefore == nil || restored == nil || lockedBefore.SportType != "cycling" || restored.SportType != afterRun.SportType {
		t.Fatalf("edit did not capture the intervening sport under lock: %v", err)
	}
	if _, err := rec.ReconcileAfterChange(ctx, lockedBefore, restored, ReconcileOptions{SyncBestEfforts: true}); err != nil {
		t.Fatalf("reconcile restored sport: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT running_form_tier FROM activities WHERE id=$1`, actID).Scan(&rfTier); err != nil || rfTier == nil {
		t.Fatalf("restored running activity missing form: %v", err)
	}
}

func TestReconcileAfterChange_RealShadowFSSidecarAndFileMove(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	basePath := t.TempDir()
	userID := uuid.NewString()
	actID := uuid.NewString()
	fileID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "sfs_"+userID[:8], "sfs_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	oldRel := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", "SampleCity_running.fit")
	oldFull := filepath.Join(basePath, oldRel)
	if err := os.MkdirAll(filepath.Dir(oldFull), 0o755); err != nil {
		t.Fatalf("mkdir old: %v", err)
	}
	if err := os.WriteFile(oldFull, []byte("fit-bytes"), 0o644); err != nil {
		t.Fatalf("write fit file: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, is_electric, is_indoor, is_virtual, is_commute,
			exclude_from_heatmap, started_at, title, title_is_manual, start_city,
			distance_m, elapsed_time_s, elevation_gain_m, original_file_format, source, file_hash
		)
		VALUES ($1, $2, 'running', false, false, false, false,
		        false, '2024-03-15 14:30:00+00', 'Initial Run', true, 'SampleCity',
		        10000, 3200, 120, 'fit', 'upload', $3)
	`, actID, userID, uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_files (
			id, user_id, file_type, file_name, content_type, storage_backend,
			storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
		)
		VALUES ($1, $2, 'activity', 'sample.fit', 'application/octet-stream', 'local',
		        $3, 9, $4, 'activity', $5, false, 'active')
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
	renderer := shadowfs.NewSchemaRenderer()
	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, renderer, settingsStore, 0, 0, "", "", "",
	)
	rec := &Reconciler{
		DB:          db,
		ShadowFS:    localFS,
		BestEfforts: &bestefforts.Service{Store: db},
		RefreshFilePath: func(refreshCtx context.Context, uid, aid string) error {
			_, err := shadowfs.RefreshActivityFilePath(refreshCtx, shadowfs.ActivityFileRefreshRequest{
				Pool:       pool,
				Settings:   settingsStore,
				Renderer:   renderer,
				BasePath:   basePath,
				UserID:     uid,
				ActivityID: aid,
			})
			return err
		},
	}

	before, err := db.GetActivity(ctx, actID)
	if err != nil || before == nil {
		t.Fatalf("get before: %v", err)
	}
	if mutated, err := db.ApplyRuleChange(ctx, userID, actID, "sport_type", "cycling"); err != nil || !mutated {
		t.Fatalf("ApplyRuleChange sport_type=cycling: mutated=%v err=%v", mutated, err)
	}
	if mutated, err := db.ApplyRuleChange(ctx, userID, actID, "is_virtual", true); err != nil || !mutated {
		t.Fatalf("ApplyRuleChange is_virtual=true: mutated=%v err=%v", mutated, err)
	}
	after, err := db.GetActivity(ctx, actID)
	if err != nil || after == nil {
		t.Fatalf("get after: %v", err)
	}

	if _, err := rec.ReconcileAfterChange(ctx, before, after, ReconcileOptions{SyncBestEfforts: true}); err != nil {
		t.Fatalf("ReconcileAfterChange: %v", err)
	}

	var storagePath string
	var hasSidecar bool
	if err := pool.QueryRow(ctx, `SELECT storage_path, has_sidecar FROM user_files WHERE id = $1`, fileID).Scan(&storagePath, &hasSidecar); err != nil {
		t.Fatalf("query user_files: %v", err)
	}
	if storagePath == oldRel {
		t.Fatalf("storage_path did not move from %q", oldRel)
	}
	if !hasSidecar {
		t.Fatalf("user_files.has_sidecar = false, want true")
	}

	newFull := filepath.Join(basePath, storagePath)
	if _, err := os.Stat(oldFull); !os.IsNotExist(err) {
		t.Fatalf("old activity file still exists at %q (err=%v)", oldFull, err)
	}
	if _, err := os.Stat(oldFull + ".meta"); !os.IsNotExist(err) {
		t.Fatalf("old .meta sidecar still exists at %q (err=%v)", oldFull+".meta", err)
	}
	if _, err := os.Stat(newFull); err != nil {
		t.Fatalf("moved activity file missing at %q: %v", newFull, err)
	}
	metaBytes, err := os.ReadFile(newFull + ".meta")
	if err != nil {
		t.Fatalf("read moved .meta sidecar at %q: %v", newFull+".meta", err)
	}
	meta, err := sidecar.ReadMeta(metaBytes)
	if err != nil {
		t.Fatalf("parse .meta sidecar: %v", err)
	}
	if meta.SportType != "cycling" {
		t.Fatalf(".meta sport_type = %q, want cycling", meta.SportType)
	}
	if !meta.IsVirtual || !meta.ExcludeFromHeatmap {
		t.Fatalf(".meta virtual/heatmap flags = (%v, %v), want (true, true)", meta.IsVirtual, meta.ExcludeFromHeatmap)
	}
	if meta.Title != "Initial Run" || !meta.TitleIsManual {
		t.Fatalf(".meta title = (%q, manual=%v), want ('Initial Run', true)", meta.Title, meta.TitleIsManual)
	}
}

func TestReconcileAfterChange_AuthoritativeReloadAndErrorPropagation(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	basePath := t.TempDir()
	userID := uuid.NewString()
	actID := uuid.NewString()
	fileID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_files WHERE id = $1`, fileID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "auth_"+userID[:8], "auth_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	relPath := filepath.Join(userID, shadowfs.DirForType("activity"), "2024", "run.fit")
	fullPath := filepath.Join(basePath, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte("fit"), 0o644); err != nil {
		t.Fatalf("write fit: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, title, sport_type, is_indoor, started_at, distance_m, elevation_gain_m,
			elapsed_time_s, original_file_format, source, file_hash
		)
		VALUES ($1, $2, 'Reload Check', 'running', false, '2024-04-01 09:00:00+00', 12345, 321,
		        3600, 'fit', 'upload', $3)
	`, actID, userID, uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_files (
			id, user_id, file_type, file_name, content_type, storage_backend,
			storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status
		)
		VALUES ($1, $2, 'activity', 'run.fit', 'application/octet-stream', 'local',
		        $3, 3, $4, 'activity', $5, false, 'active')
	`, fileID, userID, relPath, uuid.NewString(), actID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, actID); err != nil {
		t.Fatalf("link file_id: %v", err)
	}

	// Simulate a concurrent totals update: DB already has distance_m=12345 and
	// is_indoor=true (so ApplyActivityTotals sees EffectiveChanged=false), while
	// the caller passes a stale `after` snapshot still carrying distance_m=9000.
	if _, err := pool.Exec(ctx, `UPDATE activities SET is_indoor = true WHERE id = $1`, actID); err != nil {
		t.Fatalf("set is_indoor: %v", err)
	}
	authoritative, err := db.GetActivity(ctx, actID)
	if err != nil || authoritative == nil {
		t.Fatalf("get authoritative: %v", err)
	}
	before := *authoritative
	before.IsIndoor = false
	before.DistanceM = new(9000.0)

	staleAfter := *authoritative
	staleAfter.DistanceM = new(9000.0)

	localFS := shadowfs.NewUnifiedShadowFS(
		pool, shadowfs.NewLocalBackend(basePath), nil, "local",
		basePath, shadowfs.NewSchemaRenderer(), nil, 0, 0, "", "", "",
	)
	rec := &Reconciler{
		DB:       db,
		ShadowFS: localFS,
	}

	reconciled, err := rec.ReconcileAfterChange(ctx, &before, &staleAfter, ReconcileOptions{
		SyncBestEfforts: true,
		SkipFilePath:    true,
	})
	if err != nil {
		t.Fatalf("ReconcileAfterChange: %v", err)
	}
	if reconciled == nil || reconciled.DistanceM == nil || *reconciled.DistanceM != 12345 {
		t.Fatalf("reconciled.DistanceM = %v, want authoritative 12345", reconciled.DistanceM)
	}
	metaBytes, err := os.ReadFile(fullPath + ".meta")
	if err != nil {
		t.Fatalf("read .meta sidecar: %v", err)
	}
	meta, err := sidecar.ReadMeta(metaBytes)
	if err != nil {
		t.Fatalf("parse .meta sidecar: %v", err)
	}
	if meta.DistanceM != 12345 {
		t.Fatalf(".meta DistanceM = %v, want authoritative 12345", meta.DistanceM)
	}

	// Actionable errors (e.g. cancelled context on totals/heatmap/running-form)
	// must be propagated rather than logged and discarded.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	cyclingAfter := *authoritative
	cyclingAfter.SportType = "cycling"
	cyclingAfter.ExcludeFromHeatmap = true
	if _, err := rec.ReconcileAfterChange(canceledCtx, &before, &cyclingAfter, ReconcileOptions{
		SyncBestEfforts: true,
		SkipSidecar:     true,
		SkipFilePath:    true,
	}); err == nil {
		t.Fatalf("expected actionable error from cancelled reconciliation, got nil")
	}
}

type failingCompanionShadowFS struct {
	shadowfs.ShadowFS
	err error
}

func (f failingCompanionShadowFS) PutCompanion(context.Context, string, string, string, []byte) error {
	return f.err
}

func waitForAdvisoryLockWaiters(t *testing.T, pool *pgxpool.Pool, query string, args []any, wantWaiters int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := pool.QueryRow(context.Background(), query, args...).Scan(&waiting); err != nil {
			t.Fatalf("poll pg_locks: %v", err)
		}
		if waiting >= wantWaiters {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d blocked advisory lock waiters", wantWaiters)
}

func TestReconcileAfterChange_PropagatesSidecarAndFilePathErrors(t *testing.T) {
	errSidecar := errors.New("sidecar storage full")
	errFilePath := errors.New("shadowfs rename failed")

	fileID := "file-1"
	before := &model.Activity{
		ID:        "act-1",
		UserID:    "user-1",
		FileID:    &fileID,
		Title:     new("Old Title"),
		SportType: "running",
	}
	after := *before
	after.Title = new("New Title")

	rec := &Reconciler{
		ShadowFS: failingCompanionShadowFS{err: errSidecar},
		RefreshFilePath: func(context.Context, string, string) error {
			return errFilePath
		},
	}

	_, err := rec.ReconcileAfterChange(context.Background(), before, &after, ReconcileOptions{
		SkipHeatmap: true,
	})
	if err == nil {
		t.Fatalf("expected joined error from failing sidecar and file path refresh, got nil")
	}
	if !errors.Is(err, errSidecar) {
		t.Fatalf("reconcile error %v does not wrap sidecar error %v", err, errSidecar)
	}
	if !errors.Is(err, errFilePath) {
		t.Fatalf("reconcile error %v does not wrap file path error %v", err, errFilePath)
	}
}

func TestReconcileAfterChange_BestEffortsConcurrentConvergenceAndTimeout(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	actA := uuid.NewString()
	actB := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "lock_"+userID[:8], "lock_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, title, sport_type, started_at, distance_m, elevation_gain_m, elapsed_time_s
		)
		VALUES
			($1, $3, 'Lock Run A', 'running', '2024-05-01 08:00:00+00', 10000, 150, 3000),
			($2, $3, 'Lock Ride B', 'cycling', '2024-05-02 08:00:00+00', 25000, 300, 3600)
	`, actA, actB, userID); err != nil {
		t.Fatalf("insert activities: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO best_efforts (user_id, activity_id, sport_group, category, elapsed_time_s, achieved_at)
		VALUES
			($1, $2, 'running', '1k', 240, NOW()),
			($1, $3, 'cycling', '5k', 420, NOW())
	`, userID, actA, actB); err != nil {
		t.Fatalf("insert best efforts: %v", err)
	}

	beforeA, err := db.GetActivity(ctx, actA)
	if err != nil || beforeA == nil {
		t.Fatalf("get beforeA: %v", err)
	}
	if mutated, err := db.ApplyRuleChange(ctx, userID, actA, "sport_type", "cycling"); err != nil || !mutated {
		t.Fatalf("ApplyRuleChange actA sport_type=cycling: mutated=%v err=%v", mutated, err)
	}
	if mutated, err := db.ApplyRuleChange(ctx, userID, actB, "sport_type", "running"); err != nil || !mutated {
		t.Fatalf("ApplyRuleChange actB sport_type=running: mutated=%v err=%v", mutated, err)
	}
	afterA, err := db.GetActivity(ctx, actA)
	if err != nil || afterA == nil {
		t.Fatalf("get afterA: %v", err)
	}
	afterB, err := db.GetActivity(ctx, actB)
	if err != nil || afterB == nil {
		t.Fatalf("get afterB: %v", err)
	}

	rec := &Reconciler{
		DB:          db,
		BestEfforts: &bestefforts.Service{Store: db},
	}

	// 1. Context timeout under lock contention returns an explicit error and
	//    never drops/deletes existing best efforts.
	_, unlock, err := db.AcquireBestEffortLock(ctx, userID)
	if err != nil {
		t.Fatalf("AcquireBestEffortLock: %v", err)
	}
	defer unlock()
	timeoutCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	_, timeoutErr := rec.ReconcileAfterChange(timeoutCtx, beforeA, afterA, ReconcileOptions{
		SyncBestEfforts: true,
		SkipHeatmap:     true,
		SkipSidecar:     true,
		SkipFilePath:    true,
	})
	cancel()
	if !errors.Is(timeoutErr, context.DeadlineExceeded) {
		unlock()
		t.Fatalf("expected context.DeadlineExceeded when best-effort lock wait times out, got: %v", timeoutErr)
	}

	var runningCountA int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actA).Scan(&runningCountA); err != nil {
		unlock()
		t.Fatalf("count running best efforts after timeout: %v", err)
	}
	if runningCountA != 1 {
		unlock()
		t.Fatalf("running best_efforts = %d after lock timeout, want 1 (timeout must not delete existing groups)", runningCountA)
	}

	// A separate pool with a single slot must be free between lock attempts.
	// Once the barrier is released each worker must finish all reads and
	// writes without acquiring another connection.
	cfg := pool.Config()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	small, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	tinyDB := &database.DB{Pool: small}
	tiny := &Reconciler{DB: tinyDB, BestEfforts: &bestefforts.Service{Store: tinyDB}}
	runCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, act := range []*model.Activity{afterA, afterB} {
		wg.Go(func() {
			errs <- tiny.ReconcileBestEffortsAndRunningForm(runCtx, userID, act.ID, act.SportType, true, true)
		})
	}
	// The initial two calls cannot reach their loaders until we release the
	// barrier. Additional checkouts prove the sole slot was returned on busy.
	deadline := time.Now().Add(3 * time.Second)
	for small.Stat().AcquireCount() < 4 {
		if time.Now().After(deadline) {
			t.Fatal("best effort lock waiters did not release the only pool connection")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Release the initial barrier lock; both contending goroutines must serialize
	// and complete automatically with zero manual retries.
	unlock()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ReconcileAfterChange failed: %v", err)
		}
	}

	var cyclingCountA, cyclingCountB, runningCountB int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actA).Scan(&runningCountA); err != nil {
		t.Fatalf("count actA running: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'cycling'`, actA).Scan(&cyclingCountA); err != nil {
		t.Fatalf("count actA cycling: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'cycling'`, actB).Scan(&cyclingCountB); err != nil {
		t.Fatalf("count actB cycling: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running'`, actB).Scan(&runningCountB); err != nil {
		t.Fatalf("count actB running: %v", err)
	}
	if runningCountA != 0 || cyclingCountA == 0 {
		t.Fatalf("actA best_efforts after concurrent convergence: running=%d cycling=%d, want 0 and >0", runningCountA, cyclingCountA)
	}
	if cyclingCountB != 0 || runningCountB == 0 {
		t.Fatalf("actB best_efforts after concurrent convergence: cycling=%d running=%d, want 0 and >0", cyclingCountB, runningCountB)
	}
	jobID, err := db.InsertBackgroundJob(runCtx, userID, "recalc_best_efforts", nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	progress := func(ctx context.Context, p bestefforts.RecalcProgress) {
		if err := tinyDB.UpdateBackgroundJobTotal(ctx, jobID, int64(p.Total)); err != nil {
			t.Fatalf("update job total: %v", err)
		}
		if err := tinyDB.UpdateBackgroundJobProgress(ctx, jobID, int64(p.Done)); err != nil {
			t.Fatalf("update job progress: %v", err)
		}
		if err := tinyDB.UpdateBackgroundJobMetadata(ctx, jobID, []byte(`{"checkpoint":true}`)); err != nil {
			t.Fatalf("update job checkpoint: %v", err)
		}
	}
	if err := tiny.BestEfforts.RecalcAll(runCtx, userID, progress); err != nil {
		t.Fatalf("bulk recomputation with one pool slot: %v", err)
	}
}

func TestReconcileAfterChange_ConcurrentSportVsVirtualHeatmapSerialization(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	actID := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, userID, "hmrace_"+userID[:8], "hmrace_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, title, sport_type, has_gps, is_virtual, exclude_from_heatmap,
			started_at, distance_m, elapsed_time_s
		)
		VALUES ($1, $2, 'Race Run', 'running', true, false, false, '2024-06-15 08:00:00+00', 5000, 1500)
	`, actID, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES ($1,
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001), ST_MakePoint(11.002, 47.002)]), 4326),
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001), ST_MakePoint(11.002, 47.002)]), 4326),
		   ST_Envelope(ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.002, 47.002)]), 4326)),
		   3)
	`, actID); err != nil {
		t.Fatalf("insert track: %v", err)
	}

	rec := &Reconciler{DB: db}

	seedHeatmapAndCache := func(t *testing.T) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			UPDATE activities SET sport_type = 'running', has_gps = true, is_virtual = false, exclude_from_heatmap = false
			WHERE id = $1
		`, actID); err != nil {
			t.Fatalf("reset activity: %v", err)
		}
		if err := db.RebuildActivityHeatmapAtomic(ctx, userID, actID); err != nil {
			t.Fatalf("seed RebuildActivityHeatmapAtomic: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO terra_incognita_cache (user_id, radius_m, rings, area_km2, heatmap_count, computed_at)
			VALUES ($1, 1000, ARRAY['{}','{}','{}','{}','{}'], 1.5, 1, NOW())
			ON CONFLICT (user_id) DO UPDATE SET heatmap_count = 1, computed_at = NOW()
		`, userID); err != nil {
			t.Fatalf("seed terra_incognita_cache: %v", err)
		}
		var lines int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lines); err != nil || lines == 0 {
			t.Fatalf("expected seeded heatmap_lines > 0, got %d (err=%v)", lines, err)
		}
	}

	assertZeroHeatmapAndClearedCache := func(t *testing.T) {
		t.Helper()
		var lines, points, cacheRows int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lines); err != nil {
			t.Fatalf("count heatmap_lines: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_points WHERE activity_id = $1`, actID).Scan(&points); err != nil {
			t.Fatalf("count heatmap_points: %v", err)
		}
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM terra_incognita_cache WHERE user_id = $1`, userID).Scan(&cacheRows); err != nil {
			t.Fatalf("count terra_incognita_cache: %v", err)
		}
		if lines != 0 || points != 0 {
			t.Fatalf("ineligible activity heatmap rows = (lines=%d, points=%d), want (0, 0)", lines, points)
		}
		if cacheRows != 0 {
			t.Fatalf("terra_incognita_cache rows = %d after heatmap rebuild commit, want 0", cacheRows)
		}
	}

	t.Run("retained track cannot restore heatmap without GPS", func(t *testing.T) {
		seedHeatmapAndCache(t)
		before, err := db.GetActivity(ctx, actID)
		if err != nil || before == nil {
			t.Fatalf("get activity: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET has_gps = false WHERE id = $1`, actID); err != nil {
			t.Fatal(err)
		}
		after := *before
		after.HasGPS = false
		if _, err := rec.ReconcileAfterChange(ctx, before, &after, ReconcileOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.BackfillHeatmapAll(ctx, userID); err != nil {
			t.Fatal(err)
		}
		assertZeroHeatmapAndClearedCache(t)
	})

	const heatmapLockWaiterQuery = `
		SELECT COUNT(*)
		FROM pg_locks
		WHERE locktype = 'advisory'
		  AND objsubid = 2
		  AND NOT granted
		  AND classid = (hashtext('skadia_heatmap_activity')::bigint & x'ffffffff'::bigint)::oid
		  AND objid = (hashtext($1::text)::bigint & x'ffffffff'::bigint)::oid
	`

	t.Run("older sport rebuild arriving after virtual edit cannot re-insert", func(t *testing.T) {
		seedHeatmapAndCache(t)

		beforeSport, err := db.GetActivity(ctx, actID)
		if err != nil || beforeSport == nil {
			t.Fatalf("get beforeSport: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling' WHERE id = $1`, actID); err != nil {
			t.Fatalf("commit sport edit: %v", err)
		}
		// Stale snapshot from the older sport edit (still non-virtual).
		staleAfterSport, err := db.GetActivity(ctx, actID)
		if err != nil || staleAfterSport == nil {
			t.Fatalf("get staleAfterSport: %v", err)
		}

		// Newer virtual edit commits before the older sport rebuild runs.
		if _, err := pool.Exec(ctx, `UPDATE activities SET is_virtual = true, exclude_from_heatmap = true WHERE id = $1`, actID); err != nil {
			t.Fatalf("commit virtual edit: %v", err)
		}

		// Session 2 holds the per-activity heatmap advisory lock while clearing rows.
		txVirt, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin txVirt: %v", err)
		}
		defer txVirt.Rollback(ctx) //nolint:errcheck
		if _, err := txVirt.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia_heatmap_activity'), hashtext($1::text))`, actID); err != nil {
			t.Fatalf("txVirt advisory lock: %v", err)
		}
		if _, err := txVirt.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, actID); err != nil {
			t.Fatalf("txVirt delete lines: %v", err)
		}
		if _, err := txVirt.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, actID); err != nil {
			t.Fatalf("txVirt delete points: %v", err)
		}

		// Session 1 (older sport edit with stale snapshot) attempts to reconcile heatmap.
		sportDone := make(chan error, 1)
		go func() {
			_, recErr := rec.ReconcileAfterChange(ctx, beforeSport, staleAfterSport, ReconcileOptions{
				SyncBestEfforts: true,
				SkipSidecar:     true,
				SkipFilePath:    true,
			})
			sportDone <- recErr
		}()

		waitForAdvisoryLockWaiters(t, pool, heatmapLockWaiterQuery, []any{actID}, 1)

		if err := txVirt.Commit(ctx); err != nil {
			t.Fatalf("commit txVirt: %v", err)
		}
		if err := <-sportDone; err != nil {
			t.Fatalf("stale sport reconcile failed: %v", err)
		}
		assertZeroHeatmapAndClearedCache(t)
	})

	t.Run("older sport rebuild finishing before virtual rebuild is cleared by serialized virtual rebuild", func(t *testing.T) {
		seedHeatmapAndCache(t)

		// Session 1 starts an older sport rebuild (holds advisory lock + FOR KEY SHARE).
		txSport, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin txSport: %v", err)
		}
		defer txSport.Rollback(ctx) //nolint:errcheck
		if _, err := txSport.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia_heatmap_activity'), hashtext($1::text))`, actID); err != nil {
			t.Fatalf("txSport advisory lock: %v", err)
		}
		var lockedID string
		if err := txSport.QueryRow(ctx, `SELECT id::text FROM activities WHERE id = $1 FOR KEY SHARE`, actID).Scan(&lockedID); err != nil {
			t.Fatalf("txSport FOR KEY SHARE: %v", err)
		}

		// Newer virtual edit updates activities while txSport holds FOR KEY SHARE.
		if _, err := pool.Exec(ctx, `UPDATE activities SET is_virtual = true, exclude_from_heatmap = true WHERE id = $1`, actID); err != nil {
			t.Fatalf("commit virtual edit while FOR KEY SHARE held: %v", err)
		}

		// Session 2 (newer virtual heatmap rebuild) blocks on the per-activity advisory lock.
		virtDone := make(chan error, 1)
		go func() {
			virtDone <- db.RebuildActivityHeatmapAtomic(ctx, userID, actID)
		}()

		waitForAdvisoryLockWaiters(t, pool, heatmapLockWaiterQuery, []any{actID}, 1)

		// Session 1 writes its older cycling heatmap rows and commits.
		if _, err := txSport.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, actID); err != nil {
			t.Fatalf("txSport delete lines: %v", err)
		}
		if _, err := txSport.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, actID); err != nil {
			t.Fatalf("txSport delete points: %v", err)
		}
		if _, err := txSport.Exec(ctx, `
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			SELECT $1, $2, 'cycling', t.track_full, ST_Transform(t.track_full, 3857), '2024-06-15'::date
			FROM activity_tracks t WHERE t.activity_id = $2
		`, userID, actID); err != nil {
			t.Fatalf("txSport insert cycling line: %v", err)
		}
		if _, err := txSport.Exec(ctx, `
			INSERT INTO heatmap_points (user_id, activity_id, sport_type, activity_date, geom)
			VALUES ($1, $2, 'cycling', '2024-06-15'::date, ST_SetSRID(ST_MakePoint(11.0, 47.0), 4326))
		`, userID, actID); err != nil {
			t.Fatalf("txSport insert cycling point: %v", err)
		}
		if err := txSport.Commit(ctx); err != nil {
			t.Fatalf("commit txSport: %v", err)
		}

		if err := <-virtDone; err != nil {
			t.Fatalf("virtual rebuild failed: %v", err)
		}
		assertZeroHeatmapAndClearedCache(t)
	})

	t.Run("concurrent ReconcileAfterChange sport edit vs virtual edit converges to zero rows", func(t *testing.T) {
		seedHeatmapAndCache(t)

		beforeSport, err := db.GetActivity(ctx, actID)
		if err != nil || beforeSport == nil {
			t.Fatalf("get beforeSport: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling' WHERE id = $1`, actID); err != nil {
			t.Fatalf("commit sport edit: %v", err)
		}
		afterSport, err := db.GetActivity(ctx, actID)
		if err != nil || afterSport == nil {
			t.Fatalf("get afterSport: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET is_virtual = true, exclude_from_heatmap = true WHERE id = $1`, actID); err != nil {
			t.Fatalf("commit virtual edit: %v", err)
		}
		afterVirt, err := db.GetActivity(ctx, actID)
		if err != nil || afterVirt == nil {
			t.Fatalf("get afterVirt: %v", err)
		}

		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := rec.ReconcileAfterChange(ctx, beforeSport, afterSport, ReconcileOptions{
				SyncBestEfforts: true,
				SkipSidecar:     true,
				SkipFilePath:    true,
			})
			errs <- err
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := rec.ReconcileAfterChange(ctx, afterSport, afterVirt, ReconcileOptions{
				SyncBestEfforts: true,
				SkipSidecar:     true,
				SkipFilePath:    true,
			})
			errs <- err
		}()
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent ReconcileAfterChange failed: %v", err)
			}
		}
		assertZeroHeatmapAndClearedCache(t)
	})
}
