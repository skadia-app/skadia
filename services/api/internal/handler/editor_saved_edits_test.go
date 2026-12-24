package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

func (f sportFlowFixture) getDraft(t *testing.T, activityID string) (int, editor.EditSidecar) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+activityID+"/edits", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), f.userID, false), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.GetActivityEdits(w, req)
	var draft editor.EditSidecar
	if err := json.Unmarshal(w.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	return w.Code, draft
}

type unreadableShadowFS struct{ editWindowShadowFS }

func (unreadableShadowFS) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("storage unavailable")
}

// Edits that cannot be read are not taken for missing ones and replaced.
func TestUnreadableEditsStay(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	start := f.windowState(t, id).startedAt
	f.putDraft(t, id, draftTrim(start.Add(5*time.Minute), start.Add(10*time.Minute)))
	fileID := sidecarFileIDFor(t, f, id)
	f.h.ShadowFS = unreadableShadowFS{f.h.ShadowFS.(editWindowShadowFS)}

	if code, _ := f.getDraft(t, id); code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", code)
	}
	f.h.appendSidecarEdits(t.Context(), f.userID, id, []editor.Edit{{Type: editor.EditTypeHRSpikeSmooth}})
	if got := sidecarFileIDFor(t, f, id); got != fileID {
		t.Errorf("edits were replaced: %s, want %s", got, fileID)
	}
}

// A restored account has the edits, which name the activity of the exported
// account, and the original file, but no streams.
func TestRestoredEditsCanBeUsed(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	start := f.windowState(t, id).startedAt
	f.putDraft(t, id, draftTrim(start.Add(5*time.Minute), start.Add(10*time.Minute)))
	fileID := sidecarFileIDFor(t, f, id)
	stored := func() (draft editor.EditSidecar) {
		t.Helper()
		f.fs.mu.Lock()
		defer f.fs.mu.Unlock()
		if err := json.Unmarshal(f.fs.blobs[fileID], &draft); err != nil {
			t.Fatal(err)
		}
		return draft
	}
	draft := stored()
	draft.ActivityID = "00000000-0000-4000-8000-000000000001"
	raw, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	f.fs.blobs[fileID] = raw
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM activity_streams WHERE activity_id = $1`, id); err != nil {
		t.Fatal(err)
	}

	if code, got := f.getDraft(t, id); code != http.StatusOK || got.ActivityID != id || len(got.Edits) != 2 {
		t.Errorf("status %d, edits of %s: %+v", code, got.ActivityID, got.Edits)
	}
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := f.windowState(t, id); got.elapsed != 300 {
		t.Errorf("elapsed time %d s, want 300", got.elapsed)
	}
	f.h.appendSidecarEdits(t.Context(), f.userID, id, []editor.Edit{{Type: editor.EditTypeHRSpikeSmooth}})
	fileID = sidecarFileIDFor(t, f, id)
	if got := stored(); got.ActivityID != id || len(got.Edits) != 3 {
		t.Errorf("stored edits of %s: %+v", got.ActivityID, got.Edits)
	}
}

// An import can trim an activity without saving edits for the editor. The
// editor then starts from the recorded trim, so further edits keep it.
func TestEditorStartsFromARecordedTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	trimmed := func() string {
		t.Helper()
		id := f.importedActivity(t)
		if _, err := f.h.recordTrim(t.Context(), id, f.userID, &from, &to, activityedit.TrimNarrow); err != nil {
			t.Fatal(err)
		}
		return id
	}

	id := trimmed()
	code, draft := f.getDraft(t, id)
	if code != http.StatusOK || len(draft.Edits) != 2 {
		t.Fatalf("status %d, edits %+v, want the recorded trim", code, draft.Edits)
	}
	at := from.Add(time.Minute).Format(time.RFC3339)
	f.putDraft(t, id, append(draft.Edits, editor.Edit{Type: editor.EditTypeHRSpikeSmooth, Method: "interpolate", Timestamps: []string{at}}))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatal(err)
	}
	assertWindow(t, "after another edit", f.windowState(t, id), from, to)
	if n := f.trimRecords(t, id); n != 1 {
		t.Errorf("%d trims recorded, want 1", n)
	}

	// A split of the trimmed activity ends the part earlier.
	id = trimmed()
	splitAt := from.Add(4 * time.Minute)
	if code := f.postEditStatus(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339Nano)}); code != http.StatusCreated {
		t.Fatalf("split: status %d", code)
	}
	if _, draft = f.getDraft(t, id); len(draft.Edits) != 2 || *draft.Edits[0].Timestamp != from.Format(time.RFC3339Nano) || *draft.Edits[1].Timestamp != splitAt.Format(time.RFC3339Nano) {
		t.Errorf("edits after a split = %+v", draft.Edits)
	}

	// The first saved edits hold the recorded part once.
	id = trimmed()
	f.h.appendSidecarEdits(t.Context(), f.userID, id, draftTrim(from, to))
	if _, draft = f.getDraft(t, id); len(draft.Edits) != 2 || *draft.Edits[0].Timestamp != from.Format(time.RFC3339Nano) {
		t.Errorf("saved edits = %+v, want the recorded trim", draft.Edits)
	}
}
