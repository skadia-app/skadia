package handler

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionFITAttachmentWithSinglePoolConnection(t *testing.T) {
	f := newEditWindowFixture(t)
	id := insertMinimalActivity(t, f.h.DB, f.userID)
	setFusionTestWindows(t, f.h.DB, reprocessFITStart, id)
	insertStreams(t, f.h.DB, id, []model.StreamPoint{
		{Time: reprocessFITStart, HeartRate: new(int16(130))},
		{Time: reprocessFITStart.Add(time.Minute), HeartRate: new(int16(145))},
	})

	cfg := f.pool.Config()
	cfg.MinConns, cfg.MaxConns = 0, 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: editWindowShadowFS{sportFlowShadowFS: f.fs, pool: pool}}

	// Only identity from this old snapshot may survive into the attachment.
	stale, err := h.DB.GetActivity(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	ended := reprocessFITStart.Add(45 * time.Minute)
	if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET ended_at=$2,elapsed_time_s=2700 WHERE id=$1`, id, ended); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	warnings, err := h.fitLevelMerge(ctx, fusionFinalizeParams{userID: f.userID, merged: stale})
	if err != nil || len(warnings) != 0 {
		t.Fatalf("single-connection attachment: warnings=%v err=%v", warnings, err)
	}
	info, err := h.DB.GetActivityReprocessInfo(ctx, id)
	if err != nil || info == nil || info.FileID == "" {
		t.Fatalf("attachment missing: info=%+v err=%v", info, err)
	}
	var parentType, parentID, status string
	var replacedBy *string
	if err := f.pool.QueryRow(ctx, `
		SELECT COALESCE(parent_type, ''), COALESCE(parent_id::text, ''), status, replaced_by::text
		FROM user_files WHERE id = $1 AND user_id = $2`, info.FileID, f.userID).Scan(&parentType, &parentID, &status, &replacedBy); err != nil {
		t.Fatalf("read attached file owner: %v", err)
	}
	if parentType != "activity" || parentID != id || status != "active" || replacedBy != nil {
		t.Fatalf("attached file = (%q, %q, %q, %v), want (activity, %s, active, nil)", parentType, parentID, status, replacedBy, id)
	}
	f.fs.mu.Lock()
	raw := append([]byte(nil), f.fs.blobs[info.FileID]...)
	f.fs.mu.Unlock()
	file, err := decoder.New(bytes.NewReader(raw)).Decode()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, msg := range file.Messages {
		if msg.Num != typedef.MesgNumSession {
			continue
		}
		found = true
		session := mesgdef.NewSession(&msg)
		if !session.Timestamp.Equal(ended) || session.TotalElapsedTime != 2700000 {
			t.Fatalf("attachment used stale recording bounds: %+v", session)
		}
	}
	if !found {
		t.Fatal("attachment lacks its session")
	}
	// Attachment releases its lock by closing the connection that holds it.
	// The server frees the lock when it has noticed, shortly after the return.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var unlocked bool
		if err := f.pool.QueryRow(t.Context(), `SELECT pg_try_advisory_xact_lock(hashtextextended('activity_postprocess:' || $1, 0))`, id).Scan(&unlocked); err != nil {
			t.Fatal(err)
		}
		if unlocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("attachment retained its lock")
		}
	}
}

func TestFusionFITAttachmentCancelledWhileRecordingLocked(t *testing.T) {
	f := newEditWindowFixture(t)
	id := insertMinimalActivity(t, f.h.DB, f.userID)
	activity, err := f.h.DB.GetActivity(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := f.h.DB.AcquireActivityPostProcessLocks(t.Context(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err = f.h.fitLevelMerge(ctx, fusionFinalizeParams{userID: f.userID, merged: activity})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended attachment did not honor cancellation: %v", err)
	}
	var fileID *string
	if err := f.pool.QueryRow(t.Context(), `SELECT file_id FROM activities WHERE id=$1`, id).Scan(&fileID); err != nil || fileID != nil {
		t.Fatalf("cancelled attachment changed the original: file=%v err=%v", fileID, err)
	}
	var stored int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE parent_id=$1`, id).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("cancelled attachment stored files: count=%d err=%v", stored, err)
	}
}
