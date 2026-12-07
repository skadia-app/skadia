package handler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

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
