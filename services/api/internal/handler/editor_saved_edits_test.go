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
