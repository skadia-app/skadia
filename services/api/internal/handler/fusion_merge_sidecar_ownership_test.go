package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

type fusionSidecarShadowFS struct {
	editWindowShadowFS
}

func (m fusionSidecarShadowFS) PutCompanionAt(_ context.Context, path string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.metas[path] = append([]byte(nil), data...)
	return nil
}

func (m fusionSidecarShadowFS) GetCompanionAt(_ context.Context, path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.metas[path]
	if !ok {
		return nil, fmt.Errorf("companion %s not found", path)
	}
	return append([]byte(nil), data...), nil
}

func (m fusionSidecarShadowFS) DeleteCompanionAt(_ context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.metas, path)
	return nil
}

func newFusionSidecarFixture(t *testing.T) (sportFlowFixture, fusionSidecarShadowFS) {
	t.Helper()
	f := newEditWindowFixture(t)
	sfs := fusionSidecarShadowFS{f.h.ShadowFS.(editWindowShadowFS)}
	f.h.ShadowFS = sfs
	return f, sfs
}

func (f sportFlowFixture) getEditDraft(t *testing.T, activityID string) editDraftResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+activityID+"/edits", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.GetActivityEdits(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("get edits %s: status = %d, body = %s", activityID, w.Code, w.Body.String())
	}
	var resp editDraftResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode edits %s: %v", activityID, err)
	}
	return resp
}

func sidecarFileIDFor(t *testing.T, f sportFlowFixture, activityID string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT COALESCE(sidecar_file_id::text, '') FROM activities WHERE id = $1`, activityID,
	).Scan(&id); err != nil {
		t.Fatalf("query sidecar_file_id for %s: %v", activityID, err)
	}
	return id
}

func assertBlobExists(t *testing.T, sfs fusionSidecarShadowFS, fileID string) {
	t.Helper()
	sfs.mu.Lock()
	_, ok := sfs.blobs[fileID]
	sfs.mu.Unlock()
	if !ok {
		t.Fatalf("expected ShadowFS blob %s to still exist, but it was deleted", fileID)
	}
}

func assertBlobDeleted(t *testing.T, sfs fusionSidecarShadowFS, fileID string) {
	t.Helper()
	sfs.mu.Lock()
	_, ok := sfs.blobs[fileID]
	sfs.mu.Unlock()
	if ok {
		t.Fatalf("expected ShadowFS blob %s to be deleted, but it still exists", fileID)
	}
}

func TestFusionMerge_EditingMergedActivityPreservesSourceSidecar(t *testing.T) {
	f, sfs := newFusionSidecarFixture(t)
	ctx := context.Background()

	srcA := insertMinimalActivity(t, f.h.DB, f.userID)
	srcB := insertMinimalActivity(t, f.h.DB, f.userID)

	// Make srcA the richer metadata source and give it an edit sidecar + edits_applied_at.
	if _, err := f.pool.Exec(ctx,
		`UPDATE activities
		 SET title = 'Source A Ride',
		     distance_m = 10000,
		     elapsed_time_s = 1800,
		     moving_time_s = 1750,
		     edits_applied_at = NOW()
		 WHERE id = $1`, srcA,
	); err != nil {
		t.Fatalf("enrich srcA: %v", err)
	}

	base := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, f.h.DB, base, srcA, srcB)
	lat, lng := new(47.3769), new(8.5417)
	insertStreams(t, f.h.DB, srcA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(140))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(142))},
	})
	insertStreams(t, f.h.DB, srcB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(210))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(215))},
	})

	srcTS := base.Format(time.RFC3339)
	f.putDraft(t, srcA, []editor.Edit{{Type: "smooth_hr", Timestamp: &srcTS}})
	srcSidecarID := sidecarFileIDFor(t, f, srcA)
	if srcSidecarID == "" {
		t.Fatal("expected srcA to have sidecar_file_id after putDraft")
	}

	// Merge srcA and srcB through the HTTP endpoint.
	reqBody := fmt.Sprintf(
		`{"group_id":%q,"sources":[%q,%q],"field_map":{"gps":"fuse","hr":%q,"power":%q},"tags_merge":false}`,
		mergeTestGroup(t, f.h.DB, f.userID, []string{srcA, srcB}), srcA, srcB, srcA, srcB,
	)
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	mergeReq.Header.Set("Content-Type", "application/json")
	mergeReq = mergeReq.WithContext(context.WithValue(mergeReq.Context(), middleware.UserIDKey, f.userID))
	rr := httptest.NewRecorder()
	f.h.FusionMerge(rr, mergeReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := resp.ID
	t.Cleanup(func() {
		shutdown.Cancel(fusionCleanupTask(mergedID))
		if unlock, lockErr := f.h.DB.AcquireActivityPostProcessLock(context.Background(), mergedID); lockErr == nil {
			unlock()
		}
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, mergedID)
	})

	// Merged activity must not inherit source's sidecar_file_id or edits_applied_at.
	if got := sidecarFileIDFor(t, f, mergedID); got != "" {
		t.Fatalf("merged activity inherited sidecar_file_id = %q, want empty", got)
	}
	var editsAppliedAt *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT edits_applied_at FROM activities WHERE id = $1`, mergedID).Scan(&editsAppliedAt); err != nil {
		t.Fatalf("query edits_applied_at: %v", err)
	}
	if editsAppliedAt != nil {
		t.Fatalf("merged activity inherited edits_applied_at = %v, want nil", editsAppliedAt)
	}
	if draft := f.getEditDraft(t, mergedID); len(draft.Edits) != 0 {
		t.Fatalf("merged activity leaked %d source edits, want 0", len(draft.Edits))
	}

	// Editing and discarding edits on the merged activity must leave srcA's sidecar untouched.
	mergedTS := base.Add(1 * time.Second).Format(time.RFC3339)
	f.putDraft(t, mergedID, []editor.Edit{{Type: "smooth_gps", Timestamp: &mergedTS}})
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("srcA sidecar_file_id changed after editing merged activity: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	f.h.appendSidecarEdits(ctx, f.userID, mergedID, []editor.Edit{{Type: "smooth_hr", Timestamp: &mergedTS}})
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("srcA sidecar_file_id changed after appendSidecarEdits on merged activity: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	mergedOwnSidecarID := sidecarFileIDFor(t, f, mergedID)
	if mergedOwnSidecarID == "" || mergedOwnSidecarID == srcSidecarID {
		t.Fatalf("expected merged activity to own a distinct sidecar_file_id before discard, got %q (src=%q)", mergedOwnSidecarID, srcSidecarID)
	}
	assertBlobExists(t, sfs, mergedOwnSidecarID)

	f.discardEdits(t, mergedID)
	if got := sidecarFileIDFor(t, f, mergedID); got != "" {
		t.Fatalf("merged activity sidecar_file_id not cleared after discard: got %q", got)
	}
	assertBlobDeleted(t, sfs, mergedOwnSidecarID)
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("srcA sidecar_file_id changed after discarding edits on merged activity: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	// Re-editing mergedID and then reverting the fusion must also preserve srcA's sidecar.
	f.putDraft(t, mergedID, []editor.Edit{{Type: "smooth_gps", Timestamp: &mergedTS}})
	mergedSidecarBeforeRevert := sidecarFileIDFor(t, f, mergedID)
	if mergedSidecarBeforeRevert == "" || mergedSidecarBeforeRevert == srcSidecarID {
		t.Fatalf("expected distinct merged sidecar before revert, got %q", mergedSidecarBeforeRevert)
	}
	revertReq := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+mergedID+"/revert-fusion", nil)
	revertReq = revertReq.WithContext(context.WithValue(revertReq.Context(), middleware.UserIDKey, f.userID))
	revertCtx := chi.NewRouteContext()
	revertCtx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(context.WithValue(revertReq.Context(), chi.RouteCtxKey, revertCtx))
	revertRR := httptest.NewRecorder()
	f.h.RevertFusion(revertRR, revertReq)
	if revertRR.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion status = %d, body = %s", revertRR.Code, revertRR.Body.String())
	}
	assertBlobDeleted(t, sfs, mergedSidecarBeforeRevert)
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("srcA sidecar_file_id changed after RevertFusion: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	srcDraft := f.getEditDraft(t, srcA)
	if len(srcDraft.Edits) != 1 || srcDraft.Edits[0].Type != "smooth_hr" {
		t.Fatalf("srcA edits corrupted: got %+v, want single smooth_hr edit", srcDraft.Edits)
	}
}

func TestEditorSidecarOwnership_LegacySharedSidecarProtected(t *testing.T) {
	f, sfs := newFusionSidecarFixture(t)
	ctx := context.Background()

	srcA := insertMinimalActivity(t, f.h.DB, f.userID)

	base := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
	ts := base.Format(time.RFC3339)
	trimTS := base.Add(10 * time.Second).Format(time.RFC3339)
	f.putDraft(t, srcA, []editor.Edit{
		{Type: "smooth_hr", Timestamp: &ts},
		{Type: "trim_start", Timestamp: &trimTS},
	})
	srcSidecarID := sidecarFileIDFor(t, f, srcA)
	if srcSidecarID == "" {
		t.Fatal("expected srcA sidecar_file_id")
	}

	newLegacyMerged := func() string {
		t.Helper()
		id := insertMinimalActivity(t, f.h.DB, f.userID)
		if _, err := f.pool.Exec(ctx,
			`UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`,
			srcSidecarID, id,
		); err != nil {
			t.Fatalf("link shared sidecar: %v", err)
		}
		return id
	}

	// 1. GetActivityEdits on merged must not read srcA's sidecar.
	mergedGet := newLegacyMerged()
	if draft := f.getEditDraft(t, mergedGet); len(draft.Edits) != 0 {
		t.Fatalf("GetActivityEdits on legacy shared sidecar returned %d edits, want 0", len(draft.Edits))
	}

	// 2. PutActivityEdits on merged must not delete srcA's sidecar and must create merged's own sidecar.
	mergedPut := newLegacyMerged()
	mergedTS := base.Add(1 * time.Minute).Format(time.RFC3339)
	f.putDraft(t, mergedPut, []editor.Edit{{Type: "smooth_gps", Timestamp: &mergedTS}})
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("PutActivityEdits on legacy merged activity cleared/changed srcA sidecar_file_id: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)
	mergedOwnSidecar := sidecarFileIDFor(t, f, mergedPut)
	if mergedOwnSidecar == "" || mergedOwnSidecar == srcSidecarID {
		t.Fatalf("expected merged activity to get its own sidecar_file_id, got %q (src=%q)", mergedOwnSidecar, srcSidecarID)
	}

	// 3. appendSidecarEdits on merged with shared link must not load or delete srcA's sidecar.
	mergedAppend := newLegacyMerged()
	f.h.appendSidecarEdits(ctx, f.userID, mergedAppend, []editor.Edit{{Type: "trim_start", Timestamp: &mergedTS}})
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("appendSidecarEdits on legacy merged activity cleared/changed srcA sidecar_file_id: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)
	mergedDraft := f.getEditDraft(t, mergedAppend)
	if len(mergedDraft.Edits) != 1 || mergedDraft.Edits[0].Type != "trim_start" {
		t.Fatalf("appendSidecarEdits leaked source edits into merged sidecar: got %+v", mergedDraft.Edits)
	}

	// 4. DeleteActivityEdits on merged with shared link must clear merged's link without deleting srcA's file.
	mergedDiscard := newLegacyMerged()
	f.discardEdits(t, mergedDiscard)
	if got := sidecarFileIDFor(t, f, mergedDiscard); got != "" {
		t.Fatalf("DeleteActivityEdits did not clear merged sidecar_file_id: got %q", got)
	}
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("DeleteActivityEdits on legacy merged activity cleared/changed srcA sidecar_file_id: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	// 5. ApplyActivityEdits on merged with shared link must not load or apply srcA's trim draft.
	mergedApply := newLegacyMerged()
	setFusionTestWindows(t, f.h.DB, base, mergedApply)
	lat, lng := new(47.3769), new(8.5417)
	insertStreams(t, f.h.DB, mergedApply, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng},
		{Time: base.Add(10 * time.Second), Lat: lat, Lng: lng},
		{Time: base.Add(20 * time.Second), Lat: lat, Lng: lng},
	})
	applyReq := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+mergedApply+"/edits/apply", nil)
	applyReq = applyReq.WithContext(withUserAndAdmin(applyReq.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedApply)
	applyReq = applyReq.WithContext(context.WithValue(applyReq.Context(), chi.RouteCtxKey, rctx))
	applyW := httptest.NewRecorder()
	f.h.ApplyActivityEdits(applyW, applyReq)
	// Replaying stored points without an original must preserve the full window.
	if applyW.Code != http.StatusOK {
		t.Fatalf("ApplyActivityEdits unexpected response: status = %d, body = %s", applyW.Code, applyW.Body.String())
	}
	var applied model.Activity
	if err := json.Unmarshal(applyW.Body.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	if !applied.StartedAt.Equal(base) {
		t.Fatalf("merged activity started at %v, want untrimmed start %v", applied.StartedAt, base)
	}
	if got := f.trimRecords(t, mergedApply); got != 0 {
		t.Fatalf("ApplyActivityEdits applied source trim from legacy shared sidecar: trim records = %d, want 0", got)
	}
	if got := sidecarFileIDFor(t, f, srcA); got != srcSidecarID {
		t.Fatalf("ApplyActivityEdits altered srcA sidecar_file_id: got %q, want %q", got, srcSidecarID)
	}
	assertBlobExists(t, sfs, srcSidecarID)

	// 6. The real owner (srcA) must still be able to read and update its own sidecar even while shared.
	srcDraft := f.getEditDraft(t, srcA)
	if len(srcDraft.Edits) != 2 || srcDraft.Edits[0].Type != "smooth_hr" {
		t.Fatalf("owner srcA failed to read its own sidecar: got %+v", srcDraft.Edits)
	}
	f.putDraft(t, srcA, []editor.Edit{{Type: "smooth_hr", Timestamp: &mergedTS}})
	newSrcSidecarID := sidecarFileIDFor(t, f, srcA)
	if newSrcSidecarID != srcSidecarID || sidecarFileIDFor(t, f, mergedApply) != srcSidecarID {
		t.Fatal("saving the owner's edits removed a shared file reference")
	}
	if draft := f.getEditDraft(t, srcA); len(draft.Edits) != 1 {
		t.Fatalf("owner edits were not updated: %+v", draft.Edits)
	}
	assertBlobExists(t, sfs, newSrcSidecarID)
}

func TestEditorSidecarOwnership_NullParentAndNonEditGuards(t *testing.T) {
	f, sfs := newFusionSidecarFixture(t)
	ctx := context.Background()

	actA := insertMinimalActivity(t, f.h.DB, f.userID)
	actB := insertMinimalActivity(t, f.h.DB, f.userID)

	ts := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	raw, _ := json.Marshal(editor.EditSidecar{
		Version:    1,
		ActivityID: actA,
		Edits:      []editor.Edit{{Type: "smooth_hr", Timestamp: &ts}},
	})

	// Insert an unowned (parent_id IS NULL) edit sidecar in user_files.
	unownedID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path, content_type, file_name,
			 size_bytes, has_sidecar, is_renaming, status, parent_type, parent_id)
		VALUES ($1, $2, 'edit', 'local', $3, 'application/json', 'legacy.edits.json', $4, false, false, 'active', NULL, NULL)`,
		unownedID, f.userID, "/synthetic/"+unownedID, len(raw),
	); err != nil {
		t.Fatalf("insert unowned edit file: %v", err)
	}
	sfs.mu.Lock()
	sfs.blobs[unownedID] = bytes.Clone(raw)
	sfs.mu.Unlock()

	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, unownedID, actA); err != nil {
		t.Fatalf("attach unowned sidecar to actA: %v", err)
	}

	// Exclusive reference to parent_id IS NULL edit sidecar is readable.
	if draft := f.getEditDraft(t, actA); len(draft.Edits) != 1 {
		t.Fatalf("exclusive parent_id=NULL sidecar: got %d edits, want 1", len(draft.Edits))
	}

	// Once shared by a second activity, neither can read, overwrite, append, or delete it.
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, unownedID, actB); err != nil {
		t.Fatalf("attach unowned sidecar to actB: %v", err)
	}
	if draft := f.getEditDraft(t, actB); len(draft.Edits) != 0 {
		t.Fatalf("shared parent_id=NULL sidecar should not be exposed: got %d edits", len(draft.Edits))
	}
	f.discardEdits(t, actB)
	assertBlobExists(t, sfs, unownedID)
	if got := sidecarFileIDFor(t, f, actA); got != unownedID {
		t.Fatalf("discarding on actB deleted shared parent_id=NULL sidecar from actA: got %q, want %q", got, unownedID)
	}

	actC := insertMinimalActivity(t, f.h.DB, f.userID)
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, unownedID, actC); err != nil {
		t.Fatalf("attach unowned sidecar to actC: %v", err)
	}
	f.putDraft(t, actC, []editor.Edit{{Type: "smooth_gps", Timestamp: &ts}})
	assertBlobExists(t, sfs, unownedID)
	if got := sidecarFileIDFor(t, f, actA); got != unownedID {
		t.Fatalf("PutActivityEdits on actC deleted shared parent_id=NULL sidecar: got %q, want %q", got, unownedID)
	}

	actD := insertMinimalActivity(t, f.h.DB, f.userID)
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, unownedID, actD); err != nil {
		t.Fatalf("attach unowned sidecar to actD: %v", err)
	}
	f.h.appendSidecarEdits(ctx, f.userID, actD, []editor.Edit{{Type: "smooth_gps", Timestamp: &ts}})
	assertBlobExists(t, sfs, unownedID)
	if got := sidecarFileIDFor(t, f, actA); got != unownedID {
		t.Fatalf("appendSidecarEdits on actD deleted shared parent_id=NULL sidecar: got %q, want %q", got, unownedID)
	}

	// parent_type IS NULL with parent_id = activity is allowed, while non-activity parent_type is rejected.
	actNullType := insertMinimalActivity(t, f.h.DB, f.userID)
	nullTypeFileID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path, content_type, file_name,
			 size_bytes, has_sidecar, is_renaming, status, parent_type, parent_id)
		VALUES ($1, $2, 'edit', 'local', $3, 'application/json', 'nulltype.edits.json', $4, false, false, 'active', NULL, $5)`,
		nullTypeFileID, f.userID, "/synthetic/"+nullTypeFileID, len(raw), actNullType,
	); err != nil {
		t.Fatalf("insert parent_type=NULL edit file: %v", err)
	}
	sfs.mu.Lock()
	sfs.blobs[nullTypeFileID] = bytes.Clone(raw)
	sfs.mu.Unlock()
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, nullTypeFileID, actNullType); err != nil {
		t.Fatalf("attach nullTypeFileID: %v", err)
	}
	if draft := f.getEditDraft(t, actNullType); len(draft.Edits) != 1 {
		t.Fatalf("parent_type=NULL with matching parent_id should be readable: got %d edits, want 1", len(draft.Edits))
	}

	for _, tc := range []struct {
		name     string
		parentID *string
	}{
		{"wrong_parent_type_matching_id", &actB},
		{"wrong_parent_type_null_id", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			act := insertMinimalActivity(t, f.h.DB, f.userID)
			parentID := tc.parentID
			if parentID != nil {
				parentID = &act
			}
			routeEditID := uuid.NewString()
			if _, err := f.pool.Exec(ctx, `
				INSERT INTO user_files
					(id, user_id, file_type, storage_backend, storage_path, content_type, file_name,
					 size_bytes, has_sidecar, is_renaming, status, parent_type, parent_id)
				VALUES ($1, $2, 'edit', 'local', $3, 'application/json', 'route.edits.json', $4, false, false, 'active', 'route', $5)`,
				routeEditID, f.userID, "/synthetic/"+routeEditID, len(raw), parentID,
			); err != nil {
				t.Fatalf("insert route-parented edit file: %v", err)
			}
			sfs.mu.Lock()
			sfs.blobs[routeEditID] = bytes.Clone(raw)
			sfs.mu.Unlock()
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, routeEditID, act); err != nil {
				t.Fatalf("attach routeEditID: %v", err)
			}
			if draft := f.getEditDraft(t, act); len(draft.Edits) != 0 {
				t.Fatalf("%s: expected 0 edits, got %d", tc.name, len(draft.Edits))
			}
			f.discardEdits(t, act)
			assertBlobExists(t, sfs, routeEditID)
		})
	}

	// A non-edit user_files row referenced by sidecar_file_id must never be deleted by discard, put, or append.
	origFileID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path, content_type, file_name,
			 size_bytes, has_sidecar, is_renaming, status, parent_type, parent_id)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/octet-stream', 'orig.fit', 10, false, false, 'active', 'activity', $4)`,
		origFileID, f.userID, "/synthetic/"+origFileID, actB,
	); err != nil {
		t.Fatalf("insert non-edit file: %v", err)
	}
	sfs.mu.Lock()
	sfs.blobs[origFileID] = []byte("fit-bytes")
	sfs.mu.Unlock()
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, origFileID, actB); err != nil {
		t.Fatalf("point sidecar_file_id at non-edit file: %v", err)
	}
	f.discardEdits(t, actB)
	assertBlobExists(t, sfs, origFileID)

	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, origFileID, actB); err != nil {
		t.Fatalf("re-point sidecar_file_id at non-edit file: %v", err)
	}
	f.putDraft(t, actB, []editor.Edit{{Type: "smooth_gps", Timestamp: &ts}})
	assertBlobExists(t, sfs, origFileID)

	actNonEditAppend := insertMinimalActivity(t, f.h.DB, f.userID)
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET sidecar_file_id = $1 WHERE id = $2`, origFileID, actNonEditAppend); err != nil {
		t.Fatalf("point non-edit append activity at non-edit file: %v", err)
	}
	f.h.appendSidecarEdits(ctx, f.userID, actNonEditAppend, []editor.Edit{{Type: "smooth_gps", Timestamp: &ts}})
	assertBlobExists(t, sfs, origFileID)
}
