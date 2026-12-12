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
	exec("UPDATE activities SET file_hash=$2 WHERE id=$1", parent, hash)
	for _, id := range []string{parent, child} {
		exec("UPDATE activities SET import_pending_hash='incoming' WHERE id=$1", id)
		recompute(errReprocessPending)
		exec("UPDATE activities SET import_pending_hash=NULL WHERE id=$1", id)
	}
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET import_pending_hash='incoming' WHERE id=$1", parent)
	}}
	recompute(errReprocessPending)
	exec("UPDATE activities SET import_pending_hash=NULL WHERE id=$1", parent)
	replacement := fs.store(t, pool, userID, raw)
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET file_id=$2 WHERE id=$1", parent, replacement)
	}}
	recompute(errReprocessChanged)
	h.ShadowFS = replacingOriginalStore{fs, func() {
		exec("UPDATE activities SET file_hash=$2 WHERE id=$1", child, importer.MultisportSessionHash(hash, 0))
	}}
	recompute(errReprocessChanged)
}
