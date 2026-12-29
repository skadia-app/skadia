package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// applyDraftScope stands in for the editor's full recompute, whose geo
// scopes need map data the test database does not have.
var applyDraftScope = map[string]bool{"streams": true, "metrics": true, "details": true}

// putDraft saves an edit draft through the editor endpoint.
func (f sportFlowFixture) putDraft(t *testing.T, activityID string, edits []editor.Edit) {
	t.Helper()
	w := f.putDraftResponse(t.Context(), activityID, edits)
	if w.Code != http.StatusOK {
		t.Fatalf("put draft status = %d, body = %s", w.Code, w.Body.String())
	}
}

func (f sportFlowFixture) putDraftResponse(ctx context.Context, activityID string, edits []editor.Edit) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(editor.EditSidecar{Version: 1, ActivityID: activityID, Edits: edits})
	req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/activities/"+activityID+"/edits", bytes.NewReader(raw))
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.PutActivityEdits(w, req)
	return w
}

// applyDraft runs the editor's apply step on the stored draft.
func (f sportFlowFixture) applyDraft(t *testing.T, activityID string) error {
	t.Helper()
	ctx := context.Background()
	var sidecarFileID string
	if err := f.pool.QueryRow(ctx,
		`SELECT COALESCE(sidecar_file_id::text, '') FROM activities WHERE id = $1`, activityID).
		Scan(&sidecarFileID); err != nil {
		t.Fatalf("read sidecar id: %v", err)
	}
	var draft *editor.EditSidecar
	if sidecarFileID != "" {
		f.fs.mu.Lock()
		raw := f.fs.blobs[sidecarFileID]
		f.fs.mu.Unlock()
		draft = &editor.EditSidecar{}
		if err := json.Unmarshal(raw, draft); err != nil {
			t.Fatalf("decode draft: %v", err)
		}
	}
	return f.h.applyEditDraft(ctx, activityID, f.userID, draft, applyDraftScope)
}

func (f sportFlowFixture) trimRecords(t *testing.T, activityID string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'trim'`, activityID).
		Scan(&n); err != nil {
		t.Fatalf("count trim records: %v", err)
	}
	return n
}

// draftTrim builds the trim entries the editor saves: millisecond UTC
// timestamps of the picked points.
func draftTrim(from, to time.Time) []editor.Edit {
	s, e := from.UTC().Format("2006-01-02T15:04:05.000Z"), to.UTC().Format("2006-01-02T15:04:05.000Z")
	return []editor.Edit{{Type: "trim_start", Timestamp: &s}, {Type: "trim_end", Timestamp: &e}}
}

// Applying a draft with a trim records the trim: the activity covers the
// window, a reprocess keeps it, and applying the same draft again changes
// nothing.
func TestApplyDraftRecordsTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.putDraft(t, id, draftTrim(from, to))

	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}
	applied := f.windowState(t, id)
	assertWindow(t, "applied", applied, from, to)
	if applied.moving != 300 {
		t.Errorf("moving_time_s = %d, want 300", applied.moving)
	}
	if n := f.trimRecords(t, id); n != 1 {
		t.Fatalf("trim records = %d, want 1", n)
	}

	f.reprocess(t, id, "metrics")
	if got := f.windowState(t, id); !sameWindowState(applied, got) {
		t.Errorf("reprocess changed the applied trim:\n applied %+v\n got     %+v", applied, got)
	}

	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if got := f.windowState(t, id); !sameWindowState(applied, got) {
		t.Errorf("second apply changed the activity:\n applied %+v\n got     %+v", applied, got)
	}
	if n := f.trimRecords(t, id); n != 1 {
		t.Errorf("trim records after second apply = %d, want 1", n)
	}
}

// Draft bounds keep the full precision of the picked points.
func TestApplyDraftTrimSubSecond(t *testing.T) {
	f := newEditWindowFixture(t)
	const offset = 500 * time.Millisecond
	id := f.importedFile(t, "gpx", buildEditWindowGPX(offset))
	from, to := editWindowBase.Add(5*time.Minute+offset), editWindowBase.Add(15*time.Minute+offset)
	f.putDraft(t, id, draftTrim(from, to))

	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}
	assertWindow(t, "applied", f.windowState(t, id), from, to)
}

// Discarding after an apply removes the trim and restores the whole
// recording.
func TestApplyDraftThenDiscard(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.putDraft(t, id, draftTrim(editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}

	f.discardEdits(t, id)
	got := f.windowState(t, id)
	assertWindow(t, "after discard", got, editWindowBase, editWindowBase.Add(30*time.Minute))
	if got.moving != 600 {
		t.Errorf("moving_time_s after discard = %d, want 600", got.moving)
	}
	if n := f.trimRecords(t, id); n != 0 {
		t.Errorf("trim records after discard = %d, want 0", n)
	}
}

// Smoothing applied together with a trim recomputes its values over the
// trimmed window, not the whole recording.
func TestApplyDraftSmoothingUsesTrimmedWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	edits := append(draftTrim(from, to), editor.Edit{
		Type:       editor.EditTypeGPSOutlierSmooth,
		Method:     "remove",
		Timestamps: []string{editWindowBase.Add(8 * time.Minute).Format(time.RFC3339)},
	})
	f.putDraft(t, id, edits)

	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := f.windowState(t, id)
	assertWindow(t, "applied", got, from, to)
	// 5 minutes at 3 m/s plus 5 minutes at 0.3 m/s.
	if got.distance < 989 || got.distance > 991 {
		t.Errorf("distance_m = %.2f, want the window's 990", got.distance)
	}
}

// A draft trim past the split of the first part fails like the trim
// endpoint and changes nothing.
func TestApplyDraftTrimOutsideSplit(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	splitAt := editWindowBase.Add(15 * time.Minute)
	f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)})
	before := f.windowState(t, id)

	// The editor shows the whole recording, so the draft can reach past the
	// split.
	f.putDraft(t, id, draftTrim(editWindowBase.Add(5*time.Minute), editWindowBase.Add(20*time.Minute)))
	err := f.applyDraft(t, id)
	var trimErr *draftTrimError
	if !errors.As(err, &trimErr) || !errors.Is(err, activityedit.ErrTrimOutsideSplit) {
		t.Fatalf("apply err = %v, want a draft trim outside the split window", err)
	}
	if n := f.trimRecords(t, id); n != 0 {
		t.Errorf("trim records = %d, want 0", n)
	}
	if got := f.windowState(t, id); !sameWindowState(before, got) {
		t.Errorf("rejected apply changed part 1:\n before %+v\n got    %+v", before, got)
	}

	w := httptest.NewRecorder()
	writeTrimError(w, httptest.NewRequest(http.MethodPost, "/", nil), id, trimErr.err)
	var problem struct {
		Code string `json:"code"`
	}
	if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Code != trimOutsideSplitCode {
		t.Errorf("response = %d %s, want 400 with code %s", w.Code, w.Body.String(), trimOutsideSplitCode)
	}

	// Inside the split window the trim applies.
	f.putDraft(t, id, draftTrim(editWindowBase.Add(5*time.Minute), splitAt))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply inside the split window: %v", err)
	}
	assertWindow(t, "part 1 trimmed", f.windowState(t, id), editWindowBase.Add(5*time.Minute), splitAt)
}

// The draft is the source of the trim: a wider draft widens an applied trim
// again (one trim record), and the smoothing of the draft stays applied.
func TestApplyDraftWidensTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	outlier := editor.Edit{
		Type:       editor.EditTypeGPSOutlierSmooth,
		Method:     "remove",
		Timestamps: []string{editWindowBase.Add(10 * time.Minute).Format(time.RFC3339)},
	}

	f.putDraft(t, id, append(draftTrim(editWindowBase.Add(8*time.Minute), editWindowBase.Add(12*time.Minute)), outlier))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply narrow: %v", err)
	}
	assertWindow(t, "narrow", f.windowState(t, id), editWindowBase.Add(8*time.Minute), editWindowBase.Add(12*time.Minute))

	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.putDraft(t, id, append(draftTrim(from, to), outlier))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply wide: %v", err)
	}
	got := f.windowState(t, id)
	assertWindow(t, "wide", got, from, to)
	if n := f.trimRecords(t, id); n != 1 {
		t.Errorf("trim records = %d, want 1", n)
	}
	if got.distance < 989 || got.distance > 991 {
		t.Errorf("distance_m = %.2f, want the window's 990", got.distance)
	}
	var removed bool
	if err := f.pool.QueryRow(context.Background(),
		`SELECT lat IS NULL FROM activity_streams WHERE activity_id = $1 AND time = $2`,
		id, editWindowBase.Add(10*time.Minute)).Scan(&removed); err != nil {
		t.Fatalf("read smoothed point: %v", err)
	}
	if !removed {
		t.Error("GPS outlier removal not applied after widening")
	}
}

// A draft without trim entries removes the applied trim.
func TestApplyDraftWithoutTrimRemovesTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.putDraft(t, id, draftTrim(editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)))
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply trim: %v", err)
	}

	f.putDraft(t, id, []editor.Edit{})
	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply without trim: %v", err)
	}
	assertWindow(t, "untrimmed", f.windowState(t, id), editWindowBase, editWindowBase.Add(30*time.Minute))
	if n := f.trimRecords(t, id); n != 0 {
		t.Errorf("trim records = %d, want 0", n)
	}
}

// A trim through the trim endpoint lands in the draft; applying that draft
// keeps the trim as it is.
func TestApplyDraftAfterTrimEndpoint(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	trimmed := f.windowState(t, id)

	if err := f.applyDraft(t, id); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := f.windowState(t, id); !sameWindowState(trimmed, got) {
		t.Errorf("apply changed the endpoint trim:\n trimmed %+v\n got     %+v", trimmed, got)
	}
	if n := f.trimRecords(t, id); n != 1 {
		t.Errorf("trim records = %d, want 1", n)
	}
}

// The draft response carries the split window the editor keeps its trim in.
func TestGetEditsReturnsSplitWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	splitAt := editWindowBase.Add(15 * time.Minute)
	f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/edits", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.GetActivityEdits(w, req)
	var resp struct {
		SplitWindow *struct {
			From *time.Time `json:"from"`
			To   *time.Time `json:"to"`
		} `json:"split_window"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	if resp.SplitWindow == nil || resp.SplitWindow.From != nil || resp.SplitWindow.To == nil || !resp.SplitWindow.To.Equal(splitAt) {
		t.Errorf("split_window = %s, want {to: %s}", w.Body.String(), splitAt.Format(time.RFC3339))
	}
}
