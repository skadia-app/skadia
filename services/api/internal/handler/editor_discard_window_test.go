package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func (f sportFlowFixture) discardEdits(t *testing.T, activityID string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+activityID+"/edits", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.DeleteActivityEdits(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("discard status = %d, body = %s", w.Code, w.Body.String())
	}
}

// Discarding edits removes the trims and rebuilds the activity from the whole
// recording right away, without a separate reprocess.
func TestDiscardEditsRemovesTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(5 * time.Minute).Format(time.RFC3339),
		"trim_end":   editWindowBase.Add(15 * time.Minute).Format(time.RFC3339),
	})

	f.discardEdits(t, id)
	assertWindow(t, "after discard", f.windowState(t, id), editWindowBase, editWindowBase.Add(30*time.Minute))
	if got := f.windowState(t, id); got.moving != 600 {
		t.Errorf("moving_time_s after discard = %d, want 600 (whole recording)", got.moving)
	}
}

// Without the original file the discard restores the whole recording too.
func TestDiscardEditsWithoutOriginalFileRestoresWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	if _, err := f.pool.Exec(context.Background(), `UPDATE activities SET file_id = NULL WHERE id = $1`, id); err != nil {
		t.Fatalf("detach original file: %v", err)
	}

	f.discardEdits(t, id)
	assertWindow(t, "after discard", f.windowState(t, id), editWindowBase, editWindowBase.Add(30*time.Minute))
	var trims int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'trim'`, id).Scan(&trims); err != nil {
		t.Fatalf("count trim records: %v", err)
	}
	if trims != 0 {
		t.Errorf("trim records = %d, want 0", trims)
	}
}

// Discarding edits keeps a split: the second part is its own activity, so
// the first part still ends at the split, while its trimmed start returns.
func TestDiscardEditsKeepsSplit(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(5 * time.Minute).Format(time.RFC3339),
	})
	splitAt := editWindowBase.Add(15 * time.Minute)
	var resp struct {
		NewActivityID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)}), &resp); err != nil {
		t.Fatalf("decode split response: %v", err)
	}

	f.discardEdits(t, id)
	assertWindow(t, "part 1 after discard", f.windowState(t, id), editWindowBase, splitAt)

	var splits int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM activity_edits WHERE activity_id IN ($1, $2) AND edit_type = 'split'`,
		id, resp.NewActivityID).Scan(&splits); err != nil {
		t.Fatalf("count split records: %v", err)
	}
	if splits != 2 {
		t.Errorf("split records = %d, want 2", splits)
	}
}
