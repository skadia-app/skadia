package handler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func TestRecomputeMultisportLegUsesSessionHash(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)
	raw := encodeReprocessProfiles(t, []typedef.SubSport{typedef.SubSportMountain, typedef.SubSportEBikeFitness}, typedef.SportCycling, typedef.SportCycling)
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	parentID := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "multisport", "fit", raw)
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_hash=$2 WHERE id=$1`, parentID, hash); err != nil {
		t.Fatal(err)
	}
	var childID string
	if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,parent_id,sport_type,file_hash,started_at)
		VALUES($1,$2,'cycling',$3,$4) RETURNING id`, userID, parentID, importer.MultisportSessionHash(hash, 1), reprocessFITStart).Scan(&childID); err != nil {
		t.Fatal(err)
	}
	info, leg, err := h.loadMultisportLeg(ctx, userID, childID)
	if err != nil || !leg.IsElectric || leg.ElapsedTimeS != 1200 || leg.DistanceM != 6000 || info.FileID != "" {
		t.Fatalf("expected the second session alone: %v", err)
	}
	if _, _, err := h.loadMultisportLeg(ctx, uuid.NewString(), childID); !errors.Is(err, errNoOriginalFile) {
		t.Fatalf("wrong owner: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_hash='missing-session' WHERE id=$1`, childID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.loadMultisportLeg(ctx, userID, childID); !errors.Is(err, errReprocessParse) {
		t.Fatalf("missing leg should fail: %v", err)
	}
}

// syntheticFITHead is a 14-byte FIT header followed by a few payload bytes.
var syntheticFITHead = []byte{14, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T', 0x12, 0x34, 0x40, 0x00}

func insertOriginalFileTestActivity(t *testing.T, ctx context.Context, h *Handler, fs reimportTestShadowFS, userID, sportType, format string, data []byte) string {
	t.Helper()
	fileID := fs.store(t, h.DB.Pool, userID, data)
	start := time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC)
	var activityID string
	if err := h.DB.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash, file_id, original_file_format, original_filename)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'synthetic.bin')
		RETURNING id`, userID, sportType, start, start.Add(time.Minute), "hash-"+uuid.NewString(), fileID, format).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func TestLoadOriginalActivityFile_ParsesByContent(t *testing.T) {
	ctx := context.Background()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)

	activityID := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "cycling", "gpx", syntheticFITHead)
	info, data, err := h.loadOriginalActivityFile(ctx, activityID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if info.FileFormat != "fit" || len(data) != len(syntheticFITHead) {
		t.Fatalf("format = %q (len %d), want fit", info.FileFormat, len(data))
	}
}

func newRecorderMultisport(t *testing.T) (*Handler, string, string, [2]string) {
	t.Helper()
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)
	raw := encodeReprocessRecorderFIT(t, "Example", []typedef.SubSport{typedef.SubSportMountain, typedef.SubSportEBikeFitness}, typedef.SportCycling, typedef.SportCycling)
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	parent := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "multisport", "fit", raw)
	if _, err := pool.Exec(ctx, `UPDATE activities SET file_hash=$2 WHERE id=$1`, parent, hash); err != nil {
		t.Fatal(err)
	}
	var children [2]string
	for i := range children {
		if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,parent_id,sport_type,file_hash,started_at)
			VALUES($1,$2,'cycling',$3,$4) RETURNING id`, userID, parent, importer.MultisportSessionHash(hash, i),
			reprocessFITStart.Add(time.Duration(i)*20*time.Minute)).Scan(&children[i]); err != nil {
			t.Fatal(err)
		}
	}
	return h, userID, parent, children
}

func TestRecomputeDevicesBulkExpandsMultisportParent(t *testing.T) {
	ctx := t.Context()
	h, userID, parent, children := newRecorderMultisport(t)
	filter := database.ReprocessFilter{IDs: []string{parent, children[0], parent}, Scope: []string{"devices"}}
	processed, failed, err := h.runBulkRecompute(ctx, userID, filter, planForTest(t, h, map[string]bool{"devices": true}), &recordingReporter{})
	if err != nil || processed != 2 || failed != 0 {
		t.Fatalf("processed %d, failed %d, want both legs once: %v", processed, failed, err)
	}
	var linked, parents int
	if err := h.DB.Pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE a.parent_id = $2 AND d.product_name = 'Example'),
		       count(*) FILTER (WHERE a.id = $2 AND a.recording_device_id IS NOT NULL)
		FROM activities a LEFT JOIN devices d ON d.id = a.recording_device_id
		WHERE a.user_id = $1`, userID, parent).Scan(&linked, &parents); err != nil || linked != 2 || parents != 0 {
		t.Fatalf("recorder links on legs = %d, on parent = %d: %v", linked, parents, err)
	}
}

func TestRecomputeMultisportDevicesContinuesAfterFailedLeg(t *testing.T) {
	ctx := t.Context()
	h, userID, parent, ids := newRecorderMultisport(t)
	pool := h.DB.Pool
	if _, err := pool.Exec(ctx, "UPDATE activities SET file_hash='missing-session' WHERE id=$1", ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE activities SET elapsed_time_s=42 WHERE id=$1", parent); err != nil {
		t.Fatal(err)
	}
	children, err := h.DB.GetChildActivities(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := h.DB.InsertBackgroundJob(ctx, userID, "recompute_multisport", &parent, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id=$1", jobID)
	})
	h.runMultisportRecompute(t.Context(), jobID, parent, userID, children, planForTest(t, h, map[string]bool{"devices": true}))

	var status string
	var failures, progress int
	if err := pool.QueryRow(ctx, `
		SELECT status, (metadata->'params'->>'count')::int, progress_current
		FROM background_jobs WHERE id=$1`, jobID).Scan(&status, &failures, &progress); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || failures != 1 || progress != 3 {
		t.Fatalf("status = %s, failures = %d, progress = %d, want failed, 1, 3", status, failures, progress)
	}
	var linked, preserved bool
	if err := pool.QueryRow(ctx, `
		SELECT leg.recording_device_id IS NOT NULL, parent.elapsed_time_s = 42
		FROM activities leg JOIN activities parent ON parent.id=leg.parent_id
		WHERE leg.id=$1`, ids[1]).Scan(&linked, &preserved); err != nil || !linked || !preserved {
		t.Fatalf("second leg linked = %t, parent metrics preserved = %t: %v", linked, preserved, err)
	}
}

func TestRecomputeDevicesSplitExportedRecorders(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
	var merged string
	if err := pool.QueryRow(ctx, `
		INSERT INTO devices (user_id, type, manufacturer_id, product_id, serial_number, product_name)
		VALUES ($1, 'recorder', 255, 65535, 12345, 'Example B') RETURNING id`, userID).Scan(&merged); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"Example A", "Example B"}
	var ids []string
	for _, name := range names {
		raw := encodeReprocessRecorderFIT(t, name, nil, typedef.SportCycling)
		id := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "cycling", "fit", raw)
		ids = append(ids, id)
		exec(`UPDATE activities SET recording_device_id = $1, title = 'Keep' WHERE id = $2`, merged, id)
		exec(`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, source)
			  VALUES ($1, $2, $3, 'user')`, userID, id, gearID)
	}
	run := func(id string) error {
		return h.reprocessActivity(ctx, id, userID, map[string]bool{"devices": true}, 0, true, nil)
	}
	// Each type of user customization independently blocks an ambiguous split.
	checkProtected := func() {
		t.Helper()
		if err := run(ids[0]); !errors.Is(err, database.ErrRecorderConfigured) {
			t.Fatalf("expected protected recorder, got %v", err)
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1`, userID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("protected split left devices = %d, want 1: %v", count, err)
		}
	}
	exec(`UPDATE devices SET custom_name = 'My recorder' WHERE id = $1`, merged)
	checkProtected()
	exec(`UPDATE devices SET custom_name = NULL WHERE id = $1`, merged)
	exec(`INSERT INTO device_value_rules (user_id, device_id, metric, policy)
		  VALUES ($1, $2, 'distance', 'trust')`, userID, merged)
	checkProtected()
	exec(`DELETE FROM device_value_rules WHERE device_id = $1`, merged)
	exec(`INSERT INTO automation_rules (user_id, name, conditions, actions)
		  VALUES ($1, 'Example gear', jsonb_build_array(jsonb_build_object('field', 'recording_device_id', 'value', $2::text)), '[]')`, userID, merged)
	checkProtected()
	exec(`DELETE FROM automation_rules WHERE user_id = $1 AND name = 'Example gear'`, userID)

	for i, id := range ids {
		for range 2 {
			if err := run(id); err != nil {
				t.Fatal(err)
			}
		}
		var name string
		if err := pool.QueryRow(ctx, `
			SELECT d.product_name FROM activities a JOIN devices d ON d.id = a.recording_device_id
			JOIN activity_gear_assignments g ON g.activity_id = a.id
			JOIN activity_derived_recompute_queue q ON q.activity_id = a.id
			WHERE a.id = $1 AND d.user_id = $2 AND d.serial_number IS NULL
			  AND a.title = 'Keep' AND g.gear_id = $3 AND g.source = 'user' AND q.recheck_totals`,
			id, userID, gearID).Scan(&name); err != nil || name != names[i] {
			t.Fatalf("reprocessed recorder = %q, want %q with gear and recheck: %v", name, names[i], err)
		}
	}
}

func TestLoadOriginalActivityFile_RefusesMultisportParent(t *testing.T) {
	ctx := context.Background()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)

	parentID := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "multisport", "fit", syntheticFITHead)
	_, _, err := h.loadOriginalActivityFile(ctx, parentID)
	if !errors.Is(err, errMultisportParentOriginal) {
		t.Fatalf("err = %v, want errMultisportParentOriginal", err)
	}
	if got := classifyOriginalFileError(err); got == nil || got.reason != reimportReasonNoFile || !got.permanent {
		t.Fatalf("classified as %+v, want permanent %s", got, reimportReasonNoFile)
	}
}

// Simulate a replacement committing after the bytes were resolved but before
// recompute can acquire the writer lock. No wall-clock ordering is required.
type replacingOriginalStore struct {
	reimportTestShadowFS
	afterRead func()
}

func (s replacingOriginalStore) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	r, err := s.reimportTestShadowFS.Get(ctx, userID, fileID)
	if err == nil {
		s.afterRead()
	}
	return r, err
}

func TestRecomputeRefusesPendingOrChangedMultisportOriginal(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h.ShadowFS = fs
	userID := insertTestUser(t, pool)
	raw := encodeReprocessProfiles(t, []typedef.SubSport{typedef.SubSportMountain, typedef.SubSportEBikeFitness}, typedef.SportCycling, typedef.SportCycling)
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	parent := insertOriginalFileTestActivity(t, ctx, h, fs, userID, "multisport", "fit", raw)
	var child string
	if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,parent_id,sport_type,file_hash,started_at,elapsed_time_s)
		VALUES($1,$2,'cycling',$3,$4,17) RETURNING id`, userID, parent, importer.MultisportSessionHash(hash, 1), reprocessFITStart).Scan(&child); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	recompute := func(want error) {
		t.Helper()
		if err := h.reprocessActivity(ctx, child, userID, map[string]bool{"metrics": true}, 0, true, nil); !errors.Is(err, want) {
			t.Fatalf("recompute = %v, want %v", err, want)
		}
		var elapsed int
		if err := pool.QueryRow(ctx, "SELECT elapsed_time_s FROM activities WHERE id=$1", child).Scan(&elapsed); err != nil || elapsed != 17 {
			t.Fatalf("completed leg overwritten: %d, %v", elapsed, err)
		}
	}
	exec("UPDATE activities SET file_hash=NULL WHERE id=$1", parent)
	recompute(errReprocessParse)
	exec("UPDATE activities SET file_hash=$2 WHERE id=$1", parent, hash)
	for _, id := range []string{parent, child} {
		exec("UPDATE activities SET import_pending_hash='incoming' WHERE id=$1", id)
		recompute(activityedit.ErrImportPending)
		exec("UPDATE activities SET import_pending_hash=NULL WHERE id=$1", id)
	}
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET import_pending_hash='incoming' WHERE id=$1", parent)
	}}
	recompute(activityedit.ErrImportPending)
	exec("UPDATE activities SET import_pending_hash=NULL WHERE id=$1", parent)
	replacement := fs.store(t, pool, userID, raw)
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET file_id=$2 WHERE id=$1", parent, replacement)
	}}
	recompute(activityedit.ErrOriginalChanged)
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET file_hash=$2 WHERE id=$1", child, importer.MultisportSessionHash(hash, 0))
	}}
	recompute(activityedit.ErrOriginalChanged)
}
